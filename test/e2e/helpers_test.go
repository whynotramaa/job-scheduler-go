package e2e

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/server"
)

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (e *env) submit(req *jobschedv1.SubmitJobRequest) *jobschedv1.Job {
	e.t.Helper()
	if req.Queue == "" {
		req.Queue = "default"
	}
	if req.Kind == "" {
		req.Kind = "noop"
	}
	resp, err := e.sched.SubmitJob(ctxT(e.t), req)
	must(e.t, err)
	return resp.GetJob()
}

func (e *env) claim(worker string, n int32) []*jobschedv1.ClaimedJob {
	e.t.Helper()
	resp, err := e.worker.Claim(ctxT(e.t), &jobschedv1.ClaimRequest{WorkerId: worker, Queues: []string{"default"}, MaxJobs: n, Wait: durationpb.New(0)})
	must(e.t, err)
	return resp.GetJobs()
}

func ref(id, fence int64) *jobschedv1.JobRef { return &jobschedv1.JobRef{Id: id, Fence: fence} }

func (e *env) complete(worker string, r *jobschedv1.JobRef) (bool, error) {
	resp, err := e.worker.Complete(ctxT(e.t), &jobschedv1.CompleteRequest{WorkerId: worker, Job: r, Result: []byte(`{"ok":1}`)})
	return resp.GetReplayed(), err
}

func (e *env) fail(worker string, r *jobschedv1.JobRef, permanent bool) (bool, error) {
	resp, err := e.worker.Fail(ctxT(e.t), &jobschedv1.FailRequest{WorkerId: worker, Job: r, Error: "boom", Permanent: permanent})
	return resp.GetReplayed(), err
}

func (e *env) release(worker string, r *jobschedv1.JobRef) (bool, error) {
	resp, err := e.worker.Release(ctxT(e.t), &jobschedv1.ReleaseRequest{WorkerId: worker, Job: r})
	return resp.GetReplayed(), err
}

func (e *env) get(id int64) *jobschedv1.GetJobResponse {
	e.t.Helper()
	resp, err := e.sched.GetJob(ctxT(e.t), &jobschedv1.GetJobRequest{Id: id})
	must(e.t, err)
	return resp
}

// advance moves the virtual database clock, then runs one reaper and one materializer pass.
func (e *env) advance(d time.Duration) {
	e.clock.Advance(d)
	e.loops.ReapOnce(ctxT(e.t))
	e.loops.MaterializeOnce(ctxT(e.t))
}

func (e *env) checkInvariants() {
	e.t.Helper()
	vs, err := e.store.CheckInvariants(ctxT(e.t))
	must(e.t, err)
	for _, v := range vs {
		e.t.Errorf("invariant %s violated on job %d: %s", v.Invariant, v.JobID, v.Detail)
	}
}

func wantReason(t *testing.T, err error, code codes.Code, reason string) {
	t.Helper()
	if status.Code(err) != code || server.Reason(err) != reason {
		t.Fatalf("want %s/%s, got %v (reason %q)", code, reason, err, server.Reason(err))
	}
}

func wantOK(t *testing.T, replayed bool, err error, wantReplayed bool) {
	t.Helper()
	if err != nil {
		t.Fatalf("want OK, got %v", err)
	}
	if replayed != wantReplayed {
		t.Fatalf("replayed = %v, want %v", replayed, wantReplayed)
	}
}

func outcomes(r *jobschedv1.GetJobResponse) []jobschedv1.AttemptOutcome {
	out := make([]jobschedv1.AttemptOutcome, len(r.GetAttempts()))
	for i, a := range r.GetAttempts() {
		out[i] = a.GetOutcome()
	}
	return out
}
