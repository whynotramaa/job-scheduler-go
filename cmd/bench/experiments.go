//go:build bench

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/store"
	"github.com/whynotramaa/jobsched/pkg/worker"
)

type experiment func(ctx context.Context, p *pg, reps int) (string, error)

var experiments = map[string]experiment{
	"E1": e1Throughput, "E2": e2ClaimBatch, "E3": e3Heartbeat, "E4": e4Lease, "E5": e5FanOut,
	"E6": e6Soak,
	"E7": e7Overload,
	"E8": notRun("E8 Optimisation", "Measured with E9; see the E8 section of docs/benchmarks.md."),
	"E9": e9IdleLongPoll, "E10": e10AttemptsCost,
}

func notRun(title, why string) experiment {
	return func(context.Context, *pg, int) (string, error) {
		return fmt.Sprintf("## %s\n\nNot run. %s\n\n", title, why), nil
	}
}

const drainJobs = 10_000

// drain measures noop throughput through pkg/worker, then dispatch delay at half that rate.
func drain(ctx context.Context, p *pg, cc clusterCfg, workers, slots int) (tput, p50, p99, cpu float64, err error) {
	c, err := newCluster(ctx, p, cc)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	defer c.close()
	if err = c.prefill(ctx, drainJobs, "noop"); err != nil {
		return
	}
	cs := p.sampleCPU(ctx)
	start := time.Now()
	ws, err := c.startWorkers(ctx, workers, slots, map[string]worker.Handler{"noop": noop}, 2*time.Second, worker.BenchOptions{})
	if err != nil {
		return
	}
	defer ws.close()
	if err = c.waitCount(ctx, "state = 'succeeded'", drainJobs, 5*time.Minute); err != nil {
		return
	}
	tput = drainJobs / time.Since(start).Seconds()
	cpu = cs.result()

	steadyStart := time.Now()
	if err = c.submitAt(ctx, tput/2, 10*time.Second); err != nil {
		return
	}
	if err = c.waitCount(ctx, "state = 'succeeded'", drainJobs, time.Minute); err != nil {
		return
	}
	time.Sleep(2 * time.Second)
	p50, p99, err = c.delays(ctx, steadyStart)
	return
}

func e1Throughput(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, w := range []int{1, 4, 16, 64} {
		var tp, d50, d99 stat
		for range reps {
			t, a, b, _, err := drain(ctx, p, clusterCfg{}, w, 8)
			if err != nil {
				return "", err
			}
			tp.add(t)
			d50.add(a * 1000)
			d99.add(b * 1000)
		}
		rows = append(rows, []string{fmt.Sprint(w), tp.fmt("", 0), d50.fmt(" ms", 1), d99.fmt(" ms", 1)})
	}
	return table("E1 Throughput scaling",
		fmt.Sprintf("One schedulerd, workers with 8 slots each, noop handler. Throughput is the drain rate of a %d-job backlog. Dispatch delay is measured afterwards under an open-loop submit at half the measured throughput for 10 s. Median (min to max) of %d runs.", drainJobs, reps),
		[]string{"Workers", "Jobs/s", "Dispatch p50", "Dispatch p99"}, rows), nil
}

// rawClaim runs g goroutines that claim with a fixed batch size and complete every job.
func rawClaim(ctx context.Context, c *cluster, g, batch int, total int) (time.Duration, error) {
	client := jobschedv1.NewWorkerServiceClient(c.conn)
	var done atomic.Int64
	var wg sync.WaitGroup
	errc := make(chan error, g)
	start := time.Now()
	for i := range g {
		wg.Go(func() {
			id := fmt.Sprintf("raw-%d", i)
			for done.Load() < int64(total) {
				resp, err := client.Claim(ctx, &jobschedv1.ClaimRequest{WorkerId: id, Queues: []string{"bench"}, MaxJobs: int32(batch)}) // #nosec G115 -- small
				if err != nil {
					errc <- err
					return
				}
				if len(resp.GetJobs()) == 0 {
					time.Sleep(5 * time.Millisecond)
					continue
				}
				for _, j := range resp.GetJobs() {
					if _, err := client.Complete(ctx, &jobschedv1.CompleteRequest{WorkerId: id, Job: &jobschedv1.JobRef{Id: j.GetId(), Fence: j.GetFence()}}); err != nil {
						errc <- err
						return
					}
					done.Add(1)
				}
			}
		})
	}
	wg.Wait()
	close(errc)
	return time.Since(start), <-errc
}

func e2ClaimBatch(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, batch := range []int{1, 10, 50, 200} {
		var tp, cpu, d99 stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{maxBatch: 200})
			if err != nil {
				return "", err
			}
			if err := c.prefill(ctx, drainJobs, "noop"); err != nil {
				c.close()
				return "", err
			}
			cs := p.sampleCPU(ctx)
			el, err := rawClaim(ctx, c, 8, batch, drainJobs)
			if err != nil {
				c.close()
				return "", err
			}
			cpu.add(cs.result())
			tp.add(drainJobs / el.Seconds())
			steady := time.Now()
			client := jobschedv1.NewWorkerServiceClient(c.conn)
			stopRaw := make(chan struct{})
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Go(func() {
					for {
						select {
						case <-stopRaw:
							return
						default:
						}
						resp, err := client.Claim(ctx, &jobschedv1.ClaimRequest{WorkerId: fmt.Sprint("s", i), Queues: []string{"bench"}, MaxJobs: int32(batch)}) // #nosec G115 -- small
						if err != nil || len(resp.GetJobs()) == 0 {
							time.Sleep(5 * time.Millisecond)
							continue
						}
						for _, j := range resp.GetJobs() {
							_, _ = client.Complete(ctx, &jobschedv1.CompleteRequest{WorkerId: "s", Job: &jobschedv1.JobRef{Id: j.GetId(), Fence: j.GetFence()}})
						}
					}
				})
			}
			err = c.submitAt(ctx, 500, 10*time.Second)
			time.Sleep(time.Second)
			close(stopRaw)
			wg.Wait()
			if err != nil {
				c.close()
				return "", err
			}
			_, b, err := c.delays(ctx, steady)
			c.close()
			if err != nil {
				return "", err
			}
			d99.add(b * 1000)
		}
		rows = append(rows, []string{fmt.Sprint(batch), tp.fmt("", 0), cpu.fmt("%", 0), d99.fmt(" ms", 1)})
	}
	return table("E2 Claim batching",
		fmt.Sprintf("8 raw claim loops, each claiming `max_jobs = batch` and completing every job one RPC at a time. Jobs/s is the drain rate of a %d-job backlog. DB CPU is the mean of `docker stats` samples for the PostgreSQL container during the drain (100%% = one core). p99 dispatch delay is under a 500/s open-loop submit with the same loops polling every 5 ms when empty. Median (min to max) of %d runs.", drainJobs, reps),
		[]string{"Batch", "Jobs/s", "DB CPU", "Dispatch p99"}, rows), nil
}

func e3Heartbeat(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, perJob := range []bool{true, false} {
		var wps, hb, cpu stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{lease: 3 * time.Second})
			if err != nil {
				return "", err
			}
			if err := c.prefill(ctx, 400, "sleep"); err != nil {
				c.close()
				return "", err
			}
			ws, err := c.startWorkers(ctx, 4, 100, map[string]worker.Handler{"sleep": sleepFor(time.Minute)}, 2*time.Second, worker.BenchOptions{PerJobHeartbeat: perJob})
			if err != nil {
				c.close()
				return "", err
			}
			if err := c.waitCount(ctx, "state = 'running'", 400, time.Minute); err != nil {
				ws.close()
				c.close()
				return "", err
			}
			time.Sleep(2 * time.Second)
			w0, _ := c.dbStat(ctx)
			h0 := handled(c, "Heartbeat")
			cs := p.sampleCPU(ctx)
			const window = 15 * time.Second
			time.Sleep(window)
			cpu.add(cs.result())
			w1, _ := c.dbStat(ctx)
			wps.add(float64(w1-w0) / window.Seconds())
			hb.add((handled(c, "Heartbeat") - h0) / window.Seconds())
			ws.close()
			c.close()
		}
		mode := "per-worker batch"
		if perJob {
			mode = "per-job"
		}
		rows = append(rows, []string{mode, hb.fmt("", 0), wps.fmt("", 0), cpu.fmt("%", 1)})
	}
	return table("E3 Heartbeat batching",
		fmt.Sprintf("400 running jobs spread over 4 workers, lease 3 s, so one heartbeat round per second. Measured over a 15 s window. DB writes/s is the delta of `tup_inserted + tup_updated + tup_deleted` in `pg_stat_database`. Median (min to max) of %d runs.", reps),
		[]string{"Mode", "Heartbeat RPCs/s", "DB writes/s", "DB CPU"}, rows), nil
}

func handled(c *cluster, method string) float64 {
	var n float64
	for _, m := range c.metrics {
		n += counterValue(m.GRPCHandled.WithLabelValues(method, "OK"))
	}
	return n
}

func counterValue(col prometheus.Collector) float64 {
	ch := make(chan prometheus.Metric, 1)
	col.Collect(ch)
	close(ch)
	var v float64
	for m := range ch {
		var d dtoMetric
		if m.Write(&d.m) == nil && d.m.Counter != nil {
			v += d.m.Counter.GetValue()
		}
	}
	return v
}

func buildWorker(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "jobsched-bench")
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, "go", "build", "-o", dir+"/", "./cmd/worker").CombinedOutput() // #nosec G204 -- fixed build
	if err != nil {
		return "", fmt.Errorf("build worker: %w: %s", err, out)
	}
	return filepath.Join(dir, "worker"), nil
}

func e4Lease(ctx context.Context, p *pg, reps int) (string, error) {
	bin, err := buildWorker(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(bin)) }()
	var rows [][]string
	for _, lease := range []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second} {
		var rec, falseExp stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{lease: lease})
			if err != nil {
				return "", err
			}
			r, f, err := leaseRun(ctx, c, bin)
			c.close()
			if err != nil {
				return "", err
			}
			rec.add(r.Seconds())
			falseExp.add(f)
		}
		rows = append(rows, []string{lease.String(), rec.fmt(" s", 1), falseExp.fmt("", 0)})
	}
	return table("E4 Lease length",
		fmt.Sprintf("Recovery: 20 long jobs run on a worker subprocess that gets `kill -9`; recovery is the time from the kill until the last of them is claimed again by a surviving worker (reaper interval 1 s). False expiries: lease expiries during a 20 s run of 2,000 jobs of 200 ms on 16 workers with 8 slots, with no faults injected. Median (min to max) of %d runs.", reps),
		[]string{"Lease", "Recovery after kill -9", "False expiries under load"}, rows), nil
}

func leaseRun(ctx context.Context, c *cluster, bin string) (time.Duration, float64, error) {
	if _, err := c.admin.Exec(ctx, `INSERT INTO jobs (queue, kind, payload) SELECT 'bench', 'sleep', '{"ms": 600000}' FROM generate_series(1, 20)`); err != nil {
		return 0, 0, err
	}
	cmd := exec.CommandContext(ctx, bin, "--addr", c.addrs[0], "--queues", "bench", "--slots", "20", "--worker-id", "victim", "--metrics-listen", "127.0.0.1:0") // #nosec G204 -- built above
	if err := cmd.Start(); err != nil {
		return 0, 0, err
	}
	if err := c.waitCount(ctx, "state = 'running'", 20, time.Minute); err != nil {
		_ = cmd.Process.Kill()
		return 0, 0, err
	}
	time.Sleep(time.Second)
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_ = cmd.Wait()
	killed := time.Now()
	ws, err := c.startWorkers(ctx, 1, 20, map[string]worker.Handler{"sleep": sleepFor(time.Hour)}, time.Second, worker.BenchOptions{})
	if err != nil {
		return 0, 0, err
	}
	err = c.waitCount(ctx, "fence = 2 AND state = 'running'", 20, 3*time.Minute)
	recovered := time.Since(killed)
	ws.close()
	if err != nil {
		return 0, 0, err
	}
	if _, err := c.admin.Exec(ctx, `DELETE FROM jobs`); err != nil {
		return 0, 0, err
	}
	before := counterSum(c, func(m *metrics.Scheduler) prometheus.Collector { return m.LeaseExpired })
	if _, err := c.admin.Exec(ctx, `INSERT INTO jobs (queue, kind, payload) SELECT 'bench', 'sleep', '{"ms": 200}' FROM generate_series(1, 2000)`); err != nil {
		return 0, 0, err
	}
	ws, err = c.startWorkers(ctx, 16, 8, map[string]worker.Handler{"sleep": sleepFor(200 * time.Millisecond)}, time.Second, worker.BenchOptions{})
	if err != nil {
		return 0, 0, err
	}
	time.Sleep(20 * time.Second)
	ws.close()
	return recovered, counterSum(c, func(m *metrics.Scheduler) prometheus.Collector { return m.LeaseExpired }) - before, nil
}

func counterSum(c *cluster, pick func(*metrics.Scheduler) prometheus.Collector) float64 {
	var v float64
	for _, m := range c.metrics {
		v += counterValue(pick(m))
	}
	return v
}

func e5FanOut(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, n := range []int{1, 2, 4} {
		var tp, claim stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{instances: n})
			if err != nil {
				return "", err
			}
			if err := c.prefill(ctx, drainJobs, "noop"); err != nil {
				c.close()
				return "", err
			}
			start := time.Now()
			ws, err := c.startWorkers(ctx, 16, 8, map[string]worker.Handler{"noop": noop}, 2*time.Second, worker.BenchOptions{})
			if err != nil {
				c.close()
				return "", err
			}
			err = c.waitCount(ctx, "state = 'succeeded'", drainJobs, 5*time.Minute)
			el := time.Since(start)
			ws.close()
			claim.add(histMean(c, func(m *metrics.Scheduler) prometheus.Collector { return m.ClaimDuration }) * 1000)
			c.close()
			if err != nil {
				return "", err
			}
			tp.add(drainJobs / el.Seconds())
		}
		rows = append(rows, []string{fmt.Sprint(n), tp.fmt("", 0), claim.fmt(" ms", 2)})
	}
	return table("E5 Scheduler fan-out",
		fmt.Sprintf("16 workers with 8 slots each, round-robin across the schedulerd instances, each instance with its own 20-connection pool. Drain of a %d-job noop backlog. Claim latency is the mean of `sched_claim_duration_seconds` across instances, as a proxy for row-lock contention. Median (min to max) of %d runs.", drainJobs, reps),
		[]string{"schedulerd instances", "Jobs/s", "Mean claim statement"}, rows), nil
}

func e7Overload(ctx context.Context, p *pg, reps int) (string, error) {
	var capS, growth, thru, d99 stat
	for range reps {
		c, err := newCluster(ctx, p, clusterCfg{})
		if err != nil {
			return "", err
		}
		ws, err := c.startWorkers(ctx, 4, 8, map[string]worker.Handler{"sleep": sleepFor(20 * time.Millisecond)}, 2*time.Second, worker.BenchOptions{})
		if err != nil {
			c.close()
			return "", err
		}
		capacity := 4 * 8 / 0.020
		capS.add(capacity)
		start := time.Now()
		const window = 20 * time.Second
		var submitErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, submitErr = c.submitAtKind(ctx, 2*capacity, window, "sleep") })
		time.Sleep(2 * time.Second)
		r0, _ := c.count(ctx, "state = 'ready'")
		s0, _ := c.count(ctx, "state = 'succeeded'")
		time.Sleep(15 * time.Second)
		r1, _ := c.count(ctx, "state = 'ready'")
		s1, _ := c.count(ctx, "state = 'succeeded'")
		wg.Wait()
		ws.close()
		_, b, err := c.delays(ctx, start)
		c.close()
		if err != nil || submitErr != nil {
			return "", fmt.Errorf("%w %w", err, submitErr)
		}
		growth.add(float64(r1-r0) / 15)
		thru.add(float64(s1-s0) / 15)
		d99.add(b)
	}
	return table("E7 Overload",
		fmt.Sprintf("4 workers with 8 slots and a 20 ms sleep handler, so a nominal capacity of 1,600 jobs/s. Submits arrive open-loop at twice that for 20 s. Growth and completions are measured between t=2 s and t=17 s. Median (min to max) of %d runs.", reps),
		[]string{"Nominal capacity", "Submit rate", "Completions/s during overload", "Ready-queue growth/s", "Dispatch p99 of claimed jobs"},
		[][]string{{capS.fmt("/s", 0), fmt.Sprintf("%.0f/s", 2*capS.median()), thru.fmt("", 0), growth.fmt("", 0), d99.fmt(" s", 2)}}), nil
}

func (c *cluster) submitAtKind(ctx context.Context, rate float64, d time.Duration, kind string) (int, error) {
	client := jobschedv1.NewSchedulerServiceClient(c.conn)
	interval := time.Duration(float64(time.Second) / rate)
	end := time.Now().Add(d)
	sem := make(chan struct{}, 512)
	var wg sync.WaitGroup
	var n atomic.Int64
	var ferr atomic.Value
	payload := []byte(`{}`)
	next := time.Now()
	for time.Now().Before(end) && ctx.Err() == nil {
		next = next.Add(interval)
		if w := time.Until(next); w > 0 {
			time.Sleep(w)
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if _, err := client.SubmitJob(ctx, &jobschedv1.SubmitJobRequest{Queue: "bench", Kind: kind, Payload: payload}); err != nil {
				ferr.CompareAndSwap(nil, err)
			}
			n.Add(1)
		})
	}
	wg.Wait()
	if e, ok := ferr.Load().(error); ok {
		return int(n.Load()), e
	}
	return int(n.Load()), nil
}

func e9IdleLongPoll(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, idle := range []int{0, 16, 64, 256} {
		var qps, acq, wake stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{})
			if err != nil {
				return "", err
			}
			var ws *workerSet
			if idle > 0 {
				ws, err = c.startWorkers(ctx, idle, 1, map[string]worker.Handler{"noop": noop}, 30*time.Second, worker.BenchOptions{})
				if err != nil {
					c.close()
					return "", err
				}
			}
			time.Sleep(2 * time.Second)
			pick := func(m *metrics.Scheduler) prometheus.Collector { return m.PoolAcquire }
			q0, _ := c.statementCalls(ctx)
			s0, n0 := histTotals(c, pick)
			const window = 10 * time.Second
			time.Sleep(window)
			q1, _ := c.statementCalls(ctx)
			s1, n1 := histTotals(c, pick)
			qps.add(float64(q1-q0) / window.Seconds())
			if n1 > n0 {
				acq.add((s1 - s0) / (n1 - n0) * 1e6)
			}
			if idle > 0 {
				start := time.Now()
				for range 20 {
					if err := c.submitAt(ctx, 1000, time.Millisecond); err != nil {
						return "", err
					}
					time.Sleep(200 * time.Millisecond)
				}
				if err := c.waitCount(ctx, "state = 'succeeded'", 20, 30*time.Second); err != nil {
					return "", err
				}
				w50, _, err := c.delays(ctx, start)
				if err != nil {
					return "", err
				}
				wake.add(w50 * 1000)
				ws.close()
			}
			c.close()
		}
		rows = append(rows, []string{fmt.Sprint(idle), qps.fmt("", 1), acq.fmt(" µs", 0), wake.fmt(" ms", 1)})
	}
	return table("E9 Idle long-poll",
		fmt.Sprintf("One schedulerd, hub tick 250 ms, idle workers with 1 slot each long-polling with `wait = 30s`. DB statements/s is the delta of `pg_stat_statements.calls` over 10 s with an empty queue (it includes the background loops). Pool acquire is the mean of `db_pool_acquire_seconds` over the same 10 s window. Wake-up latency is the median dispatch delay of 20 jobs submitted 200 ms apart. Median (min to max) of %d runs.", reps),
		[]string{"Idle workers", "DB statements/s", "Pool acquire (mean)", "Wake-up latency p50"}, rows), nil
}

func e10AttemptsCost(ctx context.Context, p *pg, reps int) (string, error) {
	var rows [][]string
	for _, disabled := range []bool{false, true} {
		var cps, wal stat
		for range reps {
			c, err := newCluster(ctx, p, clusterCfg{bench: store.BenchOptions{DisableAttemptInsert: disabled}})
			if err != nil {
				return "", err
			}
			if err := c.prefill(ctx, 20_000, "noop"); err != nil {
				c.close()
				return "", err
			}
			if _, err := c.admin.Exec(ctx, "CHECKPOINT"); err != nil {
				c.close()
				return "", err
			}
			l0, _ := c.walLSN(ctx)
			var claimed atomic.Int64
			var wg sync.WaitGroup
			start := time.Now()
			for i := range 8 {
				wg.Go(func() {
					for {
						got, err := c.stores[0].Claim(ctx, fmt.Sprint("e10-", i), []string{"bench"}, 50, 30*time.Second)
						if err != nil || len(got) == 0 {
							return
						}
						claimed.Add(int64(len(got)))
					}
				})
			}
			wg.Wait()
			el := time.Since(start)
			l1, _ := c.walLSN(ctx)
			c.close()
			cps.add(float64(claimed.Load()) / el.Seconds())
			wal.add(float64(l1-l0) / float64(claimed.Load()))
		}
		mode := "attempts row per claim (normal build)"
		if disabled {
			mode = "claim-time insert disabled (bench-only, breaks invariants)"
		}
		rows = append(rows, []string{mode, cps.fmt("", 0), wal.fmt(" B", 0)})
	}
	return table("E10 Attempts table cost",
		fmt.Sprintf("8 goroutines call the store's claim directly (batch 50) until a 20,000-job backlog is empty. No settlement, because the disabled build cannot settle. WAL bytes per job is the `pg_current_wal_lsn` delta divided by jobs claimed, after a CHECKPOINT. Median (min to max) of %d runs.", reps),
		[]string{"Build", "Claims/s", "WAL bytes per claim"}, rows), nil
}
