package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"time"
)

const (
	KindKillWorker    = "kill_worker"
	KindKillScheduler = "kill_scheduler"
	KindFreezeWorker  = "freeze_worker"
	KindRestartPG     = "restart_pg"
	KindPausePG       = "pause_pg"
	KindDropRequest   = "rule_drop_request"
	KindDropResponse  = "rule_drop_response"
	KindDelay         = "rule_delay"
)

var timedKinds = []string{KindKillWorker, KindKillScheduler, KindFreezeWorker, KindRestartPG, KindPausePG}

// Event is one fault. Rule events have no time: they configure interceptors at process start.
type Event struct {
	Kind   string        `json:"kind"`
	At     time.Duration `json:"at,omitempty"`
	Target int           `json:"target,omitempty"`
	For    time.Duration `json:"for,omitempty"`
	Rate   float64       `json:"rate,omitempty"`
}

type Schedule struct {
	Seed     uint64        `json:"seed"`
	Jobs     int           `json:"jobs"`
	JobMs    int           `json:"job_ms"`
	Workers  int           `json:"workers"`
	Duration time.Duration `json:"duration"`
	Lease    time.Duration `json:"lease"`
	Events   []Event       `json:"events"`
}

func (e Event) String() string {
	if e.At == 0 && e.For == 0 && e.Rate > 0 {
		return fmt.Sprintf("%s rate=%.2f", e.Kind, e.Rate)
	}
	return fmt.Sprintf("t=%v %s target=%d for=%v", e.At.Round(time.Millisecond), e.Kind, e.Target, e.For.Round(time.Millisecond))
}

// Generate is a pure function of its arguments. With cover set, every fault type appears at least once.
func Generate(seed uint64, duration time.Duration, workers, jobs int, cover bool) Schedule {
	r := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+1)) // #nosec G404 -- seeded fault schedule
	lease := 2 * time.Second
	s := Schedule{Seed: seed, Jobs: jobs, JobMs: 300 + r.IntN(900), Workers: workers, Duration: duration, Lease: lease}

	rules := []string{KindDropRequest, KindDropResponse, KindDelay}
	for _, k := range rules {
		if cover || r.IntN(2) == 0 {
			s.Events = append(s.Events, Event{Kind: k, Rate: 0.02 + 0.08*r.Float64()})
		}
	}
	kinds := slices.Clone(timedKinds)
	n := 4 + r.IntN(6)
	if cover {
		n = max(n, len(kinds))
	}
	for i := range n {
		var k string
		if cover && i < len(kinds) {
			k = kinds[i]
		} else {
			k = kinds[r.IntN(len(kinds))]
		}
		ev := Event{Kind: k, At: time.Duration(r.Int64N(int64(duration * 8 / 10)))}
		switch k {
		case KindKillWorker:
			ev.Target = r.IntN(workers)
		case KindFreezeWorker:
			ev.Target = r.IntN(workers)
			ev.For = lease + time.Duration(r.Int64N(int64(2*lease)))
		case KindKillScheduler:
			ev.Target = r.IntN(2)
		case KindPausePG:
			ev.For = time.Duration(500+r.IntN(2500)) * time.Millisecond
		}
		s.Events = append(s.Events, ev)
	}
	slices.SortStableFunc(s.Events, func(a, b Event) int { return int(a.At - b.At) })
	return s
}

func (s Schedule) rate(kind string) float64 {
	for _, e := range s.Events {
		if e.Kind == kind {
			return e.Rate
		}
	}
	return 0
}

func (s Schedule) timed() []Event {
	var out []Event
	for _, e := range s.Events {
		if slices.Contains(timedKinds, e.Kind) {
			out = append(out, e)
		}
	}
	return out
}

func loadSchedule(path string) (Schedule, error) {
	b, err := os.ReadFile(path) // #nosec G304 G703 -- operator-supplied path
	if err != nil {
		return Schedule{}, err
	}
	var s Schedule
	return s, json.Unmarshal(b, &s)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600) // #nosec G703 -- harness output directory
}
