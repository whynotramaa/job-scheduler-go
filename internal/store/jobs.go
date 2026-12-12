package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Job struct {
	ID             int64
	Queue          string
	Kind           string
	Payload        []byte
	State          string
	RunAt          time.Time
	Attempt        int32
	MaxAttempts    int32
	Fence          int64
	ReleaseCount   int32
	LeaseOwner     *string
	LeaseUntil     *time.Time
	IdempotencyKey *string
	ScheduleID     *int64
	FireAt         *time.Time
	LastError      *string
	Result         []byte
	CreatedAt      time.Time
	FinishedAt     *time.Time
}

type Attempt struct {
	JobID     int64
	Fence     int64
	Worker    string
	ClaimedAt time.Time
	Outcome   *string
	SettledAt *time.Time
}

const jobCols = `id, queue, kind, payload, state::text, run_at, attempt, max_attempts, fence, release_count,
  lease_owner, lease_until, idempotency_key, schedule_id, fire_at, last_error, result, created_at, finished_at`

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	err := row.Scan(&j.ID, &j.Queue, &j.Kind, &j.Payload, &j.State, &j.RunAt, &j.Attempt, &j.MaxAttempts,
		&j.Fence, &j.ReleaseCount, &j.LeaseOwner, &j.LeaseUntil, &j.IdempotencyKey, &j.ScheduleID,
		&j.FireAt, &j.LastError, &j.Result, &j.CreatedAt, &j.FinishedAt)
	return j, err
}

type SubmitParams struct {
	Queue          string
	Kind           string
	Payload        []byte
	RunAt          *time.Time
	MaxAttempts    int32
	IdempotencyKey *string
}

const submitSQL = `
INSERT INTO jobs (queue, kind, payload, run_at, max_attempts, idempotency_key)
VALUES ($1, $2, $3, coalesce($4::timestamptz, $7::timestamptz, now()), $5, $6)
ON CONFLICT (queue, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
RETURNING ` + jobCols

const submitExistingSQL = `
SELECT ` + jobCols + `, payload = $3::jsonb
FROM jobs WHERE queue = $1 AND idempotency_key = $2`

// SubmitJob inserts a job, or returns the original one for a matching idempotent resubmit.
func (s *Store) SubmitJob(ctx context.Context, p SubmitParams) (Job, bool, error) {
	if len(p.Payload) == 0 {
		p.Payload = []byte("{}")
	}
	var (
		job   Job
		dedup bool
	)
	err := s.run(ctx, func(q querier) error {
		for range 3 {
			args := []any{p.Queue, p.Kind, p.Payload, p.RunAt, p.MaxAttempts, p.IdempotencyKey, s.now()}
			j, err := scanJob(q.QueryRow(ctx, submitSQL, args...))
			if err == nil {
				job, dedup = j, false
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return tag(err, submitSQL, args)
			}
			var same bool
			row := q.QueryRow(ctx, submitExistingSQL, p.Queue, p.IdempotencyKey, p.Payload)
			err = row.Scan(&j.ID, &j.Queue, &j.Kind, &j.Payload, &j.State, &j.RunAt, &j.Attempt, &j.MaxAttempts,
				&j.Fence, &j.ReleaseCount, &j.LeaseOwner, &j.LeaseUntil, &j.IdempotencyKey, &j.ScheduleID,
				&j.FireAt, &j.LastError, &j.Result, &j.CreatedAt, &j.FinishedAt, &same)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // deleted by retention between the two statements
			}
			if err != nil {
				return tag(err, submitExistingSQL, nil)
			}
			if j.Kind != p.Kind || !same || j.MaxAttempts != p.MaxAttempts {
				return ErrIdempotencyConflict
			}
			job, dedup = j, true
			return nil
		}
		return ErrUnavailable
	})
	if err != nil {
		return Job{}, false, err
	}
	if s.m != nil {
		if dedup {
			s.m.Deduplicated.WithLabelValues(job.Queue).Inc()
		} else {
			s.m.Submitted.WithLabelValues(job.Queue).Inc()
		}
	}
	return job, dedup, nil
}

const getJobSQL = `SELECT ` + jobCols + ` FROM jobs WHERE id = $1`

const getAttemptsSQL = `
SELECT job_id, fence, worker, claimed_at, outcome, settled_at
FROM attempts WHERE job_id = $1 ORDER BY fence`

func (s *Store) GetJob(ctx context.Context, id int64) (Job, []Attempt, error) {
	var (
		job Job
		att []Attempt
	)
	err := s.run(ctx, func(q querier) error {
		var err error
		job, err = scanJob(q.QueryRow(ctx, getJobSQL, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return tag(err, getJobSQL, []any{id})
		}
		rows, err := q.Query(ctx, getAttemptsSQL, id)
		if err != nil {
			return tag(err, getAttemptsSQL, []any{id})
		}
		att, err = pgx.CollectRows(rows, scanAttempt)
		return err
	})
	return job, att, err
}

func scanAttempt(row pgx.CollectableRow) (Attempt, error) {
	var a Attempt
	err := row.Scan(&a.JobID, &a.Fence, &a.Worker, &a.ClaimedAt, &a.Outcome, &a.SettledAt)
	return a, err
}

const cancelSQL = `
UPDATE jobs SET state = 'cancelled', finished_at = coalesce($2::timestamptz, now())
WHERE id = $1 AND state = 'ready'
RETURNING id`

const jobStateSQL = `SELECT state::text FROM jobs WHERE id = $1`

func (s *Store) CancelJob(ctx context.Context, id int64) error {
	return s.run(ctx, func(q querier) error {
		var got int64
		err := q.QueryRow(ctx, cancelSQL, id, s.now()).Scan(&got)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return tag(err, cancelSQL, []any{id})
		}
		var state string
		err = q.QueryRow(ctx, jobStateSQL, id).Scan(&state)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return tag(err, jobStateSQL, []any{id})
		case state == "cancelled":
			return nil
		default:
			return ErrNotCancellable
		}
	})
}

const requeueSQL = `
UPDATE jobs
SET state = 'ready', attempt = 0, release_count = 0, run_at = coalesce($2::timestamptz, now()), finished_at = NULL
WHERE id = ANY($1) AND state = 'dead'
RETURNING id`

func (s *Store) RequeueDead(ctx context.Context, ids []int64) (requeued, skipped []int64, err error) {
	err = s.run(ctx, func(q querier) error {
		rows, err := q.Query(ctx, requeueSQL, ids, s.now())
		if err != nil {
			return tag(err, requeueSQL, []any{ids})
		}
		requeued, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return tag(err, requeueSQL, []any{ids})
	})
	if err != nil {
		return nil, nil, err
	}
	done := make(map[int64]bool, len(requeued))
	for _, id := range requeued {
		done[id] = true
	}
	for _, id := range ids {
		if !done[id] {
			skipped = append(skipped, id)
		}
	}
	return requeued, skipped, nil
}
