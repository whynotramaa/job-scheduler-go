//go:build !bench

package worker

import (
	"context"
	"time"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
)

type BenchOptions struct{}

func (w *Worker) heartbeat(ctx context.Context, refs []*jobschedv1.JobRef, timeout time.Duration) ([]*jobschedv1.JobRef, time.Duration, error) {
	return w.heartbeatBatch(ctx, refs, timeout)
}
