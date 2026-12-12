package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// fails reports whether any of k replays of s violates an invariant.
func fails(ctx context.Context, c *common, s Schedule, k int, tag string) bool {
	for i := range k {
		res, err := Run(ctx, s, c.opts(fmt.Sprintf("%s-%d", tag, i)))
		if err == nil && res.Failed() {
			return true
		}
	}
	return false
}

func reproRate(ctx context.Context, c *common, s Schedule, tag string) (int, int) {
	hits := 0
	for i := range c.replays {
		res, err := Run(ctx, s, c.opts(fmt.Sprintf("%s-replay-%d", tag, i)))
		if err == nil && res.Failed() {
			hits++
		}
	}
	return hits, c.replays
}

// ddmin over the event list, then over job count and job duration.
func shrink(ctx context.Context, c *common, s Schedule) Schedule {
	const k = 3
	step := 0
	try := func(cand Schedule) bool {
		step++
		return fails(ctx, c, cand, k, fmt.Sprintf("shrink-%d-%d", s.Seed, step))
	}
	n := 2
	for len(s.Events) >= 2 && ctx.Err() == nil {
		reduced := false
		for _, chunk := range split(len(s.Events), n) {
			cand := s
			cand.Events = append(append([]Event(nil), s.Events[:chunk[0]]...), s.Events[chunk[1]:]...)
			if try(cand) {
				s, n, reduced = cand, max(n-1, 2), true
				break
			}
		}
		if !reduced {
			if n >= len(s.Events) {
				break
			}
			n = min(len(s.Events), 2*n)
		}
	}
	for s.Jobs > 1 && ctx.Err() == nil {
		cand := s
		cand.Jobs = s.Jobs / 2
		if !try(cand) {
			break
		}
		s = cand
	}
	for s.JobMs > 10 && ctx.Err() == nil {
		cand := s
		cand.JobMs = s.JobMs / 2
		if !try(cand) {
			break
		}
		s = cand
	}
	return s
}

func split(length, n int) [][2]int {
	var out [][2]int
	size := (length + n - 1) / n
	for i := 0; i < length; i += size {
		out = append(out, [2]int{i, min(i+size, length)})
	}
	return out
}

func shrinkAndReport(ctx context.Context, c *common, s Schedule) error {
	tag := fmt.Sprintf("seed-%d", s.Seed)
	hits, total := reproRate(ctx, c, s, tag)
	minimal := shrink(ctx, c, s)
	dir := filepath.Join(c.out, tag)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "minimal.schedule.json"), minimal); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Seed %d\n\n", s.Seed)
	fmt.Fprintf(&b, "- Reproduction rate: %d/%d replays\n", hits, total)
	fmt.Fprintf(&b, "- Original schedule: %d events, %d jobs, %d ms per job\n", len(s.Events), s.Jobs, s.JobMs)
	fmt.Fprintf(&b, "- Minimal schedule: %d events, %d jobs, %d ms per job\n\n", len(minimal.Events), minimal.Jobs, minimal.JobMs)
	b.WriteString("Minimal events:\n\n```\n")
	for _, e := range minimal.Events {
		b.WriteString(e.String() + "\n")
	}
	b.WriteString("```\n\nRoot cause: TODO\n\nFix: TODO\n\nRegression test: TODO\n")
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o600); err != nil {
		return err
	}
	fmt.Printf("shrunk seed %d to %d events, report in %s\n", s.Seed, len(minimal.Events), dir)
	return nil
}
