package resilience

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrQueueFull is returned when all candidate credential lanes are saturated and the FIFO queue is full.
	ErrQueueFull = errors.New("concurrency queue full")
	// ErrQueueTimeout is returned when a queued request exceeds the configured wait timeout.
	ErrQueueTimeout = errors.New("concurrency queue wait timeout")
)

// QueueConfig controls per-credential concurrency limits and the shared bounded FIFO wait queue.
type QueueConfig struct {
	MaxConcurrentPerCred int           `json:"maxConcurrentPerCred"` // <=0 disables per-cred cap (unlimited)
	MaxQueueSize         int           `json:"maxQueueSize"`         // default 100
	QueueTimeout         time.Duration `json:"queueTimeout"`         // default 30s
}

// QueueStats exposes live metrics for observability and the Control Plane.
type QueueStats struct {
	ActiveTotal          int   `json:"activeTotal"`
	ActiveLanes          int   `json:"activeLanes"`
	Waiting              int   `json:"waiting"`
	MaxConcurrentPerCred int   `json:"maxConcurrentPerCred"`
	MaxQueueSize         int   `json:"maxQueueSize"`
	QueueTimeoutMs       int64 `json:"queueTimeoutMs"`
	TotalAcquired        int64 `json:"totalAcquired"`
	TotalQueued          int64 `json:"totalQueued"`
	TotalRejectedFull    int64 `json:"totalRejectedFull"`
	TotalTimeouts        int64 `json:"totalTimeouts"`
	TotalCanceled        int64 `json:"totalCanceled"`
}

type waiter struct {
	wanted map[string]struct{}
	ch     chan string // buffered size 1; receives granted credKey
	done   bool        // guarded by q.mu
}

// ConcurrencyQueue enforces per-credential concurrency slots with a shared bounded FIFO wait queue.
// Key guarantees:
//   - Saturated lane skip: callers pass ranked candidate keys; the first unsaturated key wins immediately.
//   - Direct slot handoff: release() hands the freed slot directly to the oldest matching waiter (strict FIFO, no thundering herd).
//   - Zero-penalty cancel: client disconnect / timeout removes the waiter cleanly without touching upstream cooldowns.
type ConcurrencyQueue struct {
	mu      sync.Mutex
	cfg     QueueConfig
	active  map[string]int
	waiters []*waiter

	totalAcquired     int64
	totalQueued       int64
	totalRejectedFull int64
	totalTimeouts     int64
	totalCanceled     int64
}

func NewConcurrencyQueue(cfg QueueConfig) *ConcurrencyQueue {
	cfg = normalizeConfig(cfg)
	return &ConcurrencyQueue{
		cfg:    cfg,
		active: make(map[string]int),
	}
}

func normalizeConfig(cfg QueueConfig) QueueConfig {
	if cfg.MaxQueueSize <= 0 {
		cfg.MaxQueueSize = 100
	}
	if cfg.QueueTimeout <= 0 {
		cfg.QueueTimeout = 30 * time.Second
	}
	return cfg
}

// UpdateConfig hot-reloads queue parameters without dropping active slots or waiters.
func (q *ConcurrencyQueue) UpdateConfig(cfg QueueConfig) {
	cfg = normalizeConfig(cfg)
	q.mu.Lock()
	q.cfg = cfg
	q.mu.Unlock()
}

// Stats returns a snapshot of current concurrency and queue counters.
func (q *ConcurrencyQueue) Stats() QueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	activeTotal := 0
	for _, n := range q.active {
		activeTotal += n
	}
	return QueueStats{
		ActiveTotal:          activeTotal,
		ActiveLanes:          len(q.active),
		Waiting:              len(q.waiters),
		MaxConcurrentPerCred: q.cfg.MaxConcurrentPerCred,
		MaxQueueSize:         q.cfg.MaxQueueSize,
		QueueTimeoutMs:       q.cfg.QueueTimeout.Milliseconds(),
		TotalAcquired:        q.totalAcquired,
		TotalQueued:          q.totalQueued,
		TotalRejectedFull:    q.totalRejectedFull,
		TotalTimeouts:        q.totalTimeouts,
		TotalCanceled:        q.totalCanceled,
	}
}

// TryAcquire attempts to grab a concurrency slot for a single credential key without waiting.
func (q *ConcurrencyQueue) TryAcquire(credKey string) (func(), bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cfg.MaxConcurrentPerCred <= 0 {
		q.totalAcquired++
		return func() {}, true
	}
	if q.active[credKey] >= q.cfg.MaxConcurrentPerCred {
		return nil, false
	}
	q.active[credKey]++
	q.totalAcquired++
	return q.makeRelease(credKey), true
}

// AcquireAny acquires a slot on the first unsaturated key in candidateKeys (preserving ranked order).
// If every candidate key is currently saturated, it waits in FIFO order for any of candidateKeys
// to free a slot, bounded by MaxQueueSize, QueueTimeout, and ctx cancellation.
func (q *ConcurrencyQueue) AcquireAny(ctx context.Context, candidateKeys []string) (string, func(), error) {
	if len(candidateKeys) == 0 {
		return "", nil, errors.New("no candidate keys")
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	q.mu.Lock()
	if q.cfg.MaxConcurrentPerCred <= 0 {
		q.totalAcquired++
		q.mu.Unlock()
		return candidateKeys[0], func() {}, nil
	}

	// Fast pass: pick first unsaturated candidate in priority order (saturated lane skip).
	for _, k := range candidateKeys {
		if q.active[k] < q.cfg.MaxConcurrentPerCred {
			q.active[k]++
			q.totalAcquired++
			rel := q.makeRelease(k)
			q.mu.Unlock()
			return k, rel, nil
		}
	}

	// All candidates saturated: check bounded queue capacity.
	if len(q.waiters) >= q.cfg.MaxQueueSize {
		q.totalRejectedFull++
		q.mu.Unlock()
		return "", nil, ErrQueueFull
	}

	wanted := make(map[string]struct{}, len(candidateKeys))
	for _, k := range candidateKeys {
		wanted[k] = struct{}{}
	}
	w := &waiter{
		wanted: wanted,
		ch:     make(chan string, 1),
	}
	q.waiters = append(q.waiters, w)
	q.totalQueued++
	timeout := q.cfg.QueueTimeout
	q.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case grantedKey := <-w.ch:
		return grantedKey, q.makeRelease(grantedKey), nil
	case <-ctx.Done():
		return q.cancelWaiter(w, ctx.Err(), false)
	case <-timer.C:
		return q.cancelWaiter(w, ErrQueueTimeout, true)
	}
}

func (q *ConcurrencyQueue) cancelWaiter(w *waiter, cause error, isTimeout bool) (string, func(), error) {
	q.mu.Lock()
	if w.done {
		// A release() already handed a slot to w right as ctx/timer fired!
		// Drain the slot and immediately hand it off so no slot ever leaks.
		if q.totalAcquired > 0 {
			q.totalAcquired--
		}
		q.mu.Unlock()
		select {
		case grantedKey := <-w.ch:
			q.releaseSlot(grantedKey)
		default:
		}
		q.mu.Lock()
		if isTimeout {
			q.totalTimeouts++
		} else {
			q.totalCanceled++
		}
		q.mu.Unlock()
		return "", nil, cause
	}
	w.done = true
	q.removeWaiterLocked(w)
	if isTimeout {
		q.totalTimeouts++
	} else {
		q.totalCanceled++
	}
	q.mu.Unlock()
	return "", nil, cause
}

func (q *ConcurrencyQueue) removeWaiterLocked(target *waiter) {
	for i, w := range q.waiters {
		if w == target {
			q.waiters = append(q.waiters[:i], q.waiters[i+1:]...)
			return
		}
	}
}

func (q *ConcurrencyQueue) makeRelease(credKey string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.releaseSlot(credKey)
		})
	}
}

func (q *ConcurrencyQueue) releaseSlot(credKey string) {
	q.mu.Lock()
	defer q.mu.Unlock()

	// Hand slot directly to the oldest FIFO waiter interested in credKey (preserving active count).
	for i, w := range q.waiters {
		if w.done {
			continue
		}
		if _, match := w.wanted[credKey]; match {
			w.done = true
			q.waiters = append(q.waiters[:i], q.waiters[i+1:]...)
			q.totalAcquired++
			w.ch <- credKey
			return
		}
	}

	// No waiter matched; decrement active count cleanly.
	if q.active[credKey] > 1 {
		q.active[credKey]--
	} else {
		delete(q.active, credKey)
	}
}
