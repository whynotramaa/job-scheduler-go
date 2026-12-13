package e2e

import (
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
)

const (
	oSucceeded = jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_SUCCEEDED
	oFailed    = jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_FAILED
	oReleased  = jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_RELEASED
	oExpired   = jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_EXPIRED
)

func TestComplete_StaleFenceAfterReap_Rejected(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	job := e.submit(&jobschedv1.SubmitJobRequest{})
	a := e.claim("A", 1)[0]
	e.advance(31 * time.Second)
	b := e.claim("B", 1)[0]
	if b.GetFence() != a.GetFence()+1 {
		t.Fatalf("replacement fence = %d, want %d", b.GetFence(), a.GetFence()+1)
	}
	replayed, err := e.complete("B", ref(b.GetId(), b.GetFence()))
	wantOK(t, replayed, err, false)

	_, err = e.complete("A", ref(a.GetId(), a.GetFence()))
	wantReason(t, err, codes.FailedPrecondition, "STALE_FENCE")

	got := e.get(job.GetId())
	if got.GetJob().GetState() != jobschedv1.JobState_JOB_STATE_SUCCEEDED || got.GetJob().GetFence() != 2 {
		t.Fatalf("job = %v", got.GetJob())
	}
	if o := outcomes(got); !slices.Equal(o, []jobschedv1.AttemptOutcome{oExpired, oSucceeded}) {
		t.Fatalf("outcomes = %v", o)
	}
	e.checkInvariants()
}

// The stale worker settles while the replacement still holds the job, so only the fence can reject it.
func TestSettle_StaleFenceWhileReplacementRunning_Rejected(t *testing.T) {
	cases := []struct {
		name   string
		settle func(e *env, r *jobschedv1.JobRef) (bool, error)
	}{
		{"Complete", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.complete("A", r) }},
		{"Fail", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.fail("A", r, false) }},
		{"Release", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.release("A", r) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, options{virtualClock: true})
			job := e.submit(&jobschedv1.SubmitJobRequest{})
			a := e.claim("A", 1)[0]
			e.advance(31 * time.Second)
			b := e.claim("B", 1)[0]

			_, err := c.settle(e, ref(a.GetId(), a.GetFence()))
			wantReason(t, err, codes.FailedPrecondition, "STALE_FENCE")

			got := e.get(job.GetId())
			if got.GetJob().GetState() != jobschedv1.JobState_JOB_STATE_RUNNING || got.GetJob().GetFence() != b.GetFence() {
				t.Fatalf("job after stale settle = %v", got.GetJob())
			}
			replayed, err := e.complete("B", ref(b.GetId(), b.GetFence()))
			wantOK(t, replayed, err, false)
			if o := outcomes(e.get(job.GetId())); !slices.Equal(o, []jobschedv1.AttemptOutcome{oExpired, oSucceeded}) {
				t.Fatalf("outcomes = %v", o)
			}
			e.checkInvariants()
		})
	}
}

func TestSettle_RetryAfterLostResponse_IsReplay(t *testing.T) {
	cases := []struct {
		name    string
		settle  func(e *env, r *jobschedv1.JobRef) (bool, error)
		outcome jobschedv1.AttemptOutcome
	}{
		{"Complete", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.complete("w", r) }, oSucceeded},
		{"Fail", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.fail("w", r, false) }, oFailed},
		{"Release", func(e *env, r *jobschedv1.JobRef) (bool, error) { return e.release("w", r) }, oReleased},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, options{virtualClock: true})
			job := e.submit(&jobschedv1.SubmitJobRequest{})
			cj := e.claim("w", 1)[0]
			r := ref(cj.GetId(), cj.GetFence())
			replayed, err := c.settle(e, r)
			wantOK(t, replayed, err, false)
			replayed, err = c.settle(e, r)
			wantOK(t, replayed, err, true)
			if o := outcomes(e.get(job.GetId())); !slices.Equal(o, []jobschedv1.AttemptOutcome{c.outcome}) {
				t.Fatalf("outcomes = %v", o)
			}
			e.checkInvariants()
		})
	}
}

// The §6.10 sequence: the single-column settled_fence design answered STALE_FENCE here.
func TestSettle_RetryAfterJobMovedOn_IsReplay(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	job := e.submit(&jobschedv1.SubmitJobRequest{})
	a := e.claim("A", 1)[0]
	replayed, err := e.fail("A", ref(a.GetId(), 1), false)
	wantOK(t, replayed, err, false)

	e.advance(2 * time.Hour)
	b := e.claim("B", 1)[0]
	replayed, err = e.complete("B", ref(b.GetId(), b.GetFence()))
	wantOK(t, replayed, err, false)

	replayed, err = e.fail("A", ref(a.GetId(), 1), false)
	wantOK(t, replayed, err, true)
	if e.get(job.GetId()).GetJob().GetState() != jobschedv1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal("replay must not touch the job")
	}
	e.checkInvariants()
}

func TestSettle_DifferentOutcomeSameFence_Stale(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	e.submit(&jobschedv1.SubmitJobRequest{})
	cj := e.claim("w", 1)[0]
	r := ref(cj.GetId(), cj.GetFence())
	replayed, err := e.fail("w", r, false)
	wantOK(t, replayed, err, false)
	_, err = e.complete("w", r)
	wantReason(t, err, codes.FailedPrecondition, "STALE_FENCE")
	_, err = e.complete("w", ref(cj.GetId(), 99))
	wantReason(t, err, codes.NotFound, "NOT_FOUND")
	e.checkInvariants()
}

func TestSettle_SlowWorkerBeforeReap_Commits(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	job := e.submit(&jobschedv1.SubmitJobRequest{})
	cj := e.claim("slow", 1)[0]
	e.clock.Advance(time.Minute)
	replayed, err := e.complete("slow", ref(cj.GetId(), cj.GetFence()))
	wantOK(t, replayed, err, false)
	e.loops.ReapOnce(ctxT(t))
	if e.get(job.GetId()).GetJob().GetState() != jobschedv1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal("slow worker's completion was lost")
	}
	e.checkInvariants()
}

func TestReap_SettleRace_ExactlyOneWins(t *testing.T) {
	e := newEnv(t, options{lease: 50 * time.Millisecond})
	const n = 200
	for range n {
		e.submit(&jobschedv1.SubmitJobRequest{})
	}
	jobs := e.claim("racer", n)
	time.Sleep(60 * time.Millisecond)

	var wg sync.WaitGroup
	results := make([]error, len(jobs))
	for i, cj := range jobs {
		wg.Go(func() { _, results[i] = e.complete("racer", ref(cj.GetId(), cj.GetFence())) })
	}
	wg.Go(func() { e.loops.ReapOnce(ctxT(t)) })
	wg.Wait()

	for i, cj := range jobs {
		got := e.get(cj.GetId())
		state, o := got.GetJob().GetState(), outcomes(got)
		switch results[i] {
		case nil:
			if state != jobschedv1.JobState_JOB_STATE_SUCCEEDED || o[0] != oSucceeded {
				t.Fatalf("job %d: complete returned OK but state=%v outcomes=%v", cj.GetId(), state, o)
			}
		default:
			wantReason(t, results[i], codes.FailedPrecondition, "STALE_FENCE")
			if state != jobschedv1.JobState_JOB_STATE_READY || o[0] != oExpired {
				t.Fatalf("job %d: stale but state=%v outcomes=%v", cj.GetId(), state, o)
			}
		}
	}
	e.checkInvariants()
}

func TestRelease_OverCap_ConsumesAttemptsAndDies(t *testing.T) {
	e := newEnv(t, options{virtualClock: true, releaseCap: 2})
	job := e.submit(&jobschedv1.SubmitJobRequest{MaxAttempts: 2})
	for i := range 4 {
		cj := e.claim("w", 1)
		if len(cj) != 1 {
			t.Fatalf("release %d: job not claimable", i)
		}
		replayed, err := e.release("w", ref(cj[0].GetId(), cj[0].GetFence()))
		wantOK(t, replayed, err, false)
		j := e.get(job.GetId()).GetJob()
		want := map[int]struct {
			attempt int32
			state   jobschedv1.JobState
		}{
			0: {0, jobschedv1.JobState_JOB_STATE_READY},
			1: {0, jobschedv1.JobState_JOB_STATE_READY},
			2: {1, jobschedv1.JobState_JOB_STATE_READY},
			3: {2, jobschedv1.JobState_JOB_STATE_DEAD},
		}[i]
		if j.GetAttempt() != want.attempt || j.GetState() != want.state {
			t.Fatalf("after release %d: attempt=%d state=%v, want %d %v", i, j.GetAttempt(), j.GetState(), want.attempt, want.state)
		}
	}
	if e.get(job.GetId()).GetJob().GetFinishedAt() == nil {
		t.Fatal("dead job without finished_at")
	}
	e.checkInvariants()
}

func TestFail_PermanentAndExhausted_GoDead(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	perm := e.submit(&jobschedv1.SubmitJobRequest{MaxAttempts: 5})
	cj := e.claim("w", 1)[0]
	_, err := e.fail("w", ref(cj.GetId(), cj.GetFence()), true)
	must(t, err)
	j := e.get(perm.GetId()).GetJob()
	if j.GetState() != jobschedv1.JobState_JOB_STATE_DEAD || j.GetFinishedAt() == nil || j.GetAttempt() != 1 {
		t.Fatalf("permanent: %v", j)
	}

	ex := e.submit(&jobschedv1.SubmitJobRequest{MaxAttempts: 3})
	for i := range 3 {
		e.advance(2 * time.Hour)
		cj := e.claim("w", 1)
		if len(cj) != 1 {
			t.Fatalf("attempt %d: not claimable", i+1)
		}
		_, err := e.fail("w", ref(cj[0].GetId(), cj[0].GetFence()), false)
		must(t, err)
	}
	j = e.get(ex.GetId()).GetJob()
	if j.GetState() != jobschedv1.JobState_JOB_STATE_DEAD || j.GetFinishedAt() == nil || j.GetLastError() != "boom" {
		t.Fatalf("exhausted: %v", j)
	}
	e.checkInvariants()
}

func TestRequeueDead_ResetsAndClaimsInMixedBatch(t *testing.T) {
	e := newEnv(t, options{virtualClock: true})
	dead := e.submit(&jobschedv1.SubmitJobRequest{MaxAttempts: 1})
	cj := e.claim("w", 1)[0]
	_, err := e.fail("w", ref(cj.GetId(), cj.GetFence()), false)
	must(t, err)
	fresh := e.submit(&jobschedv1.SubmitJobRequest{})

	resp, err := e.sched.RequeueDead(ctxT(t), &jobschedv1.RequeueDeadRequest{Ids: []int64{dead.GetId(), fresh.GetId()}})
	must(t, err)
	if !slices.Equal(resp.GetRequeued(), []int64{dead.GetId()}) || !slices.Equal(resp.GetSkipped(), []int64{fresh.GetId()}) {
		t.Fatalf("requeue = %v", resp)
	}
	got := e.claim("w", 10)
	if len(got) != 2 {
		t.Fatalf("claimed %d jobs, want 2", len(got))
	}
	for _, c := range got {
		if c.GetId() == dead.GetId() && (c.GetFence() != 2 || c.GetAttempt() != 1) {
			t.Fatalf("requeued job claimed with fence=%d attempt=%d", c.GetFence(), c.GetAttempt())
		}
	}
	if e.get(dead.GetId()).GetJob().GetLastError() != "boom" {
		t.Fatal("requeue must keep last_error")
	}
	e.checkInvariants()
}
