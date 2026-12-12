package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Scheduler struct {
	DatabaseURL          string
	Listen               string
	MetricsListen        string
	Lease                time.Duration
	MaxClaimBatch        int
	MaxHeartbeatBatch    int
	MaxWait              time.Duration
	HubTick              time.Duration
	ReaperInterval       time.Duration
	ReaperBatch          int
	MaterializerInterval time.Duration
	MaxCatchUp           int
	RetentionInterval    time.Duration
	RetentionAge         time.Duration
	RetentionBatch       int
	BackoffBase          time.Duration
	BackoffCap           time.Duration
	ReleaseCap           int
	DefaultMaxAttempts   int
	PayloadMaxBytes      int
	ResultMaxBytes       int
	ErrorMaxBytes        int
	StatementTimeout     time.Duration
	IdleInTxTimeout      time.Duration
	PoolMaxConns         int
	Migrate              bool
	ChaosMode            bool
	Chaos                Faults

	envErrs []error
}

// Faults configures the seeded fault-injection interceptors used in chaos mode.
type Faults struct {
	Seed             uint64
	DropRequestRate  float64
	DropResponseRate float64
	DelayRate        float64
	Delay            time.Duration
}

// Bind registers every field on fs. Environment variables JOBSCHED_<FLAG> set the defaults, flags win.
func (c *Scheduler) Bind(fs *flag.FlagSet) {
	b := binder{fs: fs, errs: &c.envErrs}
	b.str(&c.DatabaseURL, "database-url", "postgres://postgres:postgres@127.0.0.1:5432/jobsched?sslmode=disable", "PostgreSQL DSN")
	b.str(&c.Listen, "listen", "127.0.0.1:7070", "gRPC listen address")
	b.str(&c.MetricsListen, "metrics-listen", "127.0.0.1:9090", "metrics/health/pprof listen address")
	b.dur(&c.Lease, "lease", 30*time.Second, "lease duration")
	b.int(&c.MaxClaimBatch, "max-claim-batch", 100, "max jobs per claim")
	b.int(&c.MaxHeartbeatBatch, "max-heartbeat-batch", 1000, "max jobs per heartbeat")
	b.dur(&c.MaxWait, "max-wait", 30*time.Second, "max long-poll wait")
	b.dur(&c.HubTick, "hub-tick", 250*time.Millisecond, "wakeup hub tick (jittered ±20%)")
	b.dur(&c.ReaperInterval, "reaper-interval", time.Second, "reaper interval")
	b.int(&c.ReaperBatch, "reaper-batch", 200, "reaper batch size")
	b.dur(&c.MaterializerInterval, "materializer-interval", time.Second, "materializer interval")
	b.int(&c.MaxCatchUp, "max-catch-up", 100, "max slots created per catch_up pass")
	b.dur(&c.RetentionInterval, "retention-interval", time.Minute, "retention interval")
	b.dur(&c.RetentionAge, "retention-age", 7*24*time.Hour, "age after which terminal jobs are deleted")
	b.int(&c.RetentionBatch, "retention-batch", 1000, "retention batch size")
	b.dur(&c.BackoffBase, "backoff-base", time.Second, "retry backoff base")
	b.dur(&c.BackoffCap, "backoff-cap", time.Hour, "retry backoff cap")
	b.int(&c.ReleaseCap, "release-cap", 10, "graceful releases refunded per job")
	b.int(&c.DefaultMaxAttempts, "default-max-attempts", 5, "max_attempts when a request sends 0")
	b.int(&c.PayloadMaxBytes, "payload-max-bytes", 256<<10, "max payload size")
	b.int(&c.ResultMaxBytes, "result-max-bytes", 1<<20, "max result size")
	b.int(&c.ErrorMaxBytes, "error-max-bytes", 8<<10, "max stored error length")
	b.dur(&c.StatementTimeout, "statement-timeout", 5*time.Second, "PostgreSQL statement_timeout")
	b.dur(&c.IdleInTxTimeout, "idle-in-tx-timeout", 10*time.Second, "PostgreSQL idle_in_transaction_session_timeout")
	b.int(&c.PoolMaxConns, "pool-max-conns", 20, "connection pool size")
	b.boolean(&c.Migrate, "migrate", false, "apply migrations at startup")
	b.boolean(&c.ChaosMode, "chaos-mode", false, "enable exec_log and fault injection (needs JOBSCHED_ALLOW_CHAOS=1)")
	c.Chaos.bind(b)
}

func (f *Faults) bind(b binder) {
	b.u64(&f.Seed, "chaos-seed", 1, "fault injection seed")
	b.f64(&f.DropRequestRate, "chaos-drop-request", 0, "probability a request is dropped before it is sent")
	b.f64(&f.DropResponseRate, "chaos-drop-response", 0, "probability a response is dropped after commit")
	b.f64(&f.DelayRate, "chaos-delay-rate", 0, "probability a call is delayed")
	b.dur(&f.Delay, "chaos-delay", 0, "injected delay")
}

func (c *Scheduler) Validate() error {
	errs := append([]error(nil), c.envErrs...)
	pos := func(name string, v time.Duration) {
		if v <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	posI := func(name string, v int) {
		if v <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("database-url is required"))
	}
	pos("lease", c.Lease)
	pos("max-wait", c.MaxWait)
	pos("hub-tick", c.HubTick)
	pos("reaper-interval", c.ReaperInterval)
	pos("materializer-interval", c.MaterializerInterval)
	pos("retention-interval", c.RetentionInterval)
	pos("retention-age", c.RetentionAge)
	pos("backoff-base", c.BackoffBase)
	pos("statement-timeout", c.StatementTimeout)
	pos("idle-in-tx-timeout", c.IdleInTxTimeout)
	posI("max-claim-batch", c.MaxClaimBatch)
	posI("max-heartbeat-batch", c.MaxHeartbeatBatch)
	posI("reaper-batch", c.ReaperBatch)
	posI("max-catch-up", c.MaxCatchUp)
	posI("retention-batch", c.RetentionBatch)
	posI("payload-max-bytes", c.PayloadMaxBytes)
	posI("result-max-bytes", c.ResultMaxBytes)
	posI("error-max-bytes", c.ErrorMaxBytes)
	posI("pool-max-conns", c.PoolMaxConns)
	if c.BackoffCap < c.BackoffBase {
		errs = append(errs, errors.New("backoff-cap must be >= backoff-base"))
	}
	if c.ReleaseCap < 0 {
		errs = append(errs, errors.New("release-cap must be >= 0"))
	}
	if c.DefaultMaxAttempts < 1 || c.DefaultMaxAttempts > 100 {
		errs = append(errs, errors.New("default-max-attempts must be in [1, 100]"))
	}
	errs = append(errs, c.Chaos.Validate())
	if c.ChaosMode && os.Getenv("JOBSCHED_ALLOW_CHAOS") != "1" {
		errs = append(errs, errors.New("chaos-mode requires JOBSCHED_ALLOW_CHAOS=1"))
	}
	return errors.Join(errs...)
}

func (f Faults) Validate() error {
	for _, r := range []float64{f.DropRequestRate, f.DropResponseRate, f.DelayRate} {
		if r < 0 || r > 1 {
			return errors.New("chaos rates must be in [0, 1]")
		}
	}
	return nil
}

// Parse binds, parses and validates in one step.
func Parse[T interface {
	Bind(*flag.FlagSet)
	Validate() error
}](name string, c T, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	c.Bind(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	return nil
}

type binder struct {
	fs   *flag.FlagSet
	errs *[]error
}

func envName(flagName string) string {
	return "JOBSCHED_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

func (b binder) bindFunc(name, def, usage string, set func(string) error) {
	if err := set(def); err != nil {
		panic(fmt.Sprintf("bad default for %s: %v", name, err))
	}
	if v, ok := os.LookupEnv(envName(name)); ok {
		if err := set(v); err != nil {
			*b.errs = append(*b.errs, fmt.Errorf("%s=%q: %w", envName(name), v, err))
		}
	}
	b.fs.Func(name, fmt.Sprintf("%s (env %s, default %s)", usage, envName(name), def), set)
}

func (b binder) str(p *string, name, def, usage string) {
	b.bindFunc(name, def, usage, func(s string) error { *p = s; return nil })
}

func (b binder) dur(p *time.Duration, name string, def time.Duration, usage string) {
	b.bindFunc(name, def.String(), usage, func(s string) error {
		d, err := time.ParseDuration(s)
		*p = d
		return err
	})
}

func (b binder) int(p *int, name string, def int, usage string) {
	b.bindFunc(name, strconv.Itoa(def), usage, func(s string) error {
		v, err := strconv.Atoi(s)
		*p = v
		return err
	})
}

func (b binder) u64(p *uint64, name string, def uint64, usage string) {
	b.bindFunc(name, strconv.FormatUint(def, 10), usage, func(s string) error {
		v, err := strconv.ParseUint(s, 10, 64)
		*p = v
		return err
	})
}

func (b binder) f64(p *float64, name string, def float64, usage string) {
	b.bindFunc(name, strconv.FormatFloat(def, 'g', -1, 64), usage, func(s string) error {
		v, err := strconv.ParseFloat(s, 64)
		*p = v
		return err
	})
}

func (b binder) boolean(p *bool, name string, def bool, usage string) {
	set := func(s string) error {
		v, err := strconv.ParseBool(s)
		*p = v
		return err
	}
	_ = set(strconv.FormatBool(def))
	if v, ok := os.LookupEnv(envName(name)); ok {
		if err := set(v); err != nil {
			*b.errs = append(*b.errs, fmt.Errorf("%s=%q: %w", envName(name), v, err))
		}
	}
	b.fs.BoolFunc(name, fmt.Sprintf("%s (env %s)", usage, envName(name)), set)
}

type Worker struct {
	Addr          string
	WorkerID      string
	Queues        string
	Slots         int
	Grace         time.Duration
	PollWait      time.Duration
	MetricsListen string
	ChaosMode     bool
	SettleLog     string
	Chaos         Faults

	envErrs []error
}

func (c *Worker) Bind(fs *flag.FlagSet) {
	b := binder{fs: fs, errs: &c.envErrs}
	b.str(&c.Addr, "addr", "127.0.0.1:7070", "schedulerd gRPC address (comma-separated for several)")
	b.str(&c.WorkerID, "worker-id", "", "worker id (default host-pid)")
	b.str(&c.Queues, "queues", "default", "comma-separated queues in priority order")
	b.int(&c.Slots, "slots", 8, "concurrent jobs")
	b.dur(&c.Grace, "grace", 20*time.Second, "shutdown grace period")
	b.dur(&c.PollWait, "poll-wait", 30*time.Second, "long-poll wait")
	b.str(&c.MetricsListen, "metrics-listen", "127.0.0.1:9091", "metrics/health/pprof listen address")
	b.boolean(&c.ChaosMode, "chaos-mode", false, "enable fault injection and the settle log (needs JOBSCHED_ALLOW_CHAOS=1)")
	b.str(&c.SettleLog, "settle-log", "", "append one JSON line per settlement response (chaos mode)")
	c.Chaos.bind(b)
}

func (c *Worker) Validate() error {
	errs := append([]error(nil), c.envErrs...)
	if c.Addr == "" {
		errs = append(errs, errors.New("addr is required"))
	}
	if c.Queues == "" {
		errs = append(errs, errors.New("queues is required"))
	}
	if c.Slots <= 0 {
		errs = append(errs, errors.New("slots must be positive"))
	}
	if c.Grace <= 0 || c.PollWait <= 0 {
		errs = append(errs, errors.New("grace and poll-wait must be positive"))
	}
	errs = append(errs, c.Chaos.Validate())
	if c.ChaosMode && os.Getenv("JOBSCHED_ALLOW_CHAOS") != "1" {
		errs = append(errs, errors.New("chaos-mode requires JOBSCHED_ALLOW_CHAOS=1"))
	}
	return errors.Join(errs...)
}
