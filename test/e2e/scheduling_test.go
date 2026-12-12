package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/store"
)

func TestClaim_Concurrent_NoDoubleClaim(t *testing.T) {
	e := newEnv(t, options{})
	const jobs, workers = 10_000, 100
	_, err := e.pool.Exec(ctxT(t), `INSERT INTO jobs (kind) SELECT 'noop' FROM generate_series(1, $1)`, jobs)
	must(t, err)

	var (
		mu   sync.Mutex
		seen = make(map[int64]string, jobs)
		wg   sync.WaitGroup
	)
	for w := range workers {
		wg.Go(func() {
			name := fmt.Sprintf("w%d", w)
			for {
				got := e.claim(name, 10)
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, c := range got {
					if prev, dup := seen[c.GetId()]; dup {
						t.Errorf("job %d claimed by %s and %s", c.GetId(), prev, name)
					}
					seen[c.GetId()] = name
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != jobs {
		t.Fatalf("claimed %d distinct jobs, want %d", len(seen), jobs)
	}
	e.checkInvariants()
}

func TestHeartbeat_OverlappingBatches_NoDeadlockEscapes(t *testing.T) {
	e := newEnv(t, options{})
	_, err := e.pool.Exec(ctxT(t), `INSERT INTO jobs (kind) SELECT 'noop' FROM generate_series(1, 300)`)
	must(t, err)
	claimed := e.claim("hb", 100)
	claimed = append(claimed, e.claim("hb", 100)...)
	claimed = append(claimed, e.claim("hb", 100)...)
	refs := make([]*jobschedv1.JobRef, len(claimed))
	for i, c := range claimed {
		refs[i] = ref(c.GetId(), c.GetFence())
	}

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(g), 7)) // #nosec G404 G115 -- test shuffle, g < 16
			for range 20 {
				batch := append([]*jobschedv1.JobRef(nil), refs...)
				r.Shuffle(len(batch), func(i, j int) { batch[i], batch[j] = batch[j], batch[i] })
				resp, err := e.worker.Heartbeat(ctxT(t), &jobschedv1.HeartbeatRequest{WorkerId: "hb", Jobs: batch[:200]})
				if err != nil {
					t.Errorf("heartbeat: %v", err)
					return
				}
				if len(resp.GetLost()) != 0 {
					t.Errorf("lost %d live jobs", len(resp.GetLost()))
					return
				}
			}
		})
	}
	wg.Wait()
	e.checkInvariants()
}

func TestSubmit_Idempotent(t *testing.T) {
	e := newEnv(t, options{})
	req := func() *jobschedv1.SubmitJobRequest {
		return &jobschedv1.SubmitJobRequest{Queue: "mail", Kind: "send", Payload: []byte(`{"to": "a", "n": 1}`), MaxAttempts: 3, IdempotencyKey: "order-7"}
	}
	t.Run("SameRequest", func(t *testing.T) {
		first, err := e.sched.SubmitJob(ctxT(t), req())
		must(t, err)
		r := req()
		r.Payload = []byte(`{"n":1,"to":"a"}`)
		again, err := e.sched.SubmitJob(ctxT(t), r)
		must(t, err)
		if !again.GetDeduplicated() || again.GetJob().GetId() != first.GetJob().GetId() || first.GetDeduplicated() {
			t.Fatalf("first=%v again=%v", first, again)
		}
	})
	t.Run("DifferentRequest_Rejected", func(t *testing.T) {
		for _, mutate := range []func(*jobschedv1.SubmitJobRequest){
			func(r *jobschedv1.SubmitJobRequest) { r.Kind = "other" },
			func(r *jobschedv1.SubmitJobRequest) { r.Payload = []byte(`{"to":"b"}`) },
			func(r *jobschedv1.SubmitJobRequest) { r.MaxAttempts = 4 },
		} {
			r := req()
			mutate(r)
			_, err := e.sched.SubmitJob(ctxT(t), r)
			wantReason(t, err, codes.AlreadyExists, "IDEMPOTENCY_KEY_REUSED")
		}
	})
	t.Run("Validation", func(t *testing.T) {
		for _, r := range []*jobschedv1.SubmitJobRequest{
			{Queue: "Bad Queue", Kind: "k"},
			{Queue: "q", Kind: "k", Payload: []byte("{not json")},
			{Queue: "q", Kind: "k", MaxAttempts: 101},
		} {
			_, err := e.sched.SubmitJob(ctxT(t), r)
			wantReason(t, err, codes.InvalidArgument, "VALIDATION")
		}
	})
}

func TestMaterialize_Policies(t *testing.T) {
	e := newEnv(t, options{virtualClock: true, maxCatchUp: 5})
	start := *e.clock.SQLNow()
	for _, policy := range []string{"skip", "fire_once", "catch_up"} {
		_, err := e.sched.UpsertSchedule(ctxT(t), &jobschedv1.UpsertScheduleRequest{
			Name: policy, Queue: "sched", Kind: "noop", IntervalSeconds: 10,
			NextFireAt: timestamppb.New(start), MissedPolicy: policy,
		})
		must(t, err)
	}
	count := func(name string) int {
		var n int
		must(t, e.pool.QueryRow(ctxT(t), `SELECT count(*) FROM jobs j JOIN schedules s ON s.id = j.schedule_id WHERE s.name = $1`, name).Scan(&n))
		return n
	}
	e.advance(0)
	for _, p := range []string{"skip", "fire_once", "catch_up"} {
		if c := count(p); c != 1 {
			t.Fatalf("%s on time: %d jobs, want 1", p, c)
		}
	}
	e.advance(95 * time.Second)
	want := map[string]int{"skip": 1, "fire_once": 2, "catch_up": 1 + 5}
	for p, w := range want {
		if c := count(p); c != w {
			t.Errorf("%s after a 9-slot gap: %d jobs, want %d", p, c, w)
		}
	}
	var next time.Time
	must(t, e.pool.QueryRow(ctxT(t), `SELECT next_fire_at FROM schedules WHERE name = 'catch_up'`).Scan(&next))
	if want := start.Add(100 * time.Second); !next.Equal(want) {
		t.Errorf("next_fire_at = %v, want %v", next, want)
	}
	e.checkInvariants()
}

func TestMaterialize_ConcurrentInstances_NoDuplicateSlots(t *testing.T) {
	e := newEnv(t, options{})
	past := time.Now().Add(-time.Hour)
	for i := range 20 {
		_, err := e.sched.UpsertSchedule(ctxT(t), &jobschedv1.UpsertScheduleRequest{
			Name: fmt.Sprintf("s%d", i), Queue: "sched", Kind: "noop", IntervalSeconds: 60,
			NextFireAt: timestamppb.New(past), MissedPolicy: "catch_up",
		})
		must(t, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				e.loops.MaterializeOnce(ctxT(t))
			}
		})
	}
	wg.Wait()
	var n int
	must(t, e.pool.QueryRow(ctxT(t), `SELECT count(*) FROM jobs`).Scan(&n))
	if n != 20*61 {
		t.Fatalf("%d jobs, want %d", n, 20*61)
	}
	e.checkInvariants()
}

func TestTriggers_RejectTampering(t *testing.T) {
	e := newEnv(t, options{})
	e.submit(&jobschedv1.SubmitJobRequest{})
	running := e.claim("w", 1)[0]
	e.submit(&jobschedv1.SubmitJobRequest{})
	_, err := e.complete("w", ref(running.GetId(), running.GetFence()))
	must(t, err)

	for name, sql := range map[string]string{
		"IllegalTransition_SucceededToReady": `UPDATE jobs SET state = 'ready', finished_at = NULL, result = NULL WHERE state = 'succeeded'`,
		"IllegalTransition_ReadyToDead":      `UPDATE jobs SET state = 'dead', finished_at = now() WHERE state = 'ready'`,
		"FenceTamper":                        `UPDATE jobs SET fence = fence + 1 WHERE state = 'ready'`,
		"ClaimWithoutFenceBump":              `UPDATE jobs SET state = 'running', lease_owner = 'x', lease_until = now() WHERE state = 'ready'`,
		"ImmutableColumn":                    `UPDATE jobs SET kind = 'other'`,
		"AttemptOutcomeImmutable":            `UPDATE attempts SET outcome = 'failed' WHERE outcome = 'succeeded'`,
		"RequeueWithoutAttemptReset":         `UPDATE jobs SET state = 'ready', finished_at = NULL, result = NULL, attempt = max_attempts WHERE state = 'succeeded'`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.pool.Exec(ctxT(t), sql)
			if err == nil {
				t.Fatal("statement succeeded, want a constraint or trigger error")
			}
		})
	}
	e.checkInvariants()
}

func TestClaimPlan_FutureDatedBacklog_Bounded(t *testing.T) {
	e := newEnv(t, options{})
	ctx := ctxT(t)
	_, err := e.pool.Exec(ctx, `INSERT INTO jobs (kind, run_at) SELECT 'noop', now() + interval '1 day' FROM generate_series(1, 50000)`)
	must(t, err)
	_, err = e.pool.Exec(ctx, `INSERT INTO jobs (kind, run_at) SELECT 'noop', now() - interval '1 minute' FROM generate_series(1, 100)`)
	must(t, err)
	_, err = e.pool.Exec(ctx, `ANALYZE jobs`)
	must(t, err)

	tx, err := e.pool.Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var raw []byte
	must(t, tx.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+store.ClaimSQL, "default", 10, "explain", 30.0, nil).Scan(&raw))

	var plan []struct {
		Plan planNode `json:"Plan"`
	}
	must(t, json.Unmarshal(raw, &plan))
	usesIndex, pick, total := false, -1, 0
	var walk func(n planNode)
	walk = func(n planNode) {
		if n.IndexName == "jobs_claim" {
			usesIndex = true
		}
		if n.NodeType == "Limit" && pick < 0 {
			pick = n.SharedHit + n.SharedRead
		}
		total = max(total, n.SharedHit+n.SharedRead)
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(plan[0].Plan)
	if !usesIndex {
		t.Fatalf("claim plan does not use jobs_claim:\n%s", raw)
	}
	const maxPick, maxTotal = 50, 1000
	if pick < 0 || pick > maxPick || total > maxTotal {
		t.Fatalf("claim touched %d buffers picking (max %d) and %d overall (max %d):\n%s", pick, maxPick, total, maxTotal, raw)
	}
	t.Logf("claim plan: %d shared buffers to pick, %d overall", pick, total)
}

type planNode struct {
	NodeType   string     `json:"Node Type"`
	IndexName  string     `json:"Index Name"`
	SharedHit  int        `json:"Shared Hit Blocks"`
	SharedRead int        `json:"Shared Read Blocks"`
	Plans      []planNode `json:"Plans"`
}
