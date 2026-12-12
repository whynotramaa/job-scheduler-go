package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/backoff"
	"github.com/whynotramaa/jobsched/internal/metrics"
)

// Job is what a handler receives.
type Job struct {
	ID          int64 // stable across attempts: use as the idempotency key toward external systems
	Fence       int64 // increases on every attempt: pass to resources that can reject stale writers
	Attempt     int32
	MaxAttempts int32
	Queue, Kind string
	Payload     []byte
}

// Handler runs one job. It must return promptly when ctx is cancelled.
type Handler func(ctx context.Context, job Job) (result []byte, err error)

type permanentError struct{ err error }

func (p *permanentError) Error() string { return p.err.Error() }
func (p *permanentError) Unwrap() error { return p.err }

// Permanent wraps err so the job skips retries and goes straight to dead.
func Permanent(err error) error { return &permanentError{err: err} }

type Config struct {
	Conn      grpc.ClientConnInterface
	WorkerID  string
	Queues    []string
	Slots     int
	Handlers  map[string]Handler
	Grace     time.Duration
	PollWait  time.Duration
	Logger    *slog.Logger
	Metrics   *metrics.Worker
	SettleLog io.Writer
	Bench     BenchOptions
}

var (
	errLeaseLost = errors.New("lease lost")
	errShutdown  = errors.New("worker shutting down")
)

type Worker struct {
	cfg    Config
	client jobschedv1.WorkerServiceClient
	log    *slog.Logger
	m      *metrics.Worker
	sem    chan struct{}
	lease  atomic.Int64
	kick   chan struct{}

	mu      sync.Mutex
	running map[int64]*run
	logMu   sync.Mutex
}

type run struct {
	job      Job
	deadline time.Time
	timer    *time.Timer
	cancel   context.CancelCauseFunc
	lost     bool
	settling bool
}

func New(cfg Config) (*Worker, error) {
	if cfg.Conn == nil || cfg.WorkerID == "" || len(cfg.Queues) == 0 || cfg.Slots <= 0 {
		return nil, errors.New("worker: Conn, WorkerID, Queues and Slots are required")
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 20 * time.Second
	}
	if cfg.PollWait <= 0 {
		cfg.PollWait = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Metrics == nil {
		cfg.Metrics = metrics.NewWorker(prometheus.NewRegistry())
	}
	w := &Worker{
		cfg: cfg, client: jobschedv1.NewWorkerServiceClient(cfg.Conn), log: cfg.Logger.With(slog.String("worker_id", cfg.WorkerID)),
		m: cfg.Metrics, sem: make(chan struct{}, cfg.Slots), running: map[int64]*run{}, kick: make(chan struct{}, 1),
	}
	w.lease.Store(int64(30 * time.Second))
	return w, nil
}

// Run claims and executes jobs until ctx is cancelled, then drains as described in the package docs.
func (w *Worker) Run(ctx context.Context) error {
	jobsCtx, cancelJobs := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancelJobs(nil)
	hbCtx, stopHB := context.WithCancel(context.WithoutCancel(ctx))
	hbDone := make(chan struct{})
	go func() { defer close(hbDone); w.heartbeatLoop(hbCtx) }()

	var wg sync.WaitGroup
	w.claimLoop(ctx, jobsCtx, &wg)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	t := time.NewTimer(w.cfg.Grace)
	select {
	case <-done:
		t.Stop()
	case <-t.C:
		w.log.Info("grace period over, releasing running jobs")
		cancelJobs(errShutdown)
		<-done
	}
	stopHB()
	<-hbDone
	return nil
}

func (w *Worker) leaseDur() time.Duration { return time.Duration(w.lease.Load()) }

func (w *Worker) claimLoop(ctx, jobsCtx context.Context, wg *sync.WaitGroup) {
	pol := backoff.Policy{Base: 100 * time.Millisecond, Cap: 5 * time.Second}
	failures := 0
	for ctx.Err() == nil {
		select {
		case w.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		n := 1
	fill:
		for n < w.cfg.Slots {
			select {
			case w.sem <- struct{}{}:
				n++
			default:
				break fill
			}
		}
		t0 := time.Now()
		cctx, cancel := context.WithTimeout(ctx, w.cfg.PollWait+10*time.Second)
		resp, err := w.client.Claim(cctx, &jobschedv1.ClaimRequest{
			WorkerId: w.cfg.WorkerID, Queues: w.cfg.Queues, MaxJobs: int32(n), Wait: durationpb.New(w.cfg.PollWait), // #nosec G115 -- slots is small
		})
		cancel()
		if err != nil {
			w.releaseSlots(n)
			if ctx.Err() != nil {
				return
			}
			w.log.Warn("claim failed", slog.String("err", err.Error()))
			sleep(ctx, pol.Delay(failures, randFloat()))
			failures++
			continue
		}
		failures = 0
		lease := resp.GetLease().AsDuration()
		if lease > 0 && w.lease.Swap(int64(lease)) != int64(lease) {
			select {
			case w.kick <- struct{}{}:
			default:
			}
		}
		for _, cj := range resp.GetJobs() {
			w.start(jobsCtx, wg, Job{
				ID: cj.GetId(), Fence: cj.GetFence(), Attempt: cj.GetAttempt(), MaxAttempts: cj.GetMaxAttempts(),
				Queue: cj.GetQueue(), Kind: cj.GetKind(), Payload: cj.GetPayload(),
			}, t0.Add(lease))
		}
		w.releaseSlots(n - len(resp.GetJobs()))
	}
}

func (w *Worker) releaseSlots(n int) {
	for range n {
		<-w.sem
	}
}

func (w *Worker) start(jobsCtx context.Context, wg *sync.WaitGroup, job Job, deadline time.Time) {
	ctx, cancel := context.WithCancelCause(jobsCtx)
	r := &run{job: job, deadline: deadline, cancel: cancel}
	w.mu.Lock()
	w.running[job.ID] = r
	r.timer = time.AfterFunc(time.Until(deadline), func() { w.loseLease(r, false, "local deadline passed") })
	w.mu.Unlock()
	w.m.SlotsInUse.Inc()
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer w.m.SlotsInUse.Dec()
		defer w.releaseSlots(1)
		defer cancel(nil)
		w.execute(ctx, r)
		w.mu.Lock()
		delete(w.running, job.ID)
		w.mu.Unlock()
	}()
}

func (w *Worker) jobLog(j Job) *slog.Logger {
	return w.log.With(slog.Int64("job_id", j.ID), slog.Int64("fence", j.Fence), slog.Int("attempt", int(j.Attempt)), slog.String("queue", j.Queue))
}

// loseLease cancels a job whose lease is gone. A lost job is never settled.
func (w *Worker) loseLease(r *run, force bool, why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.lost || r.settling || (!force && time.Now().Before(r.deadline)) {
		return
	}
	r.lost = true
	r.timer.Stop()
	r.cancel(errLeaseLost)
	w.m.LeaseLost.Inc()
	w.jobLog(r.job).Warn("lease lost", slog.String("reason", why))
}

func (w *Worker) execute(ctx context.Context, r *run) {
	job := r.job
	start := time.Now()
	var (
		result []byte
		herr   error
	)
	if h, ok := w.cfg.Handlers[job.Kind]; ok {
		result, herr = w.call(ctx, h, job)
	} else {
		herr = Permanent(errors.New("unknown kind"))
	}
	w.m.JobDuration.WithLabelValues(job.Kind).Observe(time.Since(start).Seconds())

	w.mu.Lock()
	if !r.lost && !time.Now().Before(r.deadline) {
		r.lost = true
		r.cancel(errLeaseLost)
		w.m.LeaseLost.Inc()
		w.jobLog(job).Warn("lease lost", slog.String("reason", "local deadline passed"))
	}
	if r.lost {
		w.mu.Unlock()
		return
	}
	r.settling = true
	r.timer.Stop()
	w.mu.Unlock()

	sctx := context.WithoutCancel(ctx)
	ref := &jobschedv1.JobRef{Id: job.ID, Fence: job.Fence}
	var pe *permanentError
	switch {
	case herr == nil:
		w.settle(sctx, job, "succeeded", func(c context.Context) (bool, error) {
			resp, err := w.client.Complete(c, &jobschedv1.CompleteRequest{WorkerId: w.cfg.WorkerID, Job: ref, Result: result})
			return resp.GetReplayed(), err
		})
	case errors.Is(context.Cause(ctx), errShutdown):
		w.settle(sctx, job, "released", func(c context.Context) (bool, error) {
			resp, err := w.client.Release(c, &jobschedv1.ReleaseRequest{WorkerId: w.cfg.WorkerID, Job: ref})
			return resp.GetReplayed(), err
		})
	default:
		permanent := errors.As(herr, &pe)
		w.settle(sctx, job, "failed", func(c context.Context) (bool, error) {
			resp, err := w.client.Fail(c, &jobschedv1.FailRequest{WorkerId: w.cfg.WorkerID, Job: ref, Error: herr.Error(), Permanent: permanent})
			return resp.GetReplayed(), err
		})
	}
}

func (w *Worker) call(ctx context.Context, h Handler, job Job) (result []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			w.jobLog(job).Error("handler panicked", slog.Any("panic", p), slog.String("stack", string(debug.Stack())))
			result, err = nil, fmt.Errorf("handler panic: %v", p)
		}
	}()
	return h(ctx, job)
}

type settleLine struct {
	JobID    int64  `json:"job_id"`
	Fence    int64  `json:"fence"`
	Outcome  string `json:"outcome"`
	Code     string `json:"code"`
	Reason   string `json:"reason,omitempty"`
	Replayed bool   `json:"replayed"`
}

func (w *Worker) settle(ctx context.Context, job Job, outcome string, rpc func(context.Context) (bool, error)) {
	lease := w.leaseDur()
	pol := backoff.Policy{Base: 50 * time.Millisecond, Cap: 2 * time.Second}
	log := w.jobLog(job)
	err := backoff.Retry(ctx, pol, 2*lease, func(ctx context.Context) (bool, error) {
		cctx, cancel := context.WithTimeout(ctx, min(lease, 10*time.Second))
		defer cancel()
		replayed, err := rpc(cctx)
		code, reason := status.Code(err), reasonOf(err)
		w.logSettle(settleLine{JobID: job.ID, Fence: job.Fence, Outcome: outcome, Code: code.String(), Reason: reason, Replayed: replayed})
		switch {
		case err == nil:
			return true, nil
		case reason == "STALE_FENCE":
			log.Warn("settlement rejected: stale fence", slog.String("outcome", outcome))
			return true, nil
		case code == codes.NotFound, code == codes.InvalidArgument:
			log.Warn("settlement refused", slog.String("outcome", outcome), slog.String("err", err.Error()))
			return true, nil
		}
		return false, err
	})
	if err != nil {
		log.Error("settlement gave up", slog.String("outcome", outcome), slog.String("err", err.Error()))
	}
}

func (w *Worker) logSettle(l settleLine) {
	if w.cfg.SettleLog == nil {
		return
	}
	b, _ := json.Marshal(l)
	w.logMu.Lock()
	defer w.logMu.Unlock()
	_, _ = w.cfg.SettleLog.Write(append(b, '\n'))
}

func (w *Worker) heartbeatLoop(ctx context.Context) {
	for {
		interval := w.leaseDur() / 3
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-w.kick:
			t.Stop()
			continue
		case <-t.C:
		}
		w.mu.Lock()
		refs := make([]*jobschedv1.JobRef, 0, len(w.running))
		byID := make(map[int64]*run, len(w.running))
		for id, r := range w.running {
			if !r.lost {
				refs = append(refs, &jobschedv1.JobRef{Id: id, Fence: r.job.Fence})
				byID[id] = r
			}
		}
		w.mu.Unlock()
		if len(refs) == 0 {
			continue
		}
		tSend := time.Now()
		lost, lease, err := w.heartbeat(ctx, refs, interval*4/5)
		if err != nil {
			w.log.Warn("heartbeat failed", slog.String("err", err.Error()))
			continue
		}
		if lease > 0 {
			w.lease.Store(int64(lease))
		} else {
			lease = w.leaseDur()
		}
		lostSet := make(map[int64]bool, len(lost))
		for _, l := range lost {
			if r := byID[l.GetId()]; r != nil && r.job.Fence == l.GetFence() {
				lostSet[l.GetId()] = true
				w.loseLease(r, true, "server reported lease lost")
			}
		}
		w.mu.Lock()
		for id, r := range byID {
			if lostSet[id] || r.lost || r.settling {
				continue
			}
			r.deadline = tSend.Add(lease)
			r.timer.Reset(time.Until(r.deadline))
		}
		w.mu.Unlock()
	}
}

const heartbeatChunk = 1000

func (w *Worker) heartbeatBatch(ctx context.Context, refs []*jobschedv1.JobRef, timeout time.Duration) ([]*jobschedv1.JobRef, time.Duration, error) {
	var (
		lost  []*jobschedv1.JobRef
		lease time.Duration
	)
	for i := 0; i < len(refs); i += heartbeatChunk {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		resp, err := w.client.Heartbeat(cctx, &jobschedv1.HeartbeatRequest{WorkerId: w.cfg.WorkerID, Jobs: refs[i:min(i+heartbeatChunk, len(refs))]})
		cancel()
		if err != nil {
			return nil, 0, err
		}
		lost = append(lost, resp.GetLost()...)
		lease = resp.GetLease().AsDuration()
	}
	return lost, lease, nil
}

func reasonOf(err error) string {
	st, ok := status.FromError(err)
	if !ok || err == nil {
		return ""
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func randFloat() float64 { return rand.Float64() } // #nosec G404 -- jitter only
