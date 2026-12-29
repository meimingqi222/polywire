package ir

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"
)

// OpaqueOrigin tracks the wire and issuer that produced an opaque signature or sealed reasoning block.
type OpaqueOrigin struct {
	Wire   Wire   `json:"wire"`
	Issuer string `json:"issuer,omitempty"`
}

// ProvenanceStore remembers and recovers opaque signature / sealed reasoning provenance
// across stateless client round trips. Implementations must be safe for concurrent use.
type ProvenanceStore interface {
	RememberSignatureOrigin(signature string, wire Wire, issuer string)
	LookupSignatureOrigin(signature string) (OpaqueOrigin, bool)
	RememberSealedOrigin(sealed *SealedReasoning)
	LookupSealedIssuer(sealed *SealedReasoning) (string, bool)
}

const (
	defaultMaxProvenanceEntries = 4096
	defaultMaxProvenanceBytes   = 8 * 1024 * 1024
)

type provenanceEntry struct {
	key    string
	origin OpaqueOrigin
	bytes  int
}

// MemoryProvenanceStore is a bounded, thread-safe in-memory LRU provenance store.
type MemoryProvenanceStore struct {
	mu            sync.Mutex
	maxEntries    int
	maxBytes      int
	retainedBytes int
	order         *list.List
	items         map[string]*list.Element
}

// NewMemoryProvenanceStore constructs a bounded in-memory provenance store.
// Non-positive limits fall back to safe defaults (4096 entries, 8 MiB).
func NewMemoryProvenanceStore(maxEntries, maxBytes int) *MemoryProvenanceStore {
	if maxEntries <= 0 {
		maxEntries = defaultMaxProvenanceEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxProvenanceBytes
	}
	return &MemoryProvenanceStore{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		order:      list.New(),
		items:      make(map[string]*list.Element),
	}
}

func provenanceHashKey(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + ":" + hex.EncodeToString(sum[:])
}

func canonicalJSON(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return canonicalValue(v)
}

func canonicalValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			b.WriteString(canonicalValue(x[k]))
		}
		b.WriteByte('}')
		return b.String()
	case []any:
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(canonicalValue(item))
		}
		b.WriteByte(']')
		return b.String()
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return "null"
		}
		return string(b)
	}
}

func (s *MemoryProvenanceStore) remember(key string, origin OpaqueOrigin) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.items[key]; ok {
		prev := elem.Value.(*provenanceEntry)
		if prev.origin.Wire != origin.Wire ||
			(prev.origin.Issuer != "" && origin.Issuer != "" && prev.origin.Issuer != origin.Issuer) {
			// Ambiguous attribution across two origins: forget instead of authorizing replay.
			s.removeLocked(elem)
			return
		}
		issuer := origin.Issuer
		if issuer == "" {
			issuer = prev.origin.Issuer
		}
		merged := OpaqueOrigin{Wire: origin.Wire, Issuer: issuer}
		s.removeLocked(elem)
		s.insertLocked(key, merged)
		return
	}
	s.insertLocked(key, origin)
}

func (s *MemoryProvenanceStore) insertLocked(key string, origin OpaqueOrigin) {
	size := len(key) + len(origin.Issuer) + 64
	if size > s.maxBytes {
		return
	}
	elem := s.order.PushBack(&provenanceEntry{
		key:    key,
		origin: origin,
		bytes:  size,
	})
	s.items[key] = elem
	s.retainedBytes += size
	for len(s.items) > s.maxEntries || s.retainedBytes > s.maxBytes {
		front := s.order.Front()
		if front == nil {
			break
		}
		s.removeLocked(front)
	}
}

func (s *MemoryProvenanceStore) removeLocked(elem *list.Element) {
	entry := elem.Value.(*provenanceEntry)
	s.order.Remove(elem)
	delete(s.items, entry.key)
	s.retainedBytes -= entry.bytes
}

func (s *MemoryProvenanceStore) lookup(key string) (OpaqueOrigin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.items[key]
	if !ok {
		return OpaqueOrigin{}, false
	}
	return elem.Value.(*provenanceEntry).origin, true
}

func (s *MemoryProvenanceStore) RememberSignatureOrigin(signature string, wire Wire, issuer string) {
	if signature == "" || issuer == "" {
		return
	}
	s.remember(provenanceHashKey("sig", signature), OpaqueOrigin{Wire: wire, Issuer: issuer})
}

func (s *MemoryProvenanceStore) LookupSignatureOrigin(signature string) (OpaqueOrigin, bool) {
	if signature == "" {
		return OpaqueOrigin{}, false
	}
	return s.lookup(provenanceHashKey("sig", signature))
}

func sealedKey(sealed *SealedReasoning) string {
	return provenanceHashKey("sealed", string(sealed.By)+"\x00"+canonicalJSON(sealed.Payload))
}

func (s *MemoryProvenanceStore) RememberSealedOrigin(sealed *SealedReasoning) {
	if sealed == nil || sealed.Issuer == "" {
		return
	}
	s.remember(sealedKey(sealed), OpaqueOrigin{Wire: sealed.By, Issuer: sealed.Issuer})
}

func (s *MemoryProvenanceStore) LookupSealedIssuer(sealed *SealedReasoning) (string, bool) {
	if sealed == nil {
		return "", false
	}
	origin, ok := s.lookup(sealedKey(sealed))
	if !ok || origin.Issuer == "" {
		return "", false
	}
	return origin.Issuer, true
}

// WithSealedIssuer recovers a sealed block's remembered issuer without mutating the input.
func WithSealedIssuer(store ProvenanceStore, sealed *SealedReasoning) *SealedReasoning {
	if sealed == nil || sealed.Issuer != "" || store == nil {
		return sealed
	}
	issuer, ok := store.LookupSealedIssuer(sealed)
	if !ok {
		return sealed
	}
	cp := *sealed
	cp.Issuer = issuer
	return &cp
}

// SealedReplayable reports whether targetWire and issuer may replay sealed.
func SealedReplayable(sealed *SealedReasoning, targetWire Wire, issuer string) bool {
	if sealed == nil || sealed.By != targetWire {
		return false
	}
	return sealed.Issuer == "" || issuer == "" || sealed.Issuer == issuer
}

// SignatureReplayable reports whether targetWire and issuer may replay sig.
func SignatureReplayable(sig *PartSignature, targetWire Wire, issuer string) bool {
	if sig == nil || sig.By != targetWire {
		return false
	}
	return sig.Issuer == "" || issuer == "" || sig.Issuer == issuer
}
