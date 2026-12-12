package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type ClaimedJob struct {
	ID          int64
	Queue       string
	Kind        string
	Payload     []byte
	Fence       int64
	Attempt     int32
	MaxAttempts int32
	RunAt       time.Time
	ClaimedAt   time.Time
}

type JobRef struct {
	ID    int64
	Fence int64
}

const ClaimSQL = `
WITH picked AS MATERIALIZED (
  SELECT id FROM jobs
  WHERE queue = $1 AND state = 'ready' AND run_at <= coalesce($5::timestamptz, now())
  ORDER BY run_at, id
  LIMIT $2
  FOR UPDATE SKIP LOCKED
), claimed AS (
  UPDATE jobs j
  SET state       = 'running',
      attempt     = j.attempt + 1,
      fence       = j.fence + 1,
      lease_owner = $3,
      lease_until = coalesce($5::timestamptz, now()) + make_interval(secs => $4::float8)
  FROM picked
  WHERE j.id = picked.id
  RETURNING j.id, j.queue, j.kind, j.payload, j.fence, j.attempt, j.max_attempts, j.run_at
), opened AS (
  INSERT INTO attempts (job_id, fence, worker, claimed_at)
  SELECT id, fence, $3, coalesce($5::timestamptz, now()) FROM claimed
)
SELECT c.*, coalesce($5::timestamptz, now()) FROM claimed c`

const execLogStartSQL = `
INSERT INTO exec_log (job_id, fence, worker, event)
SELECT id, fence, $3, 'start' FROM unnest($1::bigint[], $2::bigint[]) AS t(id, fence)`

// Claim claims up to max jobs from the queues in priority order.
func (s *Store) Claim(ctx context.Context, worker string, queues []string, maxJobs int, lease time.Duration) ([]ClaimedJob, error) {
	out := make([]ClaimedJob, 0, maxJobs)
	sql := s.ClaimSQL()
	for _, queue := range queues {
		remaining := maxJobs - len(out)
		if remaining <= 0 {
			break
		}
		var batch []ClaimedJob
		start := time.Now()
		err := s.run(ctx, func(q querier) error {
			args := []any{queue, remaining, worker, lease.Seconds(), s.now()}
			rows, err := q.Query(ctx, sql, args...)
			if err != nil {
				return tag(err, sql, args)
			}
			batch, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ClaimedJob, error) {
				var c ClaimedJob
				err := r.Scan(&c.ID, &c.Queue, &c.Kind, &c.Payload, &c.Fence, &c.Attempt, &c.MaxAttempts, &c.RunAt, &c.ClaimedAt)
				return c, err
			})
			return tag(err, sql, args)
		})
		if s.m != nil {
			s.m.ClaimDuration.Observe(time.Since(start).Seconds())
		}
		if err != nil {
			if len(out) > 0 {
				break
			}
			return nil, err
		}
		slices.SortFunc(batch, func(a, b ClaimedJob) int {
			if c := a.RunAt.Compare(b.RunAt); c != 0 {
				return c
			}
			return int(a.ID - b.ID)
		})
		for _, c := range batch {
			if s.m != nil {
				s.m.DispatchDelay.WithLabelValues(c.Queue).Observe(max(0, c.ClaimedAt.Sub(c.RunAt).Seconds()))
			}
		}
		out = append(out, batch...)
	}
	if s.chaos && len(out) > 0 {
		ids, fences := make([]int64, len(out)), make([]int64, len(out))
		for i, c := range out {
			ids[i], fences[i] = c.ID, c.Fence
		}
		_ = s.run(ctx, func(q querier) error {
			_, err := q.Exec(ctx, execLogStartSQL, ids, fences, worker)
			return err
		})
	}
	return out, nil
}

const heartbeatSQL = `
WITH locked AS MATERIALIZED (
  SELECT j.id
  FROM jobs j
  JOIN unnest($1::bigint[], $2::bigint[]) AS h(id, fence) ON j.id = h.id
  WHERE j.fence = h.fence AND j.state = 'running'
  ORDER BY j.id
  FOR UPDATE OF j
)
UPDATE jobs j
SET lease_until = coalesce($4::timestamptz, now()) + make_interval(secs => $3::float8)
FROM locked
WHERE j.id = locked.id
RETURNING j.id`

// Heartbeat extends the leases of the given attempts and returns the ones that are lost.
func (s *Store) Heartbeat(ctx context.Context, refs []JobRef, lease time.Duration) ([]JobRef, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	ids, fences := make([]int64, len(refs)), make([]int64, len(refs))
	for i, r := range refs {
		ids[i], fences[i] = r.ID, r.Fence
	}
	var alive map[int64]bool
	err := s.run(ctx, func(q querier) error {
		args := []any{ids, fences, lease.Seconds(), s.now()}
		rows, err := q.Query(ctx, heartbeatSQL, args...)
		if err != nil {
			return tag(err, heartbeatSQL, args)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return tag(err, heartbeatSQL, args)
		}
		alive = make(map[int64]bool, len(got))
		for _, id := range got {
			alive[id] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var lost []JobRef
	for _, r := range refs {
		if !alive[r.ID] {
			lost = append(lost, r)
		}
	}
	return lost, nil
}
