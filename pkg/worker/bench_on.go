//go:build bench

package worker

import (
	"context"
	"time"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
)

// BenchOptions exists only in bench builds. PerJobHeartbeat sends one RPC per job (E3).
type BenchOptions struct {
	PerJobHeartbeat bool
}

func (w *Worker) heartbeat(ctx context.Context, refs []*jobschedv1.JobRef, timeout time.Duration) ([]*jobschedv1.JobRef, time.Duration, error) {
	if !w.cfg.Bench.PerJobHeartbeat {
		return w.heartbeatBatch(ctx, refs, timeout)
	}
	var (
		lost  []*jobschedv1.JobRef
		lease time.Duration
	)
	for _, r := range refs {
		l, ls, err := w.heartbeatBatch(ctx, []*jobschedv1.JobRef{r}, timeout)
		if err != nil {
			return nil, 0, err
		}
		lost, lease = append(lost, l...), ls
	}
	return lost, lease, nil
}
