package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/backoff"
	"github.com/whynotramaa/jobsched/internal/invariants"
	"github.com/whynotramaa/jobsched/internal/store"
)

const usage = `usage: jobctl [--addr host:port] <command> [flags]

commands:
  submit    --queue Q --kind K [--payload JSON] [--run-at RFC3339] [--max-attempts N] [--key K]
  get       ID
  cancel    ID
  requeue   ID [ID...]
  schedule  upsert --name N --queue Q --kind K --interval-seconds S [--payload JSON] [--max-attempts N]
                   [--next-fire-at RFC3339] [--missed-policy skip|fire_once|catch_up]
  schedule  enable NAME | disable NAME
  check     --database-url DSN [--terminal] [--metrics URL,...]   run the invariant checks`

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "jobctl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	root := flag.NewFlagSet("jobctl", flag.ContinueOnError)
	addr := root.String("addr", envOr("JOBSCHED_ADDR", "127.0.0.1:7070"), "schedulerd address")
	timeout := root.Duration("timeout", 30*time.Second, "overall deadline, retries included")
	root.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	if err := root.Parse(args); err != nil {
		return err
	}
	if root.NArg() == 0 {
		root.Usage()
		return errors.New("missing command")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	cmd, rest := root.Arg(0), root.Args()[1:]
	if cmd == "check" {
		return check(ctx, rest)
	}
	conn, err := grpc.NewClient("passthrough:///"+*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	c := jobschedv1.NewSchedulerServiceClient(conn)

	switch cmd {
	case "submit":
		return submit(ctx, c, rest)
	case "get":
		id, err := oneID(rest)
		if err != nil {
			return err
		}
		return call(ctx, true, func(ctx context.Context) (proto.Message, error) {
			return c.GetJob(ctx, &jobschedv1.GetJobRequest{Id: id})
		})
	case "cancel":
		id, err := oneID(rest)
		if err != nil {
			return err
		}
		return call(ctx, true, func(ctx context.Context) (proto.Message, error) {
			return c.CancelJob(ctx, &jobschedv1.CancelJobRequest{Id: id})
		})
	case "requeue":
		ids := make([]int64, 0, len(rest))
		for _, a := range rest {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				return fmt.Errorf("bad id %q", a)
			}
			ids = append(ids, id)
		}
		return call(ctx, true, func(ctx context.Context) (proto.Message, error) {
			return c.RequeueDead(ctx, &jobschedv1.RequeueDeadRequest{Ids: ids})
		})
	case "schedule":
		return schedule(ctx, c, rest)
	default:
		root.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func submit(ctx context.Context, c jobschedv1.SchedulerServiceClient, args []string) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	queue := fs.String("queue", "default", "queue")
	kind := fs.String("kind", "", "job kind")
	payload := fs.String("payload", "{}", "JSON payload")
	runAt := fs.String("run-at", "", "RFC3339 run time")
	maxAttempts := fs.Int("max-attempts", 0, "max attempts (0 = server default)")
	key := fs.String("key", "", "idempotency key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	req := &jobschedv1.SubmitJobRequest{
		Queue: *queue, Kind: *kind, Payload: []byte(*payload), MaxAttempts: int32(*maxAttempts), IdempotencyKey: *key, // #nosec G115 -- validated server-side
	}
	if *runAt != "" {
		t, err := time.Parse(time.RFC3339, *runAt)
		if err != nil {
			return fmt.Errorf("run-at: %w", err)
		}
		req.RunAt = timestamppb.New(t)
	}
	return call(ctx, *key != "", func(ctx context.Context) (proto.Message, error) { return c.SubmitJob(ctx, req) })
}

func schedule(ctx context.Context, c jobschedv1.SchedulerServiceClient, args []string) error {
	if len(args) == 0 {
		return errors.New("schedule: expected upsert, enable or disable")
	}
	switch args[0] {
	case "enable", "disable":
		if len(args) != 2 {
			return errors.New("schedule enable|disable NAME")
		}
		return call(ctx, true, func(ctx context.Context) (proto.Message, error) {
			return c.SetScheduleEnabled(ctx, &jobschedv1.SetScheduleEnabledRequest{Name: args[1], Enabled: args[0] == "enable"})
		})
	case "upsert":
	default:
		return fmt.Errorf("schedule: unknown subcommand %q", args[0])
	}
	fs := flag.NewFlagSet("schedule upsert", flag.ContinueOnError)
	name := fs.String("name", "", "schedule name")
	queue := fs.String("queue", "default", "queue")
	kind := fs.String("kind", "", "job kind")
	payload := fs.String("payload", "{}", "JSON payload")
	maxAttempts := fs.Int("max-attempts", 0, "max attempts")
	interval := fs.Int("interval-seconds", 0, "interval in seconds")
	next := fs.String("next-fire-at", "", "RFC3339 next fire time")
	policy := fs.String("missed-policy", "fire_once", "skip | fire_once | catch_up")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	req := &jobschedv1.UpsertScheduleRequest{
		Name: *name, Queue: *queue, Kind: *kind, Payload: []byte(*payload), MaxAttempts: int32(*maxAttempts), // #nosec G115 -- validated server-side
		IntervalSeconds: int32(*interval), MissedPolicy: *policy, // #nosec G115 -- validated server-side
	}
	if *next != "" {
		t, err := time.Parse(time.RFC3339, *next)
		if err != nil {
			return fmt.Errorf("next-fire-at: %w", err)
		}
		req.NextFireAt = timestamppb.New(t)
	}
	return call(ctx, true, func(ctx context.Context) (proto.Message, error) { return c.UpsertSchedule(ctx, req) })
}

func check(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	dsn := fs.String("database-url", os.Getenv("JOBSCHED_DATABASE_URL"), "PostgreSQL DSN")
	terminal := fs.Bool("terminal", false, "also require every job to be terminal (I1)")
	metricsURLs := fs.String("metrics", "", "comma-separated /metrics URLs to check for I10")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: *dsn, MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	st := store.New(pool, store.Options{})
	vs, err := invariants.Database(ctx, st)
	if err != nil {
		return err
	}
	if *terminal {
		more, err := invariants.Terminal(ctx, st)
		if err != nil {
			return err
		}
		vs = append(vs, more...)
	}
	if *metricsURLs != "" {
		more, err := invariants.Metrics(ctx, strings.Split(*metricsURLs, ","))
		if err != nil {
			return err
		}
		vs = append(vs, more...)
	}
	for _, v := range vs {
		fmt.Printf("%s job=%d %s\n", v.Invariant, v.JobID, v.Detail)
	}
	if len(vs) > 0 {
		return fmt.Errorf("%d invariant violations", len(vs))
	}
	fmt.Println("all invariants hold")
	return nil
}

// call retries UNAVAILABLE responses when retrying is safe, then prints the response as JSON.
func call(ctx context.Context, retrySafe bool, fn func(context.Context) (proto.Message, error)) error {
	var resp proto.Message
	err := backoff.Retry(ctx, backoff.Policy{Base: 100 * time.Millisecond, Cap: 2 * time.Second}, 0, func(ctx context.Context) (bool, error) {
		var err error
		resp, err = fn(ctx)
		if err != nil && retrySafe && status.Code(err) == codes.Unavailable {
			return false, err
		}
		return true, err
	})
	if err != nil {
		return err
	}
	b, err := protojson.MarshalOptions{Multiline: true, EmitUnpopulated: false}.Marshal(resp)
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func oneID(args []string) (int64, error) {
	if len(args) != 1 {
		return 0, errors.New("expected exactly one job id")
	}
	return strconv.ParseInt(args[0], 10, 64)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
