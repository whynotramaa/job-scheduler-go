package e2e

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/metrics"
	"github.com/whynotramaa/jobsched/internal/scheduler"
	"github.com/whynotramaa/jobsched/internal/server"
	"github.com/whynotramaa/jobsched/internal/store"
)

const pgImage = "mirror.gcr.io/library/postgres:18-alpine"

var baseDSN string

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	ctx := context.Background()
	baseDSN = os.Getenv("JOBSCHED_TEST_DATABASE_URL")
	if baseDSN == "" {
		_ = os.Setenv("TESTCONTAINERS_RYUK_DISABLED", "true")
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        pgImage,
				Env:          map[string]string{"POSTGRES_PASSWORD": "pg"},
				ExposedPorts: []string{"5432/tcp"},
				Cmd:          []string{"postgres", "-c", "fsync=off", "-c", "max_connections=300"},
				WaitingFor:   wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute),
			},
			Started: true,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "start postgres:", err)
			return 1
		}
		defer func() { _ = c.Terminate(context.WithoutCancel(ctx)) }()
		ep, err := c.PortEndpoint(ctx, "5432/tcp", "")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		baseDSN = "postgres://postgres:pg@" + ep + "/postgres?sslmode=disable"
	}
	if err := makeTemplate(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "template:", err)
		return 1
	}
	code := m.Run()
	if code == 0 {
		if err := goleak.Find(goleak.IgnoreCurrent()); err != nil {
			fmt.Fprintln(os.Stderr, "goleak:", err)
			return 1
		}
	}
	return code
}

func dsnFor(db string) string {
	cfg, err := pgxpool.ParseConfig(baseDSN)
	if err != nil {
		panic(err)
	}
	c := cfg.ConnConfig
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", c.User, c.Password, c.Host, c.Port, db)
}

func makeTemplate(ctx context.Context) error {
	admin, err := pgxpool.New(ctx, baseDSN)
	if err != nil {
		return err
	}
	defer admin.Close()
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS jobsched_template")
	if _, err := admin.Exec(ctx, "CREATE DATABASE jobsched_template"); err != nil {
		return err
	}
	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: dsnFor("jobsched_template"), MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	return store.Migrate(ctx, pool)
}

var dbSeq atomic.Int64

type options struct {
	virtualClock bool
	lease        time.Duration
	releaseCap   int
	maxCatchUp   int
	chaos        bool
}

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	store  *store.Store
	clock  *clock.Virtual
	hub    *scheduler.Hub
	loops  *scheduler.Loops
	m      *metrics.Scheduler
	conn   *grpc.ClientConn
	sched  jobschedv1.SchedulerServiceClient
	worker jobschedv1.WorkerServiceClient
	cfg    server.Config
	addr   string
}

func newEnv(t *testing.T, o options) *env {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t_%d_%d", os.Getpid(), dbSeq.Add(1))
	admin, err := pgxpool.New(ctx, baseDSN)
	must(t, err)
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE jobsched_template")
	must(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})

	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: dsnFor(name), MaxConns: 40, StatementTimeout: 30 * time.Second, IdleInTxTimeout: 30 * time.Second})
	must(t, err)
	e := &env{t: t, pool: pool, hub: scheduler.NewHub()}
	var clk clock.Clock = clock.DB{}
	if o.virtualClock {
		e.clock = clock.NewVirtual(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
		clk = e.clock
	}
	if o.lease == 0 {
		o.lease = 30 * time.Second
	}
	if o.releaseCap == 0 {
		o.releaseCap = 10
	}
	if o.maxCatchUp == 0 {
		o.maxCatchUp = 100
	}
	e.m = metrics.NewScheduler(metrics.NewRegistry())
	rnd := clock.NewRand(42)
	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	e.store = store.New(pool, store.Options{Clock: clk, Metrics: e.m, Logger: log, Rand: rnd, ChaosMode: o.chaos})
	e.loops = scheduler.NewLoops(e.store, e.hub, scheduler.Config{
		HubTick: 50 * time.Millisecond, ReaperInterval: 50 * time.Millisecond, ReaperBatch: 200,
		MaterializerInterval: 50 * time.Millisecond, MaxCatchUp: o.maxCatchUp,
		RetentionInterval: time.Hour, RetentionAge: time.Hour, RetentionBatch: 1000, GaugeInterval: time.Second,
	}, e.m, log, rnd)
	e.cfg = server.Config{
		Lease: o.lease, MaxClaimBatch: 100, MaxHeartbeatBatch: 1000, MaxWait: 5 * time.Second,
		BackoffBase: time.Second, BackoffCap: time.Hour, ReleaseCap: o.releaseCap, DefaultMaxAttempts: 5,
		PayloadMaxBytes: 256 << 10, ResultMaxBytes: 1 << 20, ErrorMaxBytes: 8 << 10,
	}
	sa, wa := server.New(e.store, e.hub, e.cfg, rnd, log)
	gs := grpc.NewServer(grpc.ChainUnaryInterceptor(server.Observe(e.m, 30*time.Second, e.cfg.MaxWait)))
	jobschedv1.RegisterSchedulerServiceServer(gs, sa)
	jobschedv1.RegisterWorkerServiceServer(gs, wa)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	must(t, err)
	e.addr = ln.Addr().String()
	served := make(chan struct{})
	go func() { defer close(served); _ = gs.Serve(ln) }()
	e.conn, err = grpc.NewClient("passthrough:///"+e.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	must(t, err)
	e.sched = jobschedv1.NewSchedulerServiceClient(e.conn)
	e.worker = jobschedv1.NewWorkerServiceClient(e.conn)
	t.Cleanup(func() {
		_ = e.conn.Close()
		e.hub.Close()
		gs.Stop()
		<-served
		pool.Close()
	})
	return e
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
