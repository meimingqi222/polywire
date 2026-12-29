package replay

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// Store is the pluggable backing store for cross-turn protocol bridges
// (Responses tool reasoning replay, Gemini signature replay, stateless transcripts).
// Gateways may use MemoryStore (default) or plug in a distributed store such as Redis.
type Store interface {
	Get(ctx context.Context, namespace, key string) ([]byte, bool)
	Set(ctx context.Context, namespace, key string, val []byte, ttl time.Duration)
	Delete(ctx context.Context, namespace, key string)
}

type storeEntry struct {
	fullKey   string
	value     []byte
	bytes     int
	expiresAt time.Time
}

// MemoryStore is a thread-safe, byte-budgeted in-memory LRU Store.
type MemoryStore struct {
	mu            sync.Mutex
	maxEntries    int
	maxBytes      int
	retainedBytes int
	order         *list.List
	items         map[string]*list.Element
}

// NewMemoryStore creates a bounded in-memory Store.
// Non-positive limits fall back to safe defaults (2048 entries, 8 MiB).
func NewMemoryStore(maxEntries, maxBytes int) *MemoryStore {
	if maxEntries <= 0 {
		maxEntries = 2048
	}
	if maxBytes <= 0 {
		maxBytes = 8 * 1024 * 1024
	}
	return &MemoryStore{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		order:      list.New(),
		items:      make(map[string]*list.Element),
	}
}

func (s *MemoryStore) Get(_ context.Context, namespace, key string) ([]byte, bool) {
	fullKey := namespace + "\x00" + key
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.items[fullKey]
	if !ok {
		return nil, false
	}
	entry := elem.Value.(*storeEntry)
	if !entry.expiresAt.IsZero() && time.Now().After(entry.expiresAt) {
		s.removeLocked(elem)
		return nil, false
	}
	s.order.MoveToBack(elem)
	cp := make([]byte, len(entry.value))
	copy(cp, entry.value)
	return cp, true
}

func (s *MemoryStore) Set(_ context.Context, namespace, key string, val []byte, ttl time.Duration) {
	fullKey := namespace + "\x00" + key
	size := len(fullKey) + len(val) + 64
	if size > s.maxBytes {
		return
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.items[fullKey]; ok {
		s.removeLocked(existing)
	}
	elem := s.order.PushBack(&storeEntry{
		fullKey:   fullKey,
		value:     cp,
		bytes:     size,
		expiresAt: exp,
	})
	s.items[fullKey] = elem
	s.retainedBytes += size
	for len(s.items) > s.maxEntries || s.retainedBytes > s.maxBytes {
		front := s.order.Front()
		if front == nil {
			break
		}
		s.removeLocked(front)
	}
}

func (s *MemoryStore) Delete(_ context.Context, namespace, key string) {
	fullKey := namespace + "\x00" + key
	s.mu.Lock()
	defer s.mu.Unlock()
	if elem, ok := s.items[fullKey]; ok {
		s.removeLocked(elem)
	}
}

// RetainedBytes reports the approximate memory currently held by cached entries.
func (s *MemoryStore) RetainedBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retainedBytes
}

func (s *MemoryStore) removeLocked(elem *list.Element) {
	entry := elem.Value.(*storeEntry)
	s.order.Remove(elem)
	delete(s.items, entry.fullKey)
	s.retainedBytes -= entry.bytes
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}
