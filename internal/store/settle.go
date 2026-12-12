package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeReleased  = "released"
	OutcomeExpired   = "expired"
)

type SettleResult struct {
	Replayed bool
	State    string
	Queue    string
}

const completeSQL = `
WITH j AS (
  UPDATE jobs
  SET state = 'succeeded', result = $3, finished_at = coalesce($4::timestamptz, now()),
      lease_owner = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence, state, queue
), a AS (
  UPDATE attempts t
  SET outcome = 'succeeded', settled_at = coalesce($4::timestamptz, now())
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j), (SELECT count(*) FROM a), (SELECT state::text FROM j), (SELECT queue FROM j)`

const failSQL = `
WITH j AS (
  UPDATE jobs
  SET state = (CASE WHEN $5::bool OR attempt >= max_attempts THEN 'dead' ELSE 'ready' END)::job_state,
      run_at = CASE WHEN $5::bool OR attempt >= max_attempts THEN run_at
                    ELSE coalesce($4::timestamptz, now())
                         + make_interval(secs => $6::float8 * least($8::float8, $7::float8 * power(2::float8, attempt - 1)))
               END,
      finished_at = CASE WHEN $5::bool OR attempt >= max_attempts THEN coalesce($4::timestamptz, now()) END,
      last_error  = $3,
      lease_owner = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence, state, queue
), a AS (
  UPDATE attempts t
  SET outcome = 'failed', settled_at = coalesce($4::timestamptz, now())
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j), (SELECT count(*) FROM a), (SELECT state::text FROM j), (SELECT queue FROM j)`

const releaseSQL = `
WITH j AS (
  UPDATE jobs
  SET state = (CASE WHEN release_count >= $3 AND attempt >= max_attempts
                    THEN 'dead' ELSE 'ready' END)::job_state,
      attempt       = CASE WHEN release_count < $3 THEN attempt - 1 ELSE attempt END,
      release_count = release_count + 1,
      run_at        = coalesce($4::timestamptz, now()),
      finished_at   = CASE WHEN release_count >= $3 AND attempt >= max_attempts THEN coalesce($4::timestamptz, now()) END,
      lease_owner   = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence, state, queue
), a AS (
  UPDATE attempts t
  SET outcome = 'released', settled_at = coalesce($4::timestamptz, now())
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j), (SELECT count(*) FROM a), (SELECT state::text FROM j), (SELECT queue FROM j)`

const attemptOutcomeSQL = `SELECT outcome FROM attempts WHERE job_id = $1 AND fence = $2`

const execLogRejectSQL = `
INSERT INTO exec_log (job_id, fence, worker, event, detail) VALUES ($1, $2, $3, 'settle_rejected', $4)`

func (s *Store) Complete(ctx context.Context, worker string, ref JobRef, result []byte) (SettleResult, error) {
	return s.settle(ctx, "Complete", OutcomeSucceeded, worker, ref, completeSQL,
		[]any{ref.ID, ref.Fence, result, s.now()})
}

type FailParams struct {
	Error       string
	Permanent   bool
	Jitter      float64
	BackoffBase time.Duration
	BackoffCap  time.Duration
}

func (s *Store) Fail(ctx context.Context, worker string, ref JobRef, p FailParams) (SettleResult, error) {
	r, err := s.settle(ctx, "Fail", OutcomeFailed, worker, ref, failSQL,
		[]any{ref.ID, ref.Fence, p.Error, s.now(), p.Permanent, p.Jitter, p.BackoffBase.Seconds(), p.BackoffCap.Seconds()})
	if err == nil && !r.Replayed && s.m != nil {
		if r.State == "dead" {
			s.m.Dead.WithLabelValues(r.Queue).Inc()
		} else {
			s.m.Retries.WithLabelValues(r.Queue).Inc()
		}
	}
	return r, err
}

func (s *Store) Release(ctx context.Context, worker string, ref JobRef, releaseCap int) (SettleResult, error) {
	r, err := s.settle(ctx, "Release", OutcomeReleased, worker, ref, releaseSQL,
		[]any{ref.ID, ref.Fence, releaseCap, s.now()})
	if err == nil && !r.Replayed && r.State == "dead" && s.m != nil {
		s.m.Dead.WithLabelValues(r.Queue).Inc()
	}
	return r, err
}

func (s *Store) settle(ctx context.Context, rpc, outcome, worker string, ref JobRef, sql string, args []any) (SettleResult, error) {
	var (
		res   SettleResult
		stale bool
	)
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		res, stale = SettleResult{}, false
		var (
			jobsN, attemptsN int64
			state, queue     *string
		)
		if err := tx.QueryRow(ctx, sql, args...).Scan(&jobsN, &attemptsN, &state, &queue); err != nil {
			return tag(err, sql, args)
		}
		if jobsN == 1 {
			if attemptsN != 1 {
				return s.invariantErr(ctx, "%s applied to job %d fence %d without an open attempt", rpc, ref.ID, ref.Fence)
			}
			res.State, res.Queue = *state, *queue
			return nil
		}
		var recorded *string
		err := tx.QueryRow(ctx, attemptOutcomeSQL, ref.ID, ref.Fence).Scan(&recorded)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return tag(err, attemptOutcomeSQL, []any{ref.ID, ref.Fence})
		case recorded == nil:
			return s.invariantErr(ctx, "%s matched no running job but attempt %d of job %d is open", rpc, ref.Fence, ref.ID)
		case *recorded == outcome:
			res.Replayed = true
			return nil
		}
		stale = true
		if s.chaos {
			detail := fmt.Sprintf("requested=%s recorded=%s", outcome, *recorded)
			if _, err := tx.Exec(ctx, execLogRejectSQL, ref.ID, ref.Fence, worker, detail); err != nil {
				return tag(err, execLogRejectSQL, nil)
			}
		}
		return nil
	})
	if err != nil {
		return SettleResult{}, err
	}
	if stale {
		if s.m != nil {
			s.m.SettleRejected.WithLabelValues(rpc).Inc()
		}
		return SettleResult{}, ErrStaleFence
	}
	if res.Replayed && s.m != nil {
		s.m.SettleReplayed.WithLabelValues(rpc).Inc()
	}
	return res, nil
}
