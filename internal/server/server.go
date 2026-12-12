package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/scheduler"
	"github.com/whynotramaa/jobsched/internal/store"
)

type Store interface {
	SubmitJob(ctx context.Context, p store.SubmitParams) (store.Job, bool, error)
	GetJob(ctx context.Context, id int64) (store.Job, []store.Attempt, error)
	CancelJob(ctx context.Context, id int64) error
	RequeueDead(ctx context.Context, ids []int64) ([]int64, []int64, error)
	UpsertSchedule(ctx context.Context, p store.ScheduleParams) (int64, error)
	SetScheduleEnabled(ctx context.Context, name string, enabled bool) error
	Claim(ctx context.Context, worker string, queues []string, maxJobs int, lease time.Duration) ([]store.ClaimedJob, error)
	Heartbeat(ctx context.Context, refs []store.JobRef, lease time.Duration) ([]store.JobRef, error)
	Complete(ctx context.Context, worker string, ref store.JobRef, result []byte) (store.SettleResult, error)
	Fail(ctx context.Context, worker string, ref store.JobRef, p store.FailParams) (store.SettleResult, error)
	Release(ctx context.Context, worker string, ref store.JobRef, releaseCap int) (store.SettleResult, error)
}

type Config struct {
	Lease              time.Duration
	MaxClaimBatch      int
	MaxHeartbeatBatch  int
	MaxWait            time.Duration
	BackoffBase        time.Duration
	BackoffCap         time.Duration
	ReleaseCap         int
	DefaultMaxAttempts int
	PayloadMaxBytes    int
	ResultMaxBytes     int
	ErrorMaxBytes      int
}

type deps struct {
	store Store
	hub   *scheduler.Hub
	cfg   Config
	rand  clock.Rand
	log   *slog.Logger
}

type SchedulerAPI struct {
	jobschedv1.UnimplementedSchedulerServiceServer
	deps
}

type WorkerAPI struct {
	jobschedv1.UnimplementedWorkerServiceServer
	deps
}

func New(s Store, hub *scheduler.Hub, cfg Config, r clock.Rand, log *slog.Logger) (*SchedulerAPI, *WorkerAPI) {
	d := deps{store: s, hub: hub, cfg: cfg, rand: r, log: log}
	return &SchedulerAPI{deps: d}, &WorkerAPI{deps: d}
}

var nameRE = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

func validName(field, v string) error {
	if !nameRE.MatchString(v) {
		return invalid(field + " must match ^[a-z0-9_.-]{1,64}$")
	}
	return nil
}

func (d *deps) validJSON(field string, b []byte, limit int) error {
	if len(b) > limit {
		return invalid(field + " exceeds the size limit")
	}
	if len(b) > 0 && !json.Valid(b) {
		return invalid(field + " must be valid JSON")
	}
	return nil
}

func (d *deps) maxAttempts(v int32) (int32, error) {
	if v == 0 {
		v = int32(d.cfg.DefaultMaxAttempts) // #nosec G115 -- validated to [1, 100]
	}
	if v < 1 || v > 100 {
		return 0, invalid("max_attempts must be in [1, 100]")
	}
	return v, nil
}

func (a *SchedulerAPI) SubmitJob(ctx context.Context, req *jobschedv1.SubmitJobRequest) (*jobschedv1.SubmitJobResponse, error) {
	if err := validName("queue", req.GetQueue()); err != nil {
		return nil, err
	}
	if err := validName("kind", req.GetKind()); err != nil {
		return nil, err
	}
	if err := a.validJSON("payload", req.GetPayload(), a.cfg.PayloadMaxBytes); err != nil {
		return nil, err
	}
	ma, err := a.maxAttempts(req.GetMaxAttempts())
	if err != nil {
		return nil, err
	}
	p := store.SubmitParams{Queue: req.GetQueue(), Kind: req.GetKind(), Payload: req.GetPayload(), MaxAttempts: ma}
	if req.RunAt != nil {
		t := req.GetRunAt().AsTime()
		p.RunAt = &t
	}
	if k := req.GetIdempotencyKey(); k != "" {
		p.IdempotencyKey = &k
	}
	job, dedup, err := a.store.SubmitJob(ctx, p)
	if err != nil {
		return nil, toStatus(err)
	}
	if !dedup {
		a.hub.Notify(job.Queue)
	}
	return &jobschedv1.SubmitJobResponse{Job: jobToProto(job), Deduplicated: dedup}, nil
}

func (a *SchedulerAPI) GetJob(ctx context.Context, req *jobschedv1.GetJobRequest) (*jobschedv1.GetJobResponse, error) {
	if req.GetId() <= 0 {
		return nil, invalid("id must be positive")
	}
	job, atts, err := a.store.GetJob(ctx, req.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	resp := &jobschedv1.GetJobResponse{Job: jobToProto(job), Attempts: make([]*jobschedv1.Attempt, 0, len(atts))}
	for _, at := range atts {
		resp.Attempts = append(resp.Attempts, &jobschedv1.Attempt{
			Fence: at.Fence, Worker: at.Worker, ClaimedAt: timestamppb.New(at.ClaimedAt),
			Outcome: outcomeToProto(at.Outcome), SettledAt: tsOrNil(at.SettledAt),
		})
	}
	return resp, nil
}

func (a *SchedulerAPI) CancelJob(ctx context.Context, req *jobschedv1.CancelJobRequest) (*jobschedv1.CancelJobResponse, error) {
	if req.GetId() <= 0 {
		return nil, invalid("id must be positive")
	}
	if err := a.store.CancelJob(ctx, req.GetId()); err != nil {
		return nil, toStatus(err)
	}
	return &jobschedv1.CancelJobResponse{}, nil
}

func (a *SchedulerAPI) RequeueDead(ctx context.Context, req *jobschedv1.RequeueDeadRequest) (*jobschedv1.RequeueDeadResponse, error) {
	if len(req.GetIds()) == 0 || len(req.GetIds()) > a.cfg.MaxHeartbeatBatch {
		return nil, invalid("ids must hold between 1 and max_heartbeat_batch entries")
	}
	rq, sk, err := a.store.RequeueDead(ctx, req.GetIds())
	if err != nil {
		return nil, toStatus(err)
	}
	if len(rq) > 0 {
		a.hub.NotifyAll()
	}
	return &jobschedv1.RequeueDeadResponse{Requeued: rq, Skipped: sk}, nil
}

func (a *SchedulerAPI) UpsertSchedule(ctx context.Context, req *jobschedv1.UpsertScheduleRequest) (*jobschedv1.UpsertScheduleResponse, error) {
	if err := validName("name", req.GetName()); err != nil {
		return nil, err
	}
	if err := validName("queue", req.GetQueue()); err != nil {
		return nil, err
	}
	if err := validName("kind", req.GetKind()); err != nil {
		return nil, err
	}
	if err := a.validJSON("payload", req.GetPayload(), a.cfg.PayloadMaxBytes); err != nil {
		return nil, err
	}
	ma, err := a.maxAttempts(req.GetMaxAttempts())
	if err != nil {
		return nil, err
	}
	if req.GetIntervalSeconds() <= 0 {
		return nil, invalid("interval_seconds must be positive")
	}
	policy := req.GetMissedPolicy()
	if policy == "" {
		policy = "fire_once"
	}
	if policy != "skip" && policy != "fire_once" && policy != "catch_up" {
		return nil, invalid("missed_policy must be skip, fire_once or catch_up")
	}
	p := store.ScheduleParams{
		Name: req.GetName(), Queue: req.GetQueue(), Kind: req.GetKind(), Payload: req.GetPayload(),
		MaxAttempts: ma, IntervalSeconds: req.GetIntervalSeconds(), MissedPolicy: policy,
	}
	if req.NextFireAt != nil {
		t := req.GetNextFireAt().AsTime()
		p.NextFireAt = &t
	}
	id, err := a.store.UpsertSchedule(ctx, p)
	if err != nil {
		return nil, toStatus(err)
	}
	return &jobschedv1.UpsertScheduleResponse{Id: id}, nil
}

func (a *SchedulerAPI) SetScheduleEnabled(ctx context.Context, req *jobschedv1.SetScheduleEnabledRequest) (*jobschedv1.SetScheduleEnabledResponse, error) {
	if err := validName("name", req.GetName()); err != nil {
		return nil, err
	}
	if err := a.store.SetScheduleEnabled(ctx, req.GetName(), req.GetEnabled()); err != nil {
		return nil, toStatus(err)
	}
	return &jobschedv1.SetScheduleEnabledResponse{}, nil
}

func (w *WorkerAPI) Claim(ctx context.Context, req *jobschedv1.ClaimRequest) (*jobschedv1.ClaimResponse, error) {
	if req.GetWorkerId() == "" {
		return nil, invalid("worker_id is required")
	}
	if len(req.GetQueues()) == 0 {
		return nil, invalid("queues is required")
	}
	for _, q := range req.GetQueues() {
		if err := validName("queues", q); err != nil {
			return nil, err
		}
	}
	if req.GetMaxJobs() <= 0 {
		return nil, invalid("max_jobs must be positive")
	}
	n := min(int(req.GetMaxJobs()), w.cfg.MaxClaimBatch)
	wait := min(req.GetWait().AsDuration(), w.cfg.MaxWait)
	resp := &jobschedv1.ClaimResponse{Lease: durationpb.New(w.cfg.Lease)}

	var waiter *scheduler.Waiter
	if wait > 0 {
		waiter = w.hub.Subscribe(req.GetQueues())
		defer waiter.Close()
	}
	waitCtx, cancel := context.WithTimeout(ctx, max(wait, 0))
	defer cancel()
	for {
		jobs, err := w.store.Claim(ctx, req.GetWorkerId(), req.GetQueues(), n, w.cfg.Lease)
		if err != nil {
			return nil, toStatus(err)
		}
		if len(jobs) > 0 || waiter == nil {
			for _, j := range jobs {
				resp.Jobs = append(resp.Jobs, &jobschedv1.ClaimedJob{
					Id: j.ID, Queue: j.Queue, Kind: j.Kind, Payload: j.Payload,
					Fence: j.Fence, Attempt: j.Attempt, MaxAttempts: j.MaxAttempts,
				})
			}
			return resp, nil
		}
		select {
		case <-waiter.C:
		case <-waitCtx.Done():
			return resp, nil
		case <-w.hub.Done():
			return resp, nil
		}
	}
}

func refs(in []*jobschedv1.JobRef) []store.JobRef {
	out := make([]store.JobRef, len(in))
	for i, r := range in {
		out[i] = store.JobRef{ID: r.GetId(), Fence: r.GetFence()}
	}
	return out
}

func (w *WorkerAPI) Heartbeat(ctx context.Context, req *jobschedv1.HeartbeatRequest) (*jobschedv1.HeartbeatResponse, error) {
	if req.GetWorkerId() == "" {
		return nil, invalid("worker_id is required")
	}
	if len(req.GetJobs()) > w.cfg.MaxHeartbeatBatch {
		return nil, invalid("too many jobs in one heartbeat")
	}
	lost, err := w.store.Heartbeat(ctx, refs(req.GetJobs()), w.cfg.Lease)
	if err != nil {
		return nil, toStatus(err)
	}
	resp := &jobschedv1.HeartbeatResponse{Lease: durationpb.New(w.cfg.Lease), Lost: make([]*jobschedv1.JobRef, 0, len(lost))}
	for _, r := range lost {
		resp.Lost = append(resp.Lost, &jobschedv1.JobRef{Id: r.ID, Fence: r.Fence})
	}
	return resp, nil
}

func validRef(worker string, r *jobschedv1.JobRef) (store.JobRef, error) {
	if worker == "" {
		return store.JobRef{}, invalid("worker_id is required")
	}
	if r.GetId() <= 0 || r.GetFence() <= 0 {
		return store.JobRef{}, invalid("job id and fence must be positive")
	}
	return store.JobRef{ID: r.GetId(), Fence: r.GetFence()}, nil
}

func (w *WorkerAPI) Complete(ctx context.Context, req *jobschedv1.CompleteRequest) (*jobschedv1.CompleteResponse, error) {
	ref, err := validRef(req.GetWorkerId(), req.GetJob())
	if err != nil {
		return nil, err
	}
	if err := w.validJSON("result", req.GetResult(), w.cfg.ResultMaxBytes); err != nil {
		return nil, err
	}
	var result []byte
	if len(req.GetResult()) > 0 {
		result = req.GetResult()
	}
	r, err := w.store.Complete(ctx, req.GetWorkerId(), ref, result)
	if err != nil {
		return nil, toStatus(err)
	}
	return &jobschedv1.CompleteResponse{Replayed: r.Replayed}, nil
}

func (w *WorkerAPI) Fail(ctx context.Context, req *jobschedv1.FailRequest) (*jobschedv1.FailResponse, error) {
	ref, err := validRef(req.GetWorkerId(), req.GetJob())
	if err != nil {
		return nil, err
	}
	r, err := w.store.Fail(ctx, req.GetWorkerId(), ref, store.FailParams{
		Error: truncate(req.GetError(), w.cfg.ErrorMaxBytes), Permanent: req.GetPermanent(),
		Jitter: w.rand.Float64(), BackoffBase: w.cfg.BackoffBase, BackoffCap: w.cfg.BackoffCap,
	})
	if err != nil {
		return nil, toStatus(err)
	}
	if !r.Replayed && r.State == "ready" {
		w.hub.Notify(r.Queue)
	}
	return &jobschedv1.FailResponse{Replayed: r.Replayed}, nil
}

func (w *WorkerAPI) Release(ctx context.Context, req *jobschedv1.ReleaseRequest) (*jobschedv1.ReleaseResponse, error) {
	ref, err := validRef(req.GetWorkerId(), req.GetJob())
	if err != nil {
		return nil, err
	}
	r, err := w.store.Release(ctx, req.GetWorkerId(), ref, w.cfg.ReleaseCap)
	if err != nil {
		return nil, toStatus(err)
	}
	if !r.Replayed && r.State == "ready" {
		w.hub.Notify(r.Queue)
	}
	return &jobschedv1.ReleaseResponse{Replayed: r.Replayed}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func tsOrNil(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

var stateToProto = map[string]jobschedv1.JobState{
	"ready": jobschedv1.JobState_JOB_STATE_READY, "running": jobschedv1.JobState_JOB_STATE_RUNNING,
	"succeeded": jobschedv1.JobState_JOB_STATE_SUCCEEDED, "dead": jobschedv1.JobState_JOB_STATE_DEAD,
	"cancelled": jobschedv1.JobState_JOB_STATE_CANCELLED,
}

func outcomeToProto(o *string) jobschedv1.AttemptOutcome {
	if o == nil {
		return jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_UNSPECIFIED
	}
	switch *o {
	case store.OutcomeSucceeded:
		return jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_SUCCEEDED
	case store.OutcomeFailed:
		return jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_FAILED
	case store.OutcomeReleased:
		return jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_RELEASED
	default:
		return jobschedv1.AttemptOutcome_ATTEMPT_OUTCOME_EXPIRED
	}
}

func jobToProto(j store.Job) *jobschedv1.Job {
	p := &jobschedv1.Job{
		Id: j.ID, Queue: j.Queue, Kind: j.Kind, Payload: j.Payload, State: stateToProto[j.State],
		RunAt: timestamppb.New(j.RunAt), Attempt: j.Attempt, MaxAttempts: j.MaxAttempts, Fence: j.Fence,
		Result: j.Result, CreatedAt: timestamppb.New(j.CreatedAt), FinishedAt: tsOrNil(j.FinishedAt),
		FireAt: tsOrNil(j.FireAt),
	}
	if j.LastError != nil {
		p.LastError = *j.LastError
	}
	if j.ScheduleID != nil {
		p.ScheduleId = *j.ScheduleID
	}
	return p
}
