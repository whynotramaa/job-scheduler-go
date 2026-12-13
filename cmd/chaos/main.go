package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: chaos <command> [flags]

  run     --seed N | --schedule FILE    one run, exit 1 on a violation
  smoke   --seeds "1 2 3"               fixed seeds, every fault type covered per seed
  sweep   --runs N                      random seeds; failing seeds are replayed, shrunk and written to --out
  shrink  --schedule FILE               shrink a failing schedule`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := dispatch(ctx, os.Args[1], os.Args[2:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "chaos:", err)
		os.Exit(1)
	}
}

type common struct {
	bin      string
	out      string
	duration time.Duration
	settle   time.Duration
	workers  int
	jobs     int
	replays  int
	verbose  bool
}

func (c *common) bind(fs *flag.FlagSet) {
	fs.StringVar(&c.bin, "bin", "bin", "directory holding the schedulerd and worker binaries")
	fs.StringVar(&c.out, "out", "chaos-out", "output directory")
	fs.DurationVar(&c.duration, "duration", 20*time.Second, "fault window")
	fs.DurationVar(&c.settle, "settle", 60*time.Second, "max wait for every job to finish after faults stop")
	fs.IntVar(&c.workers, "workers", 3, "worker processes")
	fs.IntVar(&c.jobs, "jobs", 150, "jobs submitted")
	fs.IntVar(&c.replays, "replays", 20, "replays of a failing seed when measuring reproduction rate")
	fs.BoolVar(&c.verbose, "v", false, "log every fault")
}

func (c *common) logger() *slog.Logger {
	lvl := slog.LevelWarn
	if c.verbose {
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

func (c *common) opts(name string) runOpts {
	return runOpts{bin: c.bin, dir: filepath.Join(c.out, name), settle: c.settle, log: c.logger()}
}

func dispatch(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var c common
	c.bind(fs)
	seed := fs.Uint64("seed", 1, "seed")
	seeds := fs.String("seeds", "1 2 3 4 5 6 7", "seeds for smoke")
	sched := fs.String("schedule", "", "schedule JSON file")
	runs := fs.Int("runs", 20, "sweep runs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	abs, err := filepath.Abs(c.bin)
	if err != nil {
		return err
	}
	c.bin = abs

	switch cmd {
	case "run":
		s := Generate(*seed, c.duration, c.workers, c.jobs, false)
		if *sched != "" {
			if s, err = loadSchedule(*sched); err != nil {
				return err
			}
		}
		return runOne(ctx, &c, s, fmt.Sprintf("seed-%d", s.Seed))
	case "smoke":
		var failed []string
		for _, f := range strings.Fields(*seeds) {
			n, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				return err
			}
			s := Generate(n, c.duration, c.workers, c.jobs, true)
			if err := runOne(ctx, &c, s, "smoke-"+f); err != nil {
				fmt.Fprintln(os.Stderr, "chaos:", err)
				failed = append(failed, f)
			}
		}
		if len(failed) > 0 {
			return fmt.Errorf("smoke failed for seeds %v", failed)
		}
		return nil
	case "sweep":
		return sweep(ctx, &c, *runs)
	case "shrink":
		if *sched == "" {
			return errors.New("shrink needs --schedule")
		}
		s, err := loadSchedule(*sched)
		if err != nil {
			return err
		}
		return shrinkAndReport(ctx, &c, s)
	default:
		fmt.Fprintln(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func runOne(ctx context.Context, c *common, s Schedule, name string) error {
	res, err := Run(ctx, s, c.opts(name))
	if err != nil {
		return fmt.Errorf("%s: harness error: %w", name, err)
	}
	_ = writeJSON(filepath.Join(c.out, name, "schedule.json"), s)
	_ = writeJSON(filepath.Join(c.out, name, "result.json"), res)
	fmt.Printf("%s: %d events, %d/%d jobs terminal, %d stale rejections, %d replays, %d violations (%s)\n",
		name, len(s.Events), res.Terminal, res.Jobs, res.Stale, res.Replays, len(res.Violations), res.Elapsed.Round(time.Second))
	for _, v := range res.Violations {
		fmt.Printf("  %s job=%d %s\n", v.Invariant, v.JobID, v.Detail)
	}
	if res.Failed() {
		return fmt.Errorf("%s: invariants violated", name)
	}
	return nil
}

func sweep(ctx context.Context, c *common, runs int) error {
	var failures []uint64
	for i := range runs {
		if ctx.Err() != nil {
			break
		}
		seed := rand.Uint64() // #nosec G404 -- seed selection
		s := Generate(seed, c.duration, c.workers, c.jobs, false)
		name := fmt.Sprintf("sweep-%d-%d", i, seed)
		if err := runOne(ctx, c, s, name); err != nil {
			failures = append(failures, seed)
			if err := shrinkAndReport(ctx, c, s); err != nil {
				fmt.Fprintln(os.Stderr, "shrink:", err)
			}
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d failing seeds: %v", len(failures), failures)
	}
	return nil
}
