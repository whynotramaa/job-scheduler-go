package scheduler

import "sync"

// Hub wakes long-polling Claim calls. Signals are coalesced per waiter.
type Hub struct {
	mu      sync.Mutex
	waiters map[string]map[*Waiter]struct{}
	done    chan struct{}
	once    sync.Once
}

type Waiter struct {
	C      chan struct{}
	hub    *Hub
	queues []string
}

func NewHub() *Hub {
	return &Hub{waiters: map[string]map[*Waiter]struct{}{}, done: make(chan struct{})}
}

func (h *Hub) Subscribe(queues []string) *Waiter {
	w := &Waiter{C: make(chan struct{}, 1), hub: h, queues: queues}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, q := range queues {
		set := h.waiters[q]
		if set == nil {
			set = map[*Waiter]struct{}{}
			h.waiters[q] = set
		}
		set[w] = struct{}{}
	}
	return w
}

func (w *Waiter) Close() {
	h := w.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, q := range w.queues {
		if set := h.waiters[q]; set != nil {
			delete(set, w)
			if len(set) == 0 {
				delete(h.waiters, q)
			}
		}
	}
}

func (h *Hub) Notify(queue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for w := range h.waiters[queue] {
		w.signal()
	}
}

// Queues returns the queues that currently have at least one waiter.
func (h *Hub) Queues() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.waiters))
	for q := range h.waiters {
		out = append(out, q)
	}
	return out
}

func (h *Hub) NotifyAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.waiters {
		for w := range set {
			w.signal()
		}
	}
}

func (w *Waiter) signal() {
	select {
	case w.C <- struct{}{}:
	default:
	}
}

// Close makes every current and future wait return immediately.
func (h *Hub) Close() { h.once.Do(func() { close(h.done) }) }

func (h *Hub) Done() <-chan struct{} { return h.done }
