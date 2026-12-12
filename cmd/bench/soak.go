//go:build bench

package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/whynotramaa/jobsched/pkg/worker"
)

var soakDuration = time.Hour

const (
	soakRate      = 300.0
	soakRetention = 5 * time.Minute
)

type soakSample struct {
	at                          time.Duration
	ready, live, dead, autoVac  int64
	jobsMB, jobsIdxMB, attemptM float64
	inserts                     int64
	p50, p99                    float64
}

// e6Soak runs steady load for soakDuration with short retention so deletes and autovacuum reach steady state.
func e6Soak(ctx context.Context, p *pg, _ int) (string, error) {
	c, err := newCluster(ctx, p, clusterCfg{retention: soakRetention, retEvery: 30 * time.Second})
	if err != nil {
		return "", err
	}
	defer c.close()
	ws, err := c.startWorkers(ctx, 4, 8, map[string]worker.Handler{"noop": noop}, 2*time.Second, worker.BenchOptions{})
	if err != nil {
		return "", err
	}
	defer ws.close()

	var subErr error
	var wg sync.WaitGroup
	wg.Go(func() { subErr = c.submitAt(ctx, soakRate, soakDuration) })

	every := soakDuration / 12
	start := time.Now()
	prevAt := start
	var out []soakSample
	for i := 1; i <= 12; i++ {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Until(start.Add(time.Duration(i) * every))):
		}
		var s soakSample
		s.at = time.Since(start)
		var jobsB, idxB, attB int64
		err := c.admin.QueryRow(ctx, `
SELECT (SELECT count(*) FROM jobs WHERE state = 'ready'),
       t.n_live_tup, t.n_dead_tup, t.autovacuum_count, t.n_tup_ins,
       pg_table_size('jobs'), pg_indexes_size('jobs'), pg_total_relation_size('attempts')
FROM pg_stat_user_tables t WHERE t.relname = 'jobs'`).Scan(&s.ready, &s.live, &s.dead, &s.autoVac, &s.inserts, &jobsB, &idxB, &attB)
		if err != nil {
			return "", err
		}
		s.jobsMB, s.jobsIdxMB, s.attemptM = float64(jobsB)/1e6, float64(idxB)/1e6, float64(attB)/1e6
		var p50, p99 *float64
		err = c.admin.QueryRow(ctx, `
SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM a.claimed_at - j.run_at)),
       percentile_cont(0.99) WITHIN GROUP (ORDER BY extract(epoch FROM a.claimed_at - j.run_at))
FROM attempts a JOIN jobs j ON j.id = a.job_id
WHERE a.fence = 1 AND a.claimed_at >= $1`, prevAt).Scan(&p50, &p99)
		if err != nil {
			return "", err
		}
		if p50 != nil {
			s.p50, s.p99 = *p50*1000, *p99*1000
		}
		prevAt = time.Now()
		out = append(out, s)
		fmt.Printf("soak %s ready=%d live=%d dead=%d autovac=%d jobs=%.1fMB idx=%.1fMB p99=%.0fms\n", s.at.Round(time.Second), s.ready, s.live, s.dead, s.autoVac, s.jobsMB, s.jobsIdxMB, s.p99)
	}
	wg.Wait()
	if subErr != nil {
		return "", subErr
	}
	var rows [][]string
	for _, s := range out {
		rows = append(rows, []string{
			s.at.Round(time.Second).String(), fmt.Sprint(s.ready), fmt.Sprint(s.live), fmt.Sprint(s.dead), fmt.Sprint(s.autoVac),
			fmt.Sprintf("%.1f", s.jobsMB), fmt.Sprintf("%.1f", s.jobsIdxMB), fmt.Sprintf("%.1f", s.attemptM),
			fmt.Sprintf("%.1f", s.p50), fmt.Sprintf("%.1f", s.p99),
		})
	}
	return table("E6 Soak",
		fmt.Sprintf("One schedulerd, 4 workers with 8 slots and a noop handler. Open-loop submits at %.0f/s for %s. Retention age %s, retention loop every 30 s, so the table reaches a steady size. One run, sampled %d times; dispatch columns cover jobs first claimed since the previous sample.", soakRate, soakDuration, soakRetention, len(out)),
		[]string{"Elapsed", "Ready", "Live tuples", "Dead tuples", "Autovacuum runs", "jobs table MB", "jobs indexes MB", "attempts MB", "Dispatch p50 ms", "Dispatch p99 ms"}, rows), nil
}
