package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Violation struct {
	Invariant string
	JobID     int64
	Detail    string
}

var invariantQueries = []struct{ id, sql string }{
	{"I2", `
SELECT j.id, 'succeeded job without a succeeded attempt at its fence'
FROM jobs j WHERE j.state = 'succeeded' AND NOT EXISTS (
  SELECT 1 FROM attempts a WHERE a.job_id = j.id AND a.fence = j.fence AND a.outcome = 'succeeded')
UNION ALL
SELECT a.job_id, 'succeeded attempt on a job that is not succeeded'
FROM attempts a JOIN jobs j ON j.id = a.job_id WHERE a.outcome = 'succeeded' AND j.state <> 'succeeded'
UNION ALL
SELECT job_id, 'more than one succeeded attempt'
FROM attempts WHERE outcome = 'succeeded' GROUP BY job_id HAVING count(*) > 1`},
	{"I3", `
SELECT min(id), 'duplicate schedule slot ' || schedule_id || ' at ' || fire_at
FROM jobs WHERE schedule_id IS NOT NULL GROUP BY schedule_id, fire_at HAVING count(*) > 1`},
	{"I4", `
SELECT id, 'attempt out of bounds' FROM jobs WHERE attempt < 0 OR attempt > max_attempts
   OR (state = 'ready' AND attempt >= max_attempts)`},
	{"I6", `
SELECT id, 'running state disagrees with lease columns'
FROM jobs WHERE (state = 'running') <> (lease_owner IS NOT NULL AND lease_until IS NOT NULL)`},
	{"I7", `
SELECT j.id, 'running job open attempts=' || count(a.fence) || ' at fence ' || j.fence
FROM jobs j LEFT JOIN attempts a ON a.job_id = j.id AND a.outcome IS NULL
WHERE j.state = 'running'
GROUP BY j.id, j.fence
HAVING count(a.fence) <> 1 OR bool_or(a.fence <> j.fence)
UNION ALL
SELECT j.id, 'open attempt on a job that is not running'
FROM jobs j JOIN attempts a ON a.job_id = j.id AND a.outcome IS NULL WHERE j.state <> 'running'`},
	{"I8", `
SELECT j.id, 'attempt fences are not 1..' || j.fence
FROM jobs j LEFT JOIN attempts a ON a.job_id = j.id
GROUP BY j.id, j.fence
HAVING count(a.fence) <> j.fence OR coalesce(max(a.fence), 0) <> j.fence OR coalesce(min(a.fence), 1) <> 1`},
}

// CheckInvariants runs the query-based invariants (I2, I3, I4, I6, I7, I8) over the whole database.
func (s *Store) CheckInvariants(ctx context.Context) ([]Violation, error) {
	var out []Violation
	err := s.run(ctx, func(q querier) error {
		out = out[:0]
		for _, iq := range invariantQueries {
			rows, err := q.Query(ctx, iq.sql)
			if err != nil {
				return tag(err, iq.sql, nil)
			}
			vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Violation, error) {
				v := Violation{Invariant: iq.id}
				err := r.Scan(&v.JobID, &v.Detail)
				return v, err
			})
			if err != nil {
				return tag(err, iq.sql, nil)
			}
			out = append(out, vs...)
		}
		return nil
	})
	return out, err
}

const nonTerminalSQL = `SELECT id, state::text FROM jobs WHERE state IN ('ready', 'running') ORDER BY id`

// NonTerminal lists jobs that have not reached a terminal state (I1).
func (s *Store) NonTerminal(ctx context.Context) ([]Violation, error) {
	var out []Violation
	err := s.run(ctx, func(q querier) error {
		rows, err := q.Query(ctx, nonTerminalSQL)
		if err != nil {
			return tag(err, nonTerminalSQL, nil)
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Violation, error) {
			v := Violation{Invariant: "I1"}
			err := r.Scan(&v.JobID, &v.Detail)
			return v, err
		})
		return err
	})
	return out, err
}

const attemptOutcomesSQL = `SELECT job_id, fence, outcome FROM attempts WHERE outcome IS NOT NULL`

// AttemptOutcomes returns every recorded outcome keyed by attempt, for I9.
func (s *Store) AttemptOutcomes(ctx context.Context) (map[JobRef]string, error) {
	out := map[JobRef]string{}
	err := s.run(ctx, func(q querier) error {
		rows, err := q.Query(ctx, attemptOutcomesSQL)
		if err != nil {
			return tag(err, attemptOutcomesSQL, nil)
		}
		defer rows.Close()
		for rows.Next() {
			var r JobRef
			var o string
			if err := rows.Scan(&r.ID, &r.Fence, &o); err != nil {
				return err
			}
			out[r] = o
		}
		return rows.Err()
	})
	return out, err
}
