package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"

	"github.com/whynotramaa/jobsched/internal/config"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/server"
	"github.com/whynotramaa/jobsched/pkg/worker"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var cfg config.Worker
	if err := config.Parse("worker", &cfg, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(serve(cfg, log))
}

func serve(cfg config.Worker, log *slog.Logger) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error("worker exited", slog.String("err", err.Error()))
		return 1
	}
	return 0
}

func run(ctx context.Context, cfg config.Worker, log *slog.Logger) error {
	if cfg.WorkerID == "" {
		host, _ := os.Hostname()
		cfg.WorkerID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
	}
	var settleLog *os.File
	if cfg.ChaosMode {
		opts = append(opts, grpc.WithUnaryInterceptor(server.ChaosClient(cfg.Chaos)))
		if cfg.SettleLog != "" {
			f, err := os.OpenFile(cfg.SettleLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			settleLog = f
		}
	}
	addrs := strings.Split(cfg.Addr, ",")
	rb := manual.NewBuilderWithScheme("jobsched")
	state := resolver.State{}
	for _, a := range addrs {
		state.Addresses = append(state.Addresses, resolver.Address{Addr: strings.TrimSpace(a)})
	}
	rb.InitialState(state)
	opts = append(opts, grpc.WithResolvers(rb))
	conn, err := grpc.NewClient("jobsched:///scheduler", opts...)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	reg := metrics.NewRegistry()
	wcfg := worker.Config{
		Conn: conn, WorkerID: cfg.WorkerID, Queues: strings.Split(cfg.Queues, ","), Slots: cfg.Slots,
		Grace: cfg.Grace, PollWait: cfg.PollWait, Logger: log, Metrics: metrics.NewWorker(reg),
		Handlers: map[string]worker.Handler{"noop": noop, "sleep": sleepHandler, "fail": fail},
	}
	if settleLog != nil {
		wcfg.SettleLog = settleLog
	}
	w, err := worker.New(wcfg)
	if err != nil {
		return err
	}
	mctx, stopMetrics := context.WithCancel(context.WithoutCancel(ctx))
	g := errgroup.Group{}
	g.Go(func() error { return metrics.Serve(mctx, cfg.MetricsListen, reg, nil) })
	log.Info("worker started", slog.String("worker_id", cfg.WorkerID), slog.String("queues", cfg.Queues), slog.Int("slots", cfg.Slots))
	err = w.Run(ctx)
	stopMetrics()
	return errors.Join(err, g.Wait())
}

func noop(context.Context, worker.Job) ([]byte, error) { return []byte(`{"ok":true}`), nil }

func sleepHandler(ctx context.Context, j worker.Job) ([]byte, error) {
	var p struct {
		Ms int `json:"ms"`
	}
	_ = json.Unmarshal(j.Payload, &p)
	t := time.NewTimer(time.Duration(p.Ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return []byte(`{"slept_ms":` + fmt.Sprint(p.Ms) + `}`), nil
	}
}

func fail(_ context.Context, j worker.Job) ([]byte, error) {
	var p struct {
		Permanent bool `json:"permanent"`
	}
	_ = json.Unmarshal(j.Payload, &p)
	err := fmt.Errorf("fail handler, attempt %d", j.Attempt)
	if p.Permanent {
		return nil, worker.Permanent(err)
	}
	return nil, err
}
