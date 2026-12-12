package scheduler

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/store"
)

type Store interface {
	Reap(ctx context.Context, batch int) ([]store.Reaped, error)
	Materialize(ctx context.Context, maxCatchUp int) ([]store.Fired, error)
	DeleteExpired(ctx context.Context, age time.Duration, batch int) (int64, error)
	CountJobs(ctx context.Context) ([]store.StateCount, error)
	ReadyQueues(ctx context.Context, queues []string) ([]string, error)
}

type Config struct {
	HubTick              time.Duration
	ReaperInterval       time.Duration
	ReaperBatch          int
	MaterializerInterval time.Duration
	MaxCatchUp           int
	RetentionInterval    time.Duration
	RetentionAge         time.Duration
	RetentionBatch       int
	GaugeInterval        time.Duration
}

type Loops struct {
	store Store
	hub   *Hub
	cfg   Config
	m     *metrics.Scheduler
	log   *slog.Logger
	rand  clock.Rand
}

func NewLoops(s Store, hub *Hub, cfg Config, m *metrics.Scheduler, log *slog.Logger, r clock.Rand) *Loops {
	if cfg.GaugeInterval <= 0 {
		cfg.GaugeInterval = 10 * time.Second
	}
	return &Loops{store: s, hub: hub, cfg: cfg, m: m, log: log, rand: r}
}

// Run blocks until ctx is cancelled. Every loop is safe to run on every instance at once.
func (l *Loops) Run(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return l.every(ctx, l.cfg.HubTick, 0.2, l.tickHub) })
	g.Go(func() error { return l.every(ctx, l.cfg.ReaperInterval, 0.1, l.ReapOnce) })
	g.Go(func() error { return l.every(ctx, l.cfg.MaterializerInterval, 0.1, l.MaterializeOnce) })
	g.Go(func() error { return l.every(ctx, l.cfg.RetentionInterval, 0.1, l.RetainOnce) })
	g.Go(func() error { return l.every(ctx, l.cfg.GaugeInterval, 0.1, l.GaugesOnce) })
	return g.Wait()
}

// tickHub wakes waiters only on queues that have claimable work. Any error falls back to waking everyone.
func (l *Loops) tickHub(ctx context.Context) {
	qs := l.hub.Queues()
	if len(qs) == 0 {
		return
	}
	ready, err := l.store.ReadyQueues(ctx, qs)
	if err != nil {
		l.hub.NotifyAll()
		return
	}
	for _, q := range ready {
		l.hub.Notify(q)
	}
}

func (l *Loops) every(ctx context.Context, d time.Duration, jitter float64, fn func(context.Context)) error {
	for {
		wait := time.Duration(float64(d) * (1 + jitter*(2*l.rand.Float64()-1)))
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		fn(ctx)
	}
}

func (l *Loops) ReapOnce(ctx context.Context) {
	for ctx.Err() == nil {
		rs, err := l.store.Reap(ctx, l.cfg.ReaperBatch)
		if err != nil {
			l.logErr(ctx, "reaper", err)
			return
		}
		for _, r := range rs {
			l.log.InfoContext(ctx, "lease expired", slog.Int64("job_id", r.ID), slog.String("queue", r.Queue), slog.String("state", r.State))
			if r.State == "ready" {
				l.hub.Notify(r.Queue)
			}
		}
		if len(rs) < l.cfg.ReaperBatch {
			return
		}
	}
}

func (l *Loops) MaterializeOnce(ctx context.Context) {
	fs, err := l.store.Materialize(ctx, l.cfg.MaxCatchUp)
	if err != nil {
		l.logErr(ctx, "materializer", err)
		return
	}
	for _, f := range fs {
		if f.Inserted > 0 {
			l.hub.Notify(f.Queue)
		}
	}
}

func (l *Loops) RetainOnce(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := l.store.DeleteExpired(ctx, l.cfg.RetentionAge, l.cfg.RetentionBatch)
		if err != nil {
			l.logErr(ctx, "retention", err)
			return
		}
		if n < int64(l.cfg.RetentionBatch) {
			return
		}
	}
}

func (l *Loops) GaugesOnce(ctx context.Context) {
	cs, err := l.store.CountJobs(ctx)
	if err != nil {
		l.logErr(ctx, "gauges", err)
		return
	}
	l.m.Jobs.Reset()
	for _, c := range cs {
		l.m.Jobs.WithLabelValues(c.Queue, c.State).Set(float64(c.Count))
		l.m.InitQueue(c.Queue)
	}
}

func (l *Loops) logErr(ctx context.Context, loop string, err error) {
	if ctx.Err() != nil {
		return
	}
	l.log.WarnContext(ctx, "background loop failed", slog.String("loop", loop), slog.String("err", err.Error()))
}
