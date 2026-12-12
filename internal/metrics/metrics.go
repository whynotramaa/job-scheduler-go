package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

type Scheduler struct {
	Submitted           *prometheus.CounterVec
	Deduplicated        *prometheus.CounterVec
	ClaimDuration       prometheus.Histogram
	DispatchDelay       *prometheus.HistogramVec
	Jobs                *prometheus.GaugeVec
	LeaseExpired        *prometheus.CounterVec
	SettleRejected      *prometheus.CounterVec
	SettleReplayed      *prometheus.CounterVec
	Retries             *prometheus.CounterVec
	Dead                *prometheus.CounterVec
	ScheduleFired       *prometheus.CounterVec
	InvariantViolations prometheus.Counter
	PoolAcquire         prometheus.Histogram
	GRPCHandled         *prometheus.CounterVec
	GRPCHandling        *prometheus.HistogramVec
}

type Worker struct {
	SlotsInUse  prometheus.Gauge
	JobDuration *prometheus.HistogramVec
	LeaseLost   prometheus.Counter
}

func NewRegistry() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return r
}

var latencyBuckets = []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

func NewScheduler(reg prometheus.Registerer) *Scheduler {
	m := &Scheduler{
		Submitted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_jobs_submitted_total", Help: "Accepted submissions, deduplicated submits excluded.",
		}, []string{"queue"}),
		Deduplicated: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_jobs_deduplicated_total", Help: "Idempotent resubmits.",
		}, []string{"queue"}),
		ClaimDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "sched_claim_duration_seconds", Help: "Claim statement latency.", Buckets: latencyBuckets,
		}),
		DispatchDelay: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "sched_dispatch_delay_seconds", Help: "claimed_at - run_at.", Buckets: latencyBuckets,
		}, []string{"queue"}),
		Jobs: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "sched_jobs", Help: "Rows per queue and state.",
		}, []string{"queue", "state"}),
		LeaseExpired: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_lease_expired_total", Help: "Reaper expiries.",
		}, []string{"queue"}),
		SettleRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_settle_rejected_total", Help: "Stale settlements rejected.",
		}, []string{"rpc"}),
		SettleReplayed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_settle_replayed_total", Help: "Retried settlements answered as replays.",
		}, []string{"rpc"}),
		Retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_retries_total", Help: "Failed attempts that will be retried.",
		}, []string{"queue"}),
		Dead: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_dead_total", Help: "Jobs moved to dead.",
		}, []string{"queue"}),
		ScheduleFired: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sched_schedule_fired_total", Help: "Materialized jobs.",
		}, []string{"policy"}),
		InvariantViolations: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "sched_invariant_violations_total", Help: "Must stay at zero.",
		}),
		PoolAcquire: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "db_pool_acquire_seconds", Help: "Pool acquire latency.", Buckets: latencyBuckets,
		}),
		GRPCHandled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "grpc_server_handled_total", Help: "RPCs completed on the server.",
		}, []string{"grpc_method", "grpc_code"}),
		GRPCHandling: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "grpc_server_handling_seconds", Help: "RPC latency on the server.", Buckets: latencyBuckets,
		}, []string{"grpc_method"}),
	}
	reg.MustRegister(m.Submitted, m.Deduplicated, m.ClaimDuration, m.DispatchDelay, m.Jobs, m.LeaseExpired,
		m.SettleRejected, m.SettleReplayed, m.Retries, m.Dead, m.ScheduleFired, m.InvariantViolations,
		m.PoolAcquire, m.GRPCHandled, m.GRPCHandling)
	for _, rpc := range []string{"Complete", "Fail", "Release"} {
		m.SettleRejected.WithLabelValues(rpc)
		m.SettleReplayed.WithLabelValues(rpc)
	}
	for _, p := range []string{"skip", "fire_once", "catch_up"} {
		m.ScheduleFired.WithLabelValues(p)
	}
	return m
}

func NewWorker(reg prometheus.Registerer) *Worker {
	m := &Worker{
		SlotsInUse: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "worker_slots_in_use", Help: "Slots currently running a job.",
		}),
		JobDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "worker_job_duration_seconds", Help: "Handler runtime.", Buckets: latencyBuckets,
		}, []string{"kind"}),
		LeaseLost: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worker_lease_lost_total", Help: "Jobs abandoned mid-run.",
		}),
	}
	reg.MustRegister(m.SlotsInUse, m.JobDuration, m.LeaseLost)
	return m
}

// InitQueue creates the per-queue counter series at zero, so rate() sees the first increment.
func (m *Scheduler) InitQueue(queue string) {
	m.Submitted.WithLabelValues(queue)
	m.Deduplicated.WithLabelValues(queue)
	m.LeaseExpired.WithLabelValues(queue)
	m.Retries.WithLabelValues(queue)
	m.Dead.WithLabelValues(queue)
}
