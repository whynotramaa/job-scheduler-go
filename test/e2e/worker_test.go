package e2e

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/pkg/worker"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (e *env) runWorker(handlers map[string]worker.Handler, grace time.Duration, log *syncBuf) (stop func()) {
	w, err := worker.New(worker.Config{
		Conn: e.conn, WorkerID: "lib", Queues: []string{"default"}, Slots: 4, Handlers: handlers,
		Grace: grace, PollWait: 200 * time.Millisecond, SettleLog: log,
	})
	must(e.t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = w.Run(ctx) }()
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); <-done }) }
	e.t.Cleanup(stop)
	return stop
}

func (e *env) waitState(id int64, want jobschedv1.JobState) *jobschedv1.GetJobResponse {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got := e.get(id)
		if got.GetJob().GetState() == want {
			return got
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("job %d stuck in %v, want %v", id, got.GetJob().GetState(), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWorker_LeaseLoss_CancelsAndNeverSettles(t *testing.T) {
	e := newEnv(t, options{virtualClock: true, lease: 3 * time.Second})
	started, cancelled := make(chan struct{}), make(chan error, 1)
	log := &syncBuf{}
	e.runWorker(map[string]worker.Handler{"block": func(ctx context.Context, _ worker.Job) ([]byte, error) {
		close(started)
		<-ctx.Done()
		cancelled <- context.Cause(ctx)
		return nil, ctx.Err()
	}}, time.Second, log)
	job := e.submit(&jobschedv1.SubmitJobRequest{Kind: "block", MaxAttempts: 1})
	<-started
	e.advance(time.Minute)

	select {
	case cause := <-cancelled:
		if cause == nil || !strings.Contains(cause.Error(), "lease lost") {
			t.Fatalf("handler cancelled with %v", cause)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("handler was not cancelled after the lease was lost")
	}
	time.Sleep(300 * time.Millisecond)
	if s := log.String(); s != "" {
		t.Fatalf("worker settled a lost job: %s", s)
	}
	if o := outcomes(e.get(job.GetId())); len(o) != 1 || o[0] != oExpired {
		t.Fatalf("outcomes = %v", o)
	}
	e.checkInvariants()
}

func TestWorker_Shutdown_ReleasesRunningJobs(t *testing.T) {
	e := newEnv(t, options{})
	started := make(chan struct{}, 1)
	stop := e.runWorker(map[string]worker.Handler{"block": func(ctx context.Context, _ worker.Job) ([]byte, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}, 200*time.Millisecond, &syncBuf{})
	job := e.submit(&jobschedv1.SubmitJobRequest{Kind: "block"})
	<-started
	stop()
	got := e.get(job.GetId())
	if got.GetJob().GetState() != jobschedv1.JobState_JOB_STATE_READY || got.GetJob().GetAttempt() != 0 {
		t.Fatalf("after shutdown: %v", got.GetJob())
	}
	if o := outcomes(got); len(o) != 1 || o[0] != oReleased {
		t.Fatalf("outcomes = %v", o)
	}
	e.checkInvariants()
}

func TestWorker_HandlerOutcomes(t *testing.T) {
	e := newEnv(t, options{})
	e.runWorker(map[string]worker.Handler{
		"ok":    func(context.Context, worker.Job) ([]byte, error) { return []byte(`{"done":true}`), nil },
		"panic": func(context.Context, worker.Job) ([]byte, error) { panic("kaboom") },
		"perm": func(context.Context, worker.Job) ([]byte, error) {
			return nil, worker.Permanent(errors.New("bad input"))
		},
	}, time.Second, &syncBuf{})

	ok := e.submit(&jobschedv1.SubmitJobRequest{Kind: "ok"})
	pan := e.submit(&jobschedv1.SubmitJobRequest{Kind: "panic", MaxAttempts: 1})
	perm := e.submit(&jobschedv1.SubmitJobRequest{Kind: "perm", MaxAttempts: 5})
	unknown := e.submit(&jobschedv1.SubmitJobRequest{Kind: "mystery", MaxAttempts: 5})

	if r := e.waitState(ok.GetId(), jobschedv1.JobState_JOB_STATE_SUCCEEDED); string(r.GetJob().GetResult()) != `{"done": true}` {
		t.Fatalf("result = %s", r.GetJob().GetResult())
	}
	if r := e.waitState(pan.GetId(), jobschedv1.JobState_JOB_STATE_DEAD); !strings.Contains(r.GetJob().GetLastError(), "panic: kaboom") {
		t.Fatalf("panic last_error = %q", r.GetJob().GetLastError())
	}
	if r := e.waitState(perm.GetId(), jobschedv1.JobState_JOB_STATE_DEAD); r.GetJob().GetAttempt() != 1 {
		t.Fatalf("permanent error retried: attempt %d", r.GetJob().GetAttempt())
	}
	if r := e.waitState(unknown.GetId(), jobschedv1.JobState_JOB_STATE_DEAD); r.GetJob().GetLastError() != "unknown kind" {
		t.Fatalf("unknown kind last_error = %q", r.GetJob().GetLastError())
	}
	e.checkInvariants()
}
