//go:build !bench

package store

type BenchOptions struct{}

func (s *Store) ClaimSQL() string { return ClaimSQL }
