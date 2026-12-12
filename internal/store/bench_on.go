//go:build bench

package store

import "strings"

// BenchOptions exists only in bench builds. DisableAttemptInsert breaks the invariants on purpose (E10).
type BenchOptions struct {
	DisableAttemptInsert bool
}

var claimNoAttemptSQL = strings.Replace(ClaimSQL, `), opened AS (
  INSERT INTO attempts (job_id, fence, worker, claimed_at)
  SELECT id, fence, $3, coalesce($5::timestamptz, now()) FROM claimed
)`, ")", 1)

func (s *Store) ClaimSQL() string {
	if s.bench.DisableAttemptInsert {
		return claimNoAttemptSQL
	}
	return ClaimSQL
}
