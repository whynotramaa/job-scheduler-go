package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/config"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/scheduler"
	"github.com/whynotramaa/jobsched/internal/server"
	"github.com/whynotramaa/jobsched/internal/store"
)

const (
	rpcTimeout    = 10 * time.Second
	drainDeadline = 15 * time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	args, migrateOnly := os.Args[1:], false
	if len(args) > 0 && args[0] == "migrate" {
		args, migrateOnly = args[1:], true
	}
	var cfg config.Scheduler
	if err := config.Parse("schedulerd", &cfg, args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if migrateOnly {
		os.Exit(migrate(cfg, log))
	}
	os.Exit(serve(cfg, log))
}

func migrate(cfg config.Scheduler, log *slog.Logger) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: cfg.DatabaseURL, MaxConns: 2})
	if err == nil {
		defer pool.Close()
		err = store.Migrate(ctx, pool)
	}
	if err != nil {
		log.Error("migrate failed", slog.String("err", err.Error()))
		return 1
	}
	log.Info("migrations applied")
	return 0
}

func serve(cfg config.Scheduler, log *slog.Logger) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error("schedulerd exited", slog.String("err", err.Error()))
		return 1
	}
	return 0
}

func run(ctx context.Context, cfg config.Scheduler, log *slog.Logger) error {
	pool, err := store.OpenPool(ctx, store.PoolConfig{
		DSN: cfg.DatabaseURL, MaxConns: int32(cfg.PoolMaxConns), // #nosec G115 -- validated positive and small
		StatementTimeout: cfg.StatementTimeout, IdleInTxTimeout: cfg.IdleInTxTimeout,
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	if cfg.Migrate {
		if err := store.Migrate(ctx, pool); err != nil {
			return err
		}
		log.Info("migrations applied")
	}

	reg := metrics.NewRegistry()
	m := metrics.NewScheduler(reg)
	rnd := clock.NewRand(uint64(time.Now().UnixNano())) // #nosec G115 -- jitter seed only
	st := store.New(pool, store.Options{Metrics: m, Logger: log, ChaosMode: cfg.ChaosMode, Rand: rnd})
	hub := scheduler.NewHub()
	loops := scheduler.NewLoops(st, hub, scheduler.Config{
		HubTick: cfg.HubTick, ReaperInterval: cfg.ReaperInterval, ReaperBatch: cfg.ReaperBatch,
		MaterializerInterval: cfg.MaterializerInterval, MaxCatchUp: cfg.MaxCatchUp,
		RetentionInterval: cfg.RetentionInterval, RetentionAge: cfg.RetentionAge, RetentionBatch: cfg.RetentionBatch,
	}, m, log, rnd)
	schedAPI, workerAPI := server.New(st, hub, server.Config{
		Lease: cfg.Lease, MaxClaimBatch: cfg.MaxClaimBatch, MaxHeartbeatBatch: cfg.MaxHeartbeatBatch,
		MaxWait: cfg.MaxWait, BackoffBase: cfg.BackoffBase, BackoffCap: cfg.BackoffCap, ReleaseCap: cfg.ReleaseCap,
		DefaultMaxAttempts: cfg.DefaultMaxAttempts, PayloadMaxBytes: cfg.PayloadMaxBytes,
		ResultMaxBytes: cfg.ResultMaxBytes, ErrorMaxBytes: cfg.ErrorMaxBytes,
	}, rnd, log)

	interceptors := []grpc.UnaryServerInterceptor{server.Observe(m, rpcTimeout, cfg.MaxWait)}
	if cfg.ChaosMode {
		interceptors = append(interceptors, server.ChaosServer(cfg.Chaos))
		log.Warn("chaos mode enabled", slog.Any("faults", cfg.Chaos))
	}
	gs := grpc.NewServer(grpc.ChainUnaryInterceptor(interceptors...))
	jobschedv1.RegisterSchedulerServiceServer(gs, schedAPI)
	jobschedv1.RegisterWorkerServiceServer(gs, workerAPI)
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)

	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("schedulerd listening", slog.String("grpc", ln.Addr().String()), slog.String("metrics", cfg.MetricsListen))

	loopCtx, stopLoops := context.WithCancel(context.WithoutCancel(ctx))
	defer stopLoops()
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return loops.Run(loopCtx) })
	g.Go(func() error { return metrics.Serve(loopCtx, cfg.MetricsListen, reg, st.Ping) })
	g.Go(func() error { return gs.Serve(ln) })
	g.Go(func() error {
		<-gctx.Done()
		log.Info("shutting down")
		hs.Shutdown()
		hub.Close()
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(drainDeadline):
			gs.Stop()
		}
		stopLoops()
		return nil
	})
	return g.Wait()
}
