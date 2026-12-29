package observability

import (
	"sync"

	"github.com/meimingqi222/polywire/kernel/store"
)

// LogHub maintains a bounded in-memory ring of recent request logs and fans out live events
// to SSE subscribers without ever blocking the inference data plane.
type LogHub struct {
	mu          sync.RWMutex
	ring        []store.RequestLogEntry
	capacity    int
	subscribers map[chan store.RequestLogEntry]struct{}
}

func NewLogHub(capacity int) *LogHub {
	if capacity <= 0 {
		capacity = 200
	}
	return &LogHub{
		capacity:    capacity,
		ring:        make([]store.RequestLogEntry, 0, capacity),
		subscribers: make(map[chan store.RequestLogEntry]struct{}),
	}
}

// Publish appends entry to the ring buffer and broadcasts it to all live SSE subscribers.
func (h *LogHub) Publish(entry store.RequestLogEntry) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if len(h.ring) >= h.capacity {
		copy(h.ring, h.ring[1:])
		h.ring[len(h.ring)-1] = entry
	} else {
		h.ring = append(h.ring, entry)
	}
	for ch := range h.subscribers {
		select {
		case ch <- entry:
		default:
			// Slow UI subscriber drops frame instead of stalling the data plane.
		}
	}
	h.mu.Unlock()
}

// Recent returns up to limit entries (newest first).
func (h *LogHub) Recent(limit int) []store.RequestLogEntry {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := len(h.ring)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]store.RequestLogEntry, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, h.ring[i])
	}
	return out
}

// Subscribe registers a bounded channel for live SSE streaming and returns an unsubscribe closure.
func (h *LogHub) Subscribe() (<-chan store.RequestLogEntry, func()) {
	ch := make(chan store.RequestLogEntry, 64)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subscribers, ch)
			h.mu.Unlock()
		})
	}
	return ch, unsub
}
