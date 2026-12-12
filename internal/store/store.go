package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/metrics"
)

var (
	ErrNotFound            = errors.New("store: not found")
	ErrStaleFence          = errors.New("store: stale fence")
	ErrIdempotencyConflict = errors.New("store: idempotency key reused with a different request")
	ErrNotCancellable      = errors.New("store: job is not cancellable")
	ErrInternalInvariant   = errors.New("store: internal invariant violated")
	ErrUnavailable         = errors.New("store: unavailable")
)

type PoolConfig struct {
	DSN              string
	MaxConns         int32
	StatementTimeout time.Duration
	IdleInTxTimeout  time.Duration
}

func OpenPool(ctx context.Context, c PoolConfig) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(c.DSN)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	if c.MaxConns > 0 {
		cfg.MaxConns = c.MaxConns
	}
	rp := cfg.ConnConfig.RuntimeParams
	if c.StatementTimeout > 0 {
		rp["statement_timeout"] = strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	}
	if c.IdleInTxTimeout > 0 {
		rp["idle_in_transaction_session_timeout"] = strconv.FormatInt(c.IdleInTxTimeout.Milliseconds(), 10)
	}
	rp["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	return pool, nil
}

type Options struct {
	Clock     clock.Clock
	Metrics   *metrics.Scheduler
	Logger    *slog.Logger
	ChaosMode bool
	Rand      clock.Rand
	Bench     BenchOptions
}

type Store struct {
	pool  *pgxpool.Pool
	clock clock.Clock
	m     *metrics.Scheduler
	log   *slog.Logger
	chaos bool
	rand  clock.Rand
	bench BenchOptions
}

func New(pool *pgxpool.Pool, o Options) *Store {
	if o.Clock == nil {
		o.Clock = clock.DB{}
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Rand == nil {
		o.Rand = clock.NewRand(uint64(time.Now().UnixNano()))
	}
	return &Store{pool: pool, clock: o.Clock, m: o.Metrics, log: o.Logger, chaos: o.ChaosMode, rand: o.Rand, bench: o.Bench}
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) now() *time.Time { return s.clock.SQLNow() }

func (s *Store) Ping(ctx context.Context) error {
	return s.run(ctx, func(q querier) error {
		_, err := q.Exec(ctx, "SELECT 1")
		return err
	})
}

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type stmtError struct {
	sql  string
	args []any
	err  error
}

func (e *stmtError) Error() string { return e.err.Error() }
func (e *stmtError) Unwrap() error { return e.err }

func tag(err error, sql string, args []any) error {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return &stmtError{sql: sql, args: args, err: err}
}

const maxTxRetries = 3

func (s *Store) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	start := time.Now()
	c, err := s.pool.Acquire(ctx)
	if s.m != nil {
		s.m.PoolAcquire.Observe(time.Since(start).Seconds())
	}
	if err != nil {
		return nil, s.mapErr(ctx, err)
	}
	return c, nil
}

// run executes fn outside an explicit transaction, retrying on deadlock or serialization failure.
func (s *Store) run(ctx context.Context, fn func(q querier) error) error {
	return s.retry(ctx, func() error {
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		return fn(c)
	})
}

// WithTx runs fn in a READ COMMITTED transaction. It retries on 40P01 and 40001 only.
func (s *Store) WithTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return s.retry(ctx, func() error {
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return err
		}
		return tx.Commit(ctx)
	})
}

func (s *Store) retry(ctx context.Context, fn func() error) error {
	for i := 0; ; i++ {
		err := fn()
		if err == nil {
			return nil
		}
		if i < maxTxRetries && isRetryable(err) {
			t := time.NewTimer(time.Duration((1 + s.rand.Float64()) * float64(time.Duration(i+1)*5*time.Millisecond)))
			select {
			case <-ctx.Done():
				t.Stop()
				return s.mapErr(ctx, ctx.Err())
			case <-t.C:
			}
			continue
		}
		return s.mapErr(ctx, err)
	}
}

func isRetryable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40P01" || pg.Code == "40001")
}

func (s *Store) mapErr(ctx context.Context, err error) error {
	for _, sentinel := range []error{ErrNotFound, ErrStaleFence, ErrIdempotencyConflict, ErrNotCancellable, ErrInternalInvariant, ErrUnavailable} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23514", "23502", "23503", "23505":
			s.invariant(ctx, err)
			return fmt.Errorf("%w: %s", ErrInternalInvariant, pg.Message)
		case "57014", "57P01", "57P02", "57P03", "53300", "40P01", "40001":
			return fmt.Errorf("%w: %s", ErrUnavailable, pg.Message)
		}
		if len(pg.Code) == 2+3 && pg.Code[:2] == "08" {
			return fmt.Errorf("%w: %s", ErrUnavailable, pg.Message)
		}
		return fmt.Errorf("store: %w", err)
	}
	var ne net.Error
	var ce *pgconn.ConnectError
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) || errors.As(err, &ce) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

func (s *Store) invariantErr(ctx context.Context, format string, args ...any) error {
	err := fmt.Errorf("%w: "+format, append([]any{ErrInternalInvariant}, args...)...)
	s.invariant(ctx, err)
	return err
}

func (s *Store) invariant(ctx context.Context, err error) {
	if s.m != nil {
		s.m.InvariantViolations.Inc()
	}
	attrs := []any{slog.String("err", err.Error())}
	var se *stmtError
	if errors.As(err, &se) {
		attrs = append(attrs, slog.String("sql", se.sql), slog.Any("params", se.args))
	}
	s.log.ErrorContext(ctx, "invariant violation", attrs...)
}
