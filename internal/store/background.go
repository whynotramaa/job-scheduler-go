package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Reaped struct {
	ID    int64
	Queue string
	State string
}

const reapSQL = `
WITH expired AS MATERIALIZED (
  SELECT id FROM jobs
  WHERE state = 'running' AND lease_until < coalesce($2::timestamptz, now())
  ORDER BY lease_until
  LIMIT $1
  FOR UPDATE SKIP LOCKED
), j AS (
  UPDATE jobs
  SET state = (CASE WHEN attempt >= max_attempts THEN 'dead' ELSE 'ready' END)::job_state,
      run_at      = coalesce($2::timestamptz, now()),
      last_error  = 'lease expired',
      finished_at = CASE WHEN attempt >= max_attempts THEN coalesce($2::timestamptz, now()) END,
      lease_owner = NULL, lease_until = NULL
  FROM expired
  WHERE jobs.id = expired.id
  RETURNING jobs.id, jobs.queue, jobs.fence, jobs.state
), a AS (
  UPDATE attempts t
  SET outcome = 'expired', settled_at = coalesce($2::timestamptz, now())
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT j.id, j.queue, j.state::text, (SELECT count(*) FROM a) AS attempts_n FROM j`

// Reap expires one batch of overdue leases.
func (s *Store) Reap(ctx context.Context, batch int) ([]Reaped, error) {
	var out []Reaped
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		out = out[:0]
		args := []any{batch, s.now()}
		rows, err := tx.Query(ctx, reapSQL, args...)
		if err != nil {
			return tag(err, reapSQL, args)
		}
		var attemptsN int64 = -1
		for rows.Next() {
			var r Reaped
			if err := rows.Scan(&r.ID, &r.Queue, &r.State, &attemptsN); err != nil {
				rows.Close()
				return tag(err, reapSQL, args)
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			return tag(err, reapSQL, args)
		}
		if len(out) > 0 && attemptsN != int64(len(out)) {
			return s.invariantErr(ctx, "reaper expired %d jobs but closed %d attempts", len(out), attemptsN)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.m != nil {
		for _, r := range out {
			s.m.LeaseExpired.WithLabelValues(r.Queue).Inc()
			if r.State == "dead" {
				s.m.Dead.WithLabelValues(r.Queue).Inc()
			}
		}
	}
	return out, nil
}

type Fired struct {
	ScheduleID int64
	Queue      string
	Policy     string
	Inserted   int
}

const dueSchedulesSQL = `
SELECT id, queue, kind, payload, max_attempts, interval_seconds, next_fire_at, missed_policy,
       coalesce($2::timestamptz, now())
FROM schedules
WHERE enabled AND next_fire_at <= coalesce($2::timestamptz, now())
ORDER BY next_fire_at
LIMIT $1
FOR UPDATE SKIP LOCKED`

const materializeInsertSQL = `
INSERT INTO jobs (queue, kind, payload, max_attempts, run_at, schedule_id, fire_at)
VALUES ($1, $2, $3, $4, $5, $6, $5)
ON CONFLICT (schedule_id, fire_at) DO NOTHING`

const advanceScheduleSQL = `
UPDATE schedules SET next_fire_at = $2, updated_at = coalesce($3::timestamptz, now()) WHERE id = $1`

const scheduleBatch = 50

type dueSchedule struct {
	id          int64
	queue, kind string
	payload     []byte
	maxAttempts int32
	interval    int32
	next        time.Time
	policy      string
	now         time.Time
}

// Slots returns the due slots to create for one schedule and its new next_fire_at.
func Slots(next, now time.Time, interval time.Duration, policy string, maxCatchUp int) ([]time.Time, time.Time) {
	n := int64(now.Sub(next)/interval) + 1
	last := next.Add(time.Duration(n-1) * interval)
	newNext := last.Add(interval)
	switch policy {
	case "skip":
		if n == 1 {
			return []time.Time{last}, newNext
		}
		return nil, newNext
	case "catch_up":
		k := max(int64(0), n-int64(maxCatchUp))
		out := make([]time.Time, 0, n-k)
		for ; k < n; k++ {
			out = append(out, next.Add(time.Duration(k)*interval))
		}
		return out, newNext
	default:
		return []time.Time{last}, newNext
	}
}

// Materialize creates jobs for due schedule slots, in one transaction.
func (s *Store) Materialize(ctx context.Context, maxCatchUp int) ([]Fired, error) {
	var out []Fired
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		out = out[:0]
		rows, err := tx.Query(ctx, dueSchedulesSQL, scheduleBatch, s.now())
		if err != nil {
			return tag(err, dueSchedulesSQL, nil)
		}
		due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (dueSchedule, error) {
			var d dueSchedule
			err := r.Scan(&d.id, &d.queue, &d.kind, &d.payload, &d.maxAttempts, &d.interval, &d.next, &d.policy, &d.now)
			return d, err
		})
		if err != nil {
			return tag(err, dueSchedulesSQL, nil)
		}
		for _, d := range due {
			slots, newNext := Slots(d.next, d.now, time.Duration(d.interval)*time.Second, d.policy, maxCatchUp)
			f := Fired{ScheduleID: d.id, Queue: d.queue, Policy: d.policy}
			for _, slot := range slots {
				args := []any{d.queue, d.kind, d.payload, d.maxAttempts, slot, d.id}
				tagRes, err := tx.Exec(ctx, materializeInsertSQL, args...)
				if err != nil {
					return tag(err, materializeInsertSQL, args)
				}
				f.Inserted += int(tagRes.RowsAffected())
			}
			if _, err := tx.Exec(ctx, advanceScheduleSQL, d.id, newNext, s.now()); err != nil {
				return tag(err, advanceScheduleSQL, nil)
			}
			out = append(out, f)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.m != nil {
		for _, f := range out {
			s.m.ScheduleFired.WithLabelValues(f.Policy).Add(float64(f.Inserted))
		}
	}
	return out, nil
}

const retentionSQL = `
DELETE FROM jobs WHERE id IN (
  SELECT id FROM jobs
  WHERE state IN ('succeeded', 'cancelled')
    AND finished_at < coalesce($3::timestamptz, now()) - make_interval(secs => $1::float8)
  ORDER BY finished_at
  LIMIT $2
)`

func (s *Store) DeleteExpired(ctx context.Context, age time.Duration, batch int) (int64, error) {
	var n int64
	err := s.run(ctx, func(q querier) error {
		args := []any{age.Seconds(), batch, s.now()}
		t, err := q.Exec(ctx, retentionSQL, args...)
		n = t.RowsAffected()
		return tag(err, retentionSQL, args)
	})
	return n, err
}

type StateCount struct {
	Queue string
	State string
	Count int64
}

const countJobsSQL = `SELECT queue, state::text, count(*) FROM jobs GROUP BY 1, 2`

func (s *Store) CountJobs(ctx context.Context) ([]StateCount, error) {
	var out []StateCount
	err := s.run(ctx, func(q querier) error {
		rows, err := q.Query(ctx, countJobsSQL)
		if err != nil {
			return tag(err, countJobsSQL, nil)
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (StateCount, error) {
			var c StateCount
			err := r.Scan(&c.Queue, &c.State, &c.Count)
			return c, err
		})
		return err
	})
	return out, err
}

type ScheduleParams struct {
	Name            string
	Queue           string
	Kind            string
	Payload         []byte
	MaxAttempts     int32
	IntervalSeconds int32
	NextFireAt      *time.Time
	MissedPolicy    string
}

const upsertScheduleSQL = `
INSERT INTO schedules (name, queue, kind, payload, max_attempts, interval_seconds, next_fire_at, missed_policy)
VALUES ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, $9::timestamptz, now()), $8)
ON CONFLICT (name) DO UPDATE
SET queue = EXCLUDED.queue, kind = EXCLUDED.kind, payload = EXCLUDED.payload,
    max_attempts = EXCLUDED.max_attempts, interval_seconds = EXCLUDED.interval_seconds,
    missed_policy = EXCLUDED.missed_policy,
    next_fire_at = coalesce($7::timestamptz, schedules.next_fire_at),
    updated_at = coalesce($9::timestamptz, now())
RETURNING id`

func (s *Store) UpsertSchedule(ctx context.Context, p ScheduleParams) (int64, error) {
	if len(p.Payload) == 0 {
		p.Payload = []byte("{}")
	}
	var id int64
	err := s.run(ctx, func(q querier) error {
		args := []any{p.Name, p.Queue, p.Kind, p.Payload, p.MaxAttempts, p.IntervalSeconds, p.NextFireAt, p.MissedPolicy, s.now()}
		return tag(q.QueryRow(ctx, upsertScheduleSQL, args...).Scan(&id), upsertScheduleSQL, args)
	})
	return id, err
}

const setScheduleEnabledSQL = `
UPDATE schedules SET enabled = $2, updated_at = coalesce($3::timestamptz, now()) WHERE name = $1 RETURNING id`

func (s *Store) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	return s.run(ctx, func(q querier) error {
		var id int64
		err := q.QueryRow(ctx, setScheduleEnabledSQL, name, enabled, s.now()).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return tag(err, setScheduleEnabledSQL, nil)
	})
}

const readyQueuesSQL = `
SELECT q FROM unnest($1::text[]) AS t(q)
WHERE EXISTS (SELECT 1 FROM jobs WHERE queue = t.q AND state = 'ready' AND run_at <= coalesce($2::timestamptz, now()))`

// ReadyQueues returns the subset of queues that have at least one claimable job right now.
func (s *Store) ReadyQueues(ctx context.Context, queues []string) ([]string, error) {
	var out []string
	err := s.run(ctx, func(q querier) error {
		out = out[:0]
		rows, err := q.Query(ctx, readyQueuesSQL, queues, s.now())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			out = append(out, name)
		}
		return rows.Err()
	})
	return out, err
}
