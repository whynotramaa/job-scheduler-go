package clock

import (
	"math/rand/v2"
	"sync"
	"time"
)

// Clock supplies the SQL time override. Production returns nil, so the database clock wins
// and worker clock skew cannot matter. Tests return a virtual instant.
type Clock interface {
	SQLNow() *time.Time
}

// Rand yields fractions in [0, 1) for backoff jitter.
type Rand interface {
	Float64() float64
}

type DB struct{}

func (DB) SQLNow() *time.Time { return nil }

type Virtual struct {
	mu  sync.Mutex
	now time.Time
}

func NewVirtual(start time.Time) *Virtual {
	return &Virtual{now: start.UTC().Truncate(time.Microsecond)}
}

func (v *Virtual) SQLNow() *time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	t := v.now
	return &t
}

func (v *Virtual) Advance(d time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.now = v.now.Add(d).Truncate(time.Microsecond)
}

type LockedRand struct {
	mu sync.Mutex
	r  *rand.Rand
}

func NewRand(seed uint64) *LockedRand {
	return &LockedRand{r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))} // #nosec G404 -- jitter and seeded tests
}

func (l *LockedRand) Float64() float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r.Float64()
}
