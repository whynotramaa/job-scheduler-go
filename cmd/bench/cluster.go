//go:build bench

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/scheduler"
	"github.com/whynotramaa/jobsched/internal/server"
	"github.com/whynotramaa/jobsched/internal/store"
	"github.com/whynotramaa/jobsched/pkg/worker"
)

type clusterCfg struct {
	instances int
	lease     time.Duration
	maxBatch  int
	hubTick   time.Duration
	poolSize  int32
	bench     store.BenchOptions
	retention time.Duration
	retEvery  time.Duration
}

type cluster struct {
	pg      *pg
	db      string
	admin   *pgxpool.Pool
	pools   []*pgxpool.Pool
	stores  []*store.Store
	metrics []*metrics.Scheduler
	addrs   []string
	stop    []func()
	conn    *grpc.ClientConn
}

func newCluster(ctx context.Context, p *pg, cc clusterCfg) (*cluster, error) {
	if cc.instances == 0 {
		cc.instances = 1
	}
	if cc.lease == 0 {
		cc.lease = 30 * time.Second
	}
	if cc.maxBatch == 0 {
		cc.maxBatch = 100
	}
	if cc.hubTick == 0 {
		cc.hubTick = 250 * time.Millisecond
	}
	if cc.poolSize == 0 {
		cc.poolSize = 20
	}
	if cc.retention == 0 {
		cc.retention, cc.retEvery = 7*24*time.Hour, time.Hour
	}
	admin, db, err := p.freshDB(ctx, 4)
	if err != nil {
		return nil, err
	}
	c := &cluster{pg: p, db: db, admin: admin}
	log := slog.New(slog.DiscardHandler)
	for i := range cc.instances {
		pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: p.dsn(db), MaxConns: cc.poolSize, StatementTimeout: 30 * time.Second, IdleInTxTimeout: 30 * time.Second})
		if err != nil {
			c.close()
			return nil, err
		}
		m := metrics.NewScheduler(prometheus.NewRegistry())
		rnd := clock.NewRand(uint64(i) + 1)
		st := store.New(pool, store.Options{Metrics: m, Logger: log, Rand: rnd, Bench: cc.bench})
		hub := scheduler.NewHub()
		loops := scheduler.NewLoops(st, hub, scheduler.Config{
			HubTick: cc.hubTick, ReaperInterval: time.Second, ReaperBatch: 200, MaterializerInterval: time.Second, MaxCatchUp: 100,
			RetentionInterval: cc.retEvery, RetentionAge: cc.retention, RetentionBatch: 1000,
		}, m, log, rnd)
		sa, wa := server.New(st, hub, server.Config{
			Lease: cc.lease, MaxClaimBatch: cc.maxBatch, MaxHeartbeatBatch: 1000, MaxWait: 30 * time.Second,
			BackoffBase: time.Second, BackoffCap: time.Hour, ReleaseCap: 10, DefaultMaxAttempts: 5,
			PayloadMaxBytes: 256 << 10, ResultMaxBytes: 1 << 20, ErrorMaxBytes: 8 << 10,
		}, rnd, log)
		gs := grpc.NewServer(grpc.ChainUnaryInterceptor(server.Observe(m, 10*time.Second, 30*time.Second)))
		jobschedv1.RegisterSchedulerServiceServer(gs, sa)
		jobschedv1.RegisterWorkerServiceServer(gs, wa)
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			c.close()
			return nil, err
		}
		lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		var wg sync.WaitGroup
		wg.Go(func() { _ = gs.Serve(ln) })
		wg.Go(func() { _ = loops.Run(lctx) })
		c.stop = append(c.stop, func() { hub.Close(); gs.Stop(); cancel(); wg.Wait(); pool.Close() })
		c.pools, c.stores, c.metrics = append(c.pools, pool), append(c.stores, st), append(c.metrics, m)
		c.addrs = append(c.addrs, ln.Addr().String())
	}
	c.conn, err = c.dial()
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *cluster) dial() (*grpc.ClientConn, error) {
	rb := manual.NewBuilderWithScheme("bench")
	var st resolver.State
	for _, a := range c.addrs {
		st.Addresses = append(st.Addresses, resolver.Address{Addr: a})
	}
	rb.InitialState(st)
	return grpc.NewClient("bench:///s", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithResolvers(rb),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`))
}

func (c *cluster) close() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
	for _, s := range c.stop {
		s()
	}
	c.admin.Close()
}

func noop(context.Context, worker.Job) ([]byte, error) { return nil, nil }

func sleepFor(d time.Duration) worker.Handler {
	return func(ctx context.Context, _ worker.Job) ([]byte, error) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
			return nil, nil
		}
	}
}

type workerSet struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (c *cluster) startWorkers(ctx context.Context, n, slots int, handlers map[string]worker.Handler, pollWait time.Duration, bo worker.BenchOptions) (*workerSet, error) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ws := &workerSet{cancel: cancel}
	for i := range n {
		conn, err := c.dial()
		if err != nil {
			cancel()
			return nil, err
		}
		w, err := worker.New(worker.Config{
			Conn: conn, WorkerID: fmt.Sprintf("bench-%d", i), Queues: []string{"bench"}, Slots: slots,
			Handlers: handlers, Grace: time.Second, PollWait: pollWait, Bench: bo,
		})
		if err != nil {
			cancel()
			return nil, err
		}
		ws.wg.Go(func() { _ = w.Run(ctx); _ = conn.Close() })
	}
	return ws, nil
}

func (ws *workerSet) close() { ws.cancel(); ws.wg.Wait() }

func (c *cluster) prefill(ctx context.Context, n int, kind string) error {
	_, err := c.admin.Exec(ctx, `INSERT INTO jobs (queue, kind) SELECT 'bench', $2 FROM generate_series(1, $1)`, n, kind)
	return err
}

func (c *cluster) count(ctx context.Context, where string) (int, error) {
	var n int
	err := c.admin.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE `+where).Scan(&n) // #nosec G202 -- constant predicates
	return n, err
}

func (c *cluster) waitCount(ctx context.Context, where string, want int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		n, err := c.count(ctx, where)
		if err != nil {
			return err
		}
		if n >= want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout: %d/%d rows match %q", n, want, where)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// delays returns p50 and p99 of claimed_at - run_at for first attempts claimed after since.
func (c *cluster) delays(ctx context.Context, since time.Time) (float64, float64, error) {
	var p50, p99 *float64
	err := c.admin.QueryRow(ctx, `
SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM a.claimed_at - j.run_at)),
       percentile_cont(0.99) WITHIN GROUP (ORDER BY extract(epoch FROM a.claimed_at - j.run_at))
FROM attempts a JOIN jobs j ON j.id = a.job_id
WHERE a.fence = 1 AND j.created_at >= $1`, since).Scan(&p50, &p99)
	if err != nil || p50 == nil {
		return 0, 0, err
	}
	return *p50, *p99, nil
}

// submitAt submits noop jobs at rate per second for d, open loop.
func (c *cluster) submitAt(ctx context.Context, rate float64, d time.Duration) error {
	client := jobschedv1.NewSchedulerServiceClient(c.conn)
	interval := time.Duration(float64(time.Second) / rate)
	end := time.Now().Add(d)
	sem := make(chan struct{}, 256)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		ferr error
	)
	next := time.Now()
	for time.Now().Before(end) && ctx.Err() == nil {
		next = next.Add(interval)
		if w := time.Until(next); w > 0 {
			time.Sleep(w)
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			_, err := client.SubmitJob(ctx, &jobschedv1.SubmitJobRequest{Queue: "bench", Kind: "noop"})
			mu.Lock()
			defer mu.Unlock()
			if err != nil && ferr == nil {
				ferr = err
			}
		})
	}
	wg.Wait()
	return ferr
}

func (c *cluster) dbStat(ctx context.Context) (int64, error) {
	var writes int64
	err := c.admin.QueryRow(ctx, `SELECT tup_inserted + tup_updated + tup_deleted FROM pg_stat_database WHERE datname = current_database()`).Scan(&writes)
	return writes, err
}

func (c *cluster) statementCalls(ctx context.Context) (int64, error) {
	var n *int64
	err := c.admin.QueryRow(ctx, `SELECT sum(calls)::bigint FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid WHERE d.datname = current_database()`).Scan(&n)
	if n == nil {
		return 0, err
	}
	return *n, err
}

func (c *cluster) walLSN(ctx context.Context) (int64, error) {
	var b int64
	err := c.admin.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint`).Scan(&b)
	return b, err
}

func histMean(c *cluster, pick func(*metrics.Scheduler) prometheus.Collector) float64 {
	sum, count := histTotals(c, pick)
	if count == 0 {
		return 0
	}
	return sum / count
}

func histTotals(c *cluster, pick func(*metrics.Scheduler) prometheus.Collector) (sum, count float64) {
	for _, m := range c.metrics {
		ch := make(chan prometheus.Metric, 64)
		go func() { pick(m).Collect(ch); close(ch) }()
		for met := range ch {
			var pb dtoMetric
			if err := met.Write(&pb.m); err == nil && pb.m.Histogram != nil {
				sum += pb.m.Histogram.GetSampleSum()
				count += float64(pb.m.Histogram.GetSampleCount())
			}
		}
	}
	return sum, count
}

type stat struct{ vals []float64 }

func (s *stat) add(v float64) { s.vals = append(s.vals, v) }

func (s stat) median() float64 {
	if len(s.vals) == 0 {
		return 0
	}
	v := append([]float64(nil), s.vals...)
	sort.Float64s(v)
	return v[len(v)/2]
}

func (s stat) fmt(unit string, prec int) string {
	if len(s.vals) == 0 {
		return "n/a"
	}
	v := append([]float64(nil), s.vals...)
	sort.Float64s(v)
	f := "%." + fmt.Sprint(prec) + "f"
	return fmt.Sprintf(f+"%s ("+f+" to "+f+")", s.median(), unit, v[0], v[len(v)-1])
}

func table(title, note string, header []string, rows [][]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n", title)
	if note != "" {
		b.WriteString(note + "\n\n")
	}
	b.WriteString("| " + strings.Join(header, " | ") + " |\n|")
	for range header {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	for _, r := range rows {
		b.WriteString("| " + strings.Join(r, " | ") + " |\n")
	}
	b.WriteString("\n")
	return b.String()
}
