package invariants

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/whynotramaa/jobsched/internal/store"
)

type Violation = store.Violation

type Store interface {
	CheckInvariants(ctx context.Context) ([]store.Violation, error)
	NonTerminal(ctx context.Context) ([]store.Violation, error)
	AttemptOutcomes(ctx context.Context) (map[store.JobRef]string, error)
}

// Database checks I2, I3, I4, I6, I7 and I8. I4/I5/I6 are also enforced by CHECKs and triggers.
func Database(ctx context.Context, s Store) ([]Violation, error) {
	return s.CheckInvariants(ctx)
}

// Terminal checks I1: every job is in a terminal state.
func Terminal(ctx context.Context, s Store) ([]Violation, error) {
	return s.NonTerminal(ctx)
}

type SettleLine struct {
	JobID    int64  `json:"job_id"`
	Fence    int64  `json:"fence"`
	Outcome  string `json:"outcome"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
	Replayed bool   `json:"replayed"`
}

func ReadSettleLog(r io.Reader) ([]SettleLine, error) {
	var out []SettleLine
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var l SettleLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			continue // a worker killed mid-write leaves a torn last line
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// SettleResponses checks I9: no STALE_FENCE was answered for an attempt whose recorded outcome is the one sent.
func SettleResponses(ctx context.Context, s Store, lines []SettleLine) ([]Violation, error) {
	outcomes, err := s.AttemptOutcomes(ctx)
	if err != nil {
		return nil, err
	}
	var out []Violation
	for _, l := range lines {
		if l.Reason != "STALE_FENCE" {
			continue
		}
		if outcomes[store.JobRef{ID: l.JobID, Fence: l.Fence}] == l.Outcome {
			out = append(out, Violation{
				Invariant: "I9", JobID: l.JobID,
				Detail: fmt.Sprintf("STALE_FENCE for fence %d although outcome %s was recorded", l.Fence, l.Outcome),
			})
		}
	}
	return out, nil
}

// Metrics checks I10 by scraping sched_invariant_violations_total from each /metrics URL.
func Metrics(ctx context.Context, urls []string) ([]Violation, error) {
	var out []Violation
	client := &http.Client{Timeout: 5 * time.Second}
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("scrape %s: %w", u, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(body), "\n") {
			if !strings.HasPrefix(line, "sched_invariant_violations_total ") {
				continue
			}
			v, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "sched_invariant_violations_total")), 64)
			if v != 0 {
				out = append(out, Violation{Invariant: "I10", Detail: fmt.Sprintf("%s reports %v violations", u, v)})
			}
		}
	}
	return out, nil
}
