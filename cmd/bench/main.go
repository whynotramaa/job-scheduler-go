//go:build bench

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: bench <command> [flags]

  env                              print the environment disclosure block
  run  --exp E1,E2,... [--reps 3]  run experiments against a fresh PostgreSQL container
  load --addr host:port --rate R   submit jobs at a fixed rate (drives the compose dashboard)`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := dispatch(ctx, os.Args[1], os.Args[2:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	exps := fs.String("exp", "E1,E2,E3,E4,E5,E7,E9,E10", "experiments to run")
	reps := fs.Int("reps", 3, "repetitions per configuration")
	out := fs.String("out", "bench-out", "directory for raw results")
	addr := fs.String("addr", "127.0.0.1:7070", "schedulerd address for load")
	rate := fs.Float64("rate", 50, "submits per second for load")
	dur := fs.Duration("duration", 0, "load duration (0 = until interrupted)")
	kind := fs.String("kind", "sleep", "job kind for load")
	queue := fs.String("queue", "bench", "queue for load")
	fs.DurationVar(&soakDuration, "soak", time.Hour, "E6 soak duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch cmd {
	case "env":
		fmt.Print(envBlock(ctx, ""))
		return nil
	case "load":
		return load(ctx, *addr, *queue, *kind, *rate, *dur)
	case "run":
		if err := os.MkdirAll(*out, 0o750); err != nil { // #nosec G703 -- operator-chosen output dir
			return err
		}
		pg, err := startPG(ctx)
		if err != nil {
			return err
		}
		defer pg.stop(ctx)
		report := &strings.Builder{}
		report.WriteString(envBlock(ctx, pg.name))
		for _, e := range strings.Split(*exps, ",") {
			fn, ok := experiments[strings.TrimSpace(e)]
			if !ok {
				return fmt.Errorf("unknown experiment %q", e)
			}
			fmt.Fprintf(os.Stderr, "running %s\n", e)
			section, err := fn(ctx, pg, *reps)
			if err != nil {
				return fmt.Errorf("%s: %w", e, err)
			}
			report.WriteString(section)
			fmt.Print(section)
			_ = os.WriteFile(filepath.Join(*out, "report.md"), []byte(report.String()), 0o600) // #nosec G703 -- operator-chosen output dir
		}
		return nil
	default:
		fmt.Fprintln(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func sh(ctx context.Context, name string, args ...string) string {
	out, err := exec.CommandContext(ctx, name, args...).Output() // #nosec G204 -- fixed diagnostic commands
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func envBlock(ctx context.Context, pgContainer string) string {
	var b strings.Builder
	cpu := sh(ctx, "sh", "-c", "grep -m1 'model name' /proc/cpuinfo | cut -d: -f2")
	mem := sh(ctx, "sh", "-c", "grep MemTotal /proc/meminfo | awk '{printf \"%.1f GiB\", $2/1048576}'")
	disk := sh(ctx, "sh", "-c", "df -h / | tail -1 | awk '{print $1\" \"$2}'")
	osName := sh(ctx, "sh", "-c", ". /etc/os-release && echo $PRETTY_NAME; uname -r")
	pgVersion, pgSettings := "n/a", "n/a"
	if pgContainer != "" {
		pgVersion = sh(ctx, "docker", "exec", pgContainer, "psql", "-U", "postgres", "-Atc", "SHOW server_version")
		pgSettings = sh(ctx, "docker", "exec", pgContainer, "psql", "-U", "postgres", "-Atc",
			"SELECT string_agg(name || '=' || setting, ', ') FROM pg_settings WHERE source NOT IN ('default', 'override') AND name NOT LIKE 'lc_%'")
	}
	fmt.Fprintf(&b, "## Environment\n\n")
	fmt.Fprintf(&b, "| | |\n|---|---|\n")
	fmt.Fprintf(&b, "| Date | %s |\n", time.Now().UTC().Format(time.DateOnly))
	fmt.Fprintf(&b, "| CPU | %s, %d logical cores |\n", strings.TrimSpace(cpu), runtime.NumCPU())
	fmt.Fprintf(&b, "| RAM | %s |\n", mem)
	fmt.Fprintf(&b, "| Disk | %s (PostgreSQL data on the container overlay filesystem) |\n", disk)
	fmt.Fprintf(&b, "| OS | %s |\n", strings.ReplaceAll(osName, "\n", ", kernel "))
	fmt.Fprintf(&b, "| Go | %s |\n", runtime.Version())
	fmt.Fprintf(&b, "| PostgreSQL | %s in Docker |\n", pgVersion)
	fmt.Fprintf(&b, "| Non-default PG settings | %s |\n", pgSettings)
	fmt.Fprintf(&b, "| Processes | PostgreSQL in one container; schedulerd and workers in-process in the bench binary, talking gRPC over loopback TCP |\n\n")
	return b.String()
}
