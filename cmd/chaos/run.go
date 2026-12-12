package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"
	"google.golang.org/protobuf/types/known/timestamppb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/invariants"
	"github.com/whynotramaa/jobsched/internal/store"
)

const pgImage = "mirror.gcr.io/library/postgres:18-alpine"

type runOpts struct {
	bin    string
	dir    string
	settle time.Duration
	log    *slog.Logger
}

type Result struct {
	Violations []invariants.Violation `json:"violations"`
	Jobs       int                    `json:"jobs"`
	Terminal   int                    `json:"terminal"`
	Stale      int                    `json:"stale_rejections"`
	Replays    int                    `json:"replays"`
	Elapsed    time.Duration          `json:"elapsed"`
}

func (r Result) Failed() bool { return len(r.Violations) > 0 }

type cluster struct {
	o          runOpts
	s          Schedule
	pgName     string
	dsn        string
	schedulers []*proc
	workers    []*proc
	metrics    []string
	settleLogs []string
}

// Run executes one schedule against real processes and checks I1 to I10.
func Run(ctx context.Context, s Schedule, o runOpts) (Result, error) {
	start := time.Now()
	if err := os.MkdirAll(o.dir, 0o750); err != nil {
		return Result{}, err
	}
	c := &cluster{o: o, s: s, pgName: fmt.Sprintf("jobsched-chaos-%d-%d", os.Getpid(), time.Now().UnixNano())}
	pctx, cancelProcs := context.WithCancel(ctx)
	defer func() {
		cancelProcs()
		for _, p := range append(c.workers, c.schedulers...) {
			p.kill()
		}
		_ = docker(context.WithoutCancel(ctx), "rm", "-f", c.pgName)
	}()
	if err := c.startPG(ctx); err != nil {
		return Result{}, err
	}
	if err := c.startProcs(pctx); err != nil {
		return Result{}, err
	}
	conn, client, err := c.dial()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = conn.Close() }()
	if err := c.submit(ctx, client); err != nil {
		return Result{}, fmt.Errorf("submit workload: %w", err)
	}

	c.faults(ctx, pctx)
	_ = retry(ctx, 30*time.Second, func(ctx context.Context) error {
		_, err := client.SetScheduleEnabled(ctx, &jobschedv1.SetScheduleEnabledRequest{Name: "chaos-tick", Enabled: false})
		return err
	})

	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: c.dsn, MaxConns: 4})
	if err != nil {
		return Result{}, err
	}
	defer pool.Close()
	st := store.New(pool, store.Options{})
	deadline := time.Now().Add(o.settle)
	for time.Now().Before(deadline) {
		nt, err := invariants.Terminal(ctx, st)
		if err == nil && len(nt) == 0 {
			break
		}
		sleepCtx(ctx, 500*time.Millisecond)
	}
	res, err := c.check(ctx, st)
	res.Elapsed = time.Since(start)
	return res, err
}

func (c *cluster) startPG(ctx context.Context) error {
	port, err := freePort(ctx)
	if err != nil {
		return err
	}
	if err := docker(ctx, "run", "-d", "--name", c.pgName, "-e", "POSTGRES_PASSWORD=pg", "-p", hostPort(port)+":5432",
		pgImage, "postgres", "-c", "fsync=off", "-c", "max_connections=200"); err != nil {
		return err
	}
	c.dsn = "postgres://postgres:pg@" + hostPort(port) + "/postgres?sslmode=disable"
	if err := c.waitPG(ctx, time.Minute); err != nil {
		return err
	}
	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: c.dsn, MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	return store.Migrate(ctx, pool)
}

func (c *cluster) waitPG(ctx context.Context, d time.Duration) error {
	return retry(ctx, d, func(ctx context.Context) error {
		if err := docker(ctx, "exec", c.pgName, "pg_isready", "-U", "postgres", "-h", "127.0.0.1"); err != nil {
			return err
		}
		pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: c.dsn, MaxConns: 1})
		if err != nil {
			return err
		}
		defer pool.Close()
		return pool.Ping(ctx)
	})
}

func (c *cluster) startProcs(ctx context.Context) error {
	s := c.s
	var addrs []string
	for i := range 2 {
		gp, err := freePort(ctx)
		if err != nil {
			return err
		}
		mp, err := freePort(ctx)
		if err != nil {
			return err
		}
		addrs = append(addrs, hostPort(gp))
		c.metrics = append(c.metrics, "http://"+hostPort(mp)+"/metrics")
		p := &proc{
			name: fmt.Sprintf("schedulerd-%d", i), bin: filepath.Join(c.o.bin, "schedulerd"),
			log: filepath.Join(c.o.dir, fmt.Sprintf("schedulerd-%d.log", i)),
			args: []string{
				"--database-url", c.dsn, "--listen", hostPort(gp), "--metrics-listen", hostPort(mp), "--chaos-mode",
				"--lease", s.Lease.String(), "--reaper-interval", "200ms", "--materializer-interval", "200ms",
				"--hub-tick", "100ms", "--backoff-base", "100ms", "--backoff-cap", "1s", "--max-wait", "2s",
				"--statement-timeout", "3s", "--pool-max-conns", "20",
				"--chaos-seed", strconv.FormatUint(s.Seed*10+uint64(i), 10),
				"--chaos-drop-response", fmt.Sprint(s.rate(KindDropResponse)),
				"--chaos-delay-rate", fmt.Sprint(s.rate(KindDelay)), "--chaos-delay", "300ms",
			},
		}
		if err := p.start(ctx); err != nil {
			return err
		}
		c.schedulers = append(c.schedulers, p)
	}
	for i := range s.Workers {
		mp, err := freePort(ctx)
		if err != nil {
			return err
		}
		logPath := filepath.Join(c.o.dir, fmt.Sprintf("settle-%d.jsonl", i))
		c.settleLogs = append(c.settleLogs, logPath)
		p := &proc{
			name: fmt.Sprintf("worker-%d", i), bin: filepath.Join(c.o.bin, "worker"),
			log: filepath.Join(c.o.dir, fmt.Sprintf("worker-%d.log", i)),
			args: []string{
				"--addr", strings.Join(addrs, ","), "--worker-id", fmt.Sprintf("w%d", i), "--queues", "chaos",
				"--slots", "4", "--grace", "1s", "--poll-wait", "1s", "--metrics-listen", hostPort(mp),
				"--chaos-mode", "--settle-log", logPath,
				"--chaos-seed", strconv.FormatUint(s.Seed*1000+uint64(i), 10),
				"--chaos-drop-request", fmt.Sprint(s.rate(KindDropRequest)),
				"--chaos-delay-rate", fmt.Sprint(s.rate(KindDelay)), "--chaos-delay", "300ms",
			},
		}
		if err := p.start(ctx); err != nil {
			return err
		}
		c.workers = append(c.workers, p)
	}
	return nil
}

func (c *cluster) dial() (*grpc.ClientConn, jobschedv1.SchedulerServiceClient, error) {
	rb := manual.NewBuilderWithScheme("chaos")
	var st resolver.State
	for _, m := range c.schedulers {
		for i, a := range m.args {
			if a == "--listen" {
				st.Addresses = append(st.Addresses, resolver.Address{Addr: m.args[i+1]})
			}
		}
	}
	rb.InitialState(st)
	conn, err := grpc.NewClient("chaos:///s", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithResolvers(rb),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`))
	if err != nil {
		return nil, nil, err
	}
	return conn, jobschedv1.NewSchedulerServiceClient(conn), nil
}

func (c *cluster) submit(ctx context.Context, client jobschedv1.SchedulerServiceClient) error {
	for i := range c.s.Jobs {
		kind, payload := "sleep", fmt.Sprintf(`{"ms":%d}`, c.s.JobMs)
		switch {
		case i%10 == 9:
			kind, payload = "fail", `{}`
		case i%25 == 24:
			kind, payload = "fail", `{"permanent":true}`
		}
		req := &jobschedv1.SubmitJobRequest{Queue: "chaos", Kind: kind, Payload: []byte(payload), MaxAttempts: 20, IdempotencyKey: "job-" + strconv.Itoa(i)}
		if kind == "fail" {
			req.MaxAttempts = 3
		}
		if err := retry(ctx, 30*time.Second, func(ctx context.Context) error {
			_, err := client.SubmitJob(ctx, req)
			return err
		}); err != nil {
			return err
		}
	}
	return retry(ctx, 30*time.Second, func(ctx context.Context) error {
		_, err := client.UpsertSchedule(ctx, &jobschedv1.UpsertScheduleRequest{
			Name: "chaos-tick", Queue: "chaos", Kind: "noop", IntervalSeconds: 1, MissedPolicy: "catch_up",
			NextFireAt: timestamppb.New(time.Now().Add(-5 * time.Second)),
		})
		return err
	})
}

func (c *cluster) faults(ctx, pctx context.Context) {
	start := time.Now()
	var wg sync.WaitGroup
	for _, ev := range c.s.timed() {
		if !sleepCtx(ctx, time.Until(start.Add(ev.At))) {
			break
		}
		c.o.log.Info("fault", slog.String("event", ev.String()))
		switch ev.Kind {
		case KindKillWorker:
			p := c.workers[ev.Target%len(c.workers)]
			p.kill()
			wg.Go(func() { sleepCtx(ctx, 500*time.Millisecond); c.restart(pctx, p) })
		case KindKillScheduler:
			p := c.schedulers[ev.Target%len(c.schedulers)]
			p.kill()
			wg.Go(func() { sleepCtx(ctx, time.Second); c.restart(pctx, p) })
		case KindFreezeWorker:
			p := c.workers[ev.Target%len(c.workers)]
			p.signal(syscall.SIGSTOP)
			wg.Go(func() { sleepCtx(ctx, ev.For); p.signal(syscall.SIGCONT) })
		case KindRestartPG:
			if err := docker(ctx, "restart", "-t", "1", c.pgName); err != nil {
				c.o.log.Warn("restart pg", slog.String("err", err.Error()))
			}
		case KindPausePG:
			if err := docker(ctx, "pause", c.pgName); err == nil {
				wg.Go(func() {
					sleepCtx(ctx, ev.For)
					_ = docker(context.WithoutCancel(ctx), "unpause", c.pgName)
				})
			}
		}
	}
	sleepCtx(ctx, time.Until(start.Add(c.s.Duration)))
	wg.Wait()
	for _, p := range c.workers {
		p.signal(syscall.SIGCONT)
	}
	_ = docker(context.WithoutCancel(ctx), "unpause", c.pgName)
}

func (c *cluster) restart(ctx context.Context, p *proc) {
	if err := p.start(ctx); err != nil {
		c.o.log.Warn("restart failed", slog.String("proc", p.name), slog.String("err", err.Error()))
	}
}

func (c *cluster) check(ctx context.Context, st *store.Store) (Result, error) {
	var res Result
	nt, err := invariants.Terminal(ctx, st)
	if err != nil {
		return res, err
	}
	res.Violations = append(res.Violations, nt...)
	db, err := invariants.Database(ctx, st)
	if err != nil {
		return res, err
	}
	res.Violations = append(res.Violations, db...)

	var lines []invariants.SettleLine
	for _, path := range c.settleLogs {
		f, err := os.Open(path) // #nosec G304 -- harness-owned file
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		ls, err := invariants.ReadSettleLog(f)
		_ = f.Close()
		if err != nil {
			return res, err
		}
		lines = append(lines, ls...)
	}
	for _, l := range lines {
		if l.Reason == "STALE_FENCE" {
			res.Stale++
		}
		if l.Replayed {
			res.Replays++
		}
	}
	i9, err := invariants.SettleResponses(ctx, st, lines)
	if err != nil {
		return res, err
	}
	res.Violations = append(res.Violations, i9...)

	i10, err := invariants.Metrics(ctx, c.metrics)
	if err != nil {
		c.o.log.Warn("metrics scrape", slog.String("err", err.Error()))
	}
	res.Violations = append(res.Violations, i10...)
	for _, p := range c.schedulers {
		b, _ := os.ReadFile(p.log)
		if n := strings.Count(string(b), `"msg":"invariant violation"`); n > 0 {
			res.Violations = append(res.Violations, invariants.Violation{Invariant: "I10", Detail: fmt.Sprintf("%s logged %d invariant violations", p.name, n)})
		}
	}
	if err := st.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state IN ('succeeded','dead','cancelled')) FROM jobs`).Scan(&res.Jobs, &res.Terminal); err != nil {
		return res, err
	}
	return res, nil
}

func retry(ctx context.Context, d time.Duration, fn func(context.Context) error) error {
	deadline := time.Now().Add(d)
	for {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := fn(cctx)
		cancel()
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return err
		}
		sleepCtx(ctx, 200*time.Millisecond)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
