package routing

import (
	"sort"
	"sync"
	"time"
)

const (
	CacheWorthTokens = 1024
	CacheColdMs      = 5 * 60 * 1000
	MaxEntries       = 10000
)

type AffinityEntry struct {
	AuthKey       string
	Model         string
	SessionKey    string
	LastUsedMs    int64
	ExpiresAtMs   int64
	TurnKey       string
	LastCacheRead int64
	LastAnswerMs  int64
}

type AffinityStore struct {
	mu           sync.Mutex
	entries      map[string]*AffinityEntry
	sessionIndex map[string]map[string]struct{}
}

func NewAffinityStore() *AffinityStore {
	return &AffinityStore{
		entries:      make(map[string]*AffinityEntry),
		sessionIndex: make(map[string]map[string]struct{}),
	}
}

func LaneAuthKey(connID, credID string) string {
	return connID + "::" + credID
}

func SessionCacheKey(sessionID, model, protocol, userID string) string {
	return "sc:" + shortHash(protocol+"\x00"+model+"\x00"+userID+"\x00"+sessionID)
}

func SessionAffinityKey(sessionID, userID string) string {
	return "sa:" + shortHash(userID+"\x00"+sessionID)
}

func nowMs() int64 { return time.Now().UnixMilli() }

func (s *AffinityStore) pruneLocked(now int64) {
	for key, e := range s.entries {
		if e.ExpiresAtMs <= now {
			s.dropLocked(key)
		}
	}
	if len(s.entries) <= MaxEntries {
		return
	}
	type item struct {
		key string
		use int64
	}
	items := make([]item, 0, len(s.entries))
	for key, e := range s.entries {
		items = append(items, item{key, e.LastUsedMs})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].use < items[j].use })
	for len(s.entries) > MaxEntries && len(items) > 0 {
		s.dropLocked(items[0].key)
		items = items[1:]
	}
}

func (s *AffinityStore) dropLocked(key string) {
	e := s.entries[key]
	if e == nil {
		return
	}
	delete(s.entries, key)
	if idx := s.sessionIndex[e.SessionKey]; idx != nil {
		delete(idx, key)
		if len(idx) == 0 {
			delete(s.sessionIndex, e.SessionKey)
		}
	}
}

func (s *AffinityStore) Get(cacheKey, turnKey, mode string, ttlMs int64, refresh bool) *AffinityEntry {
	if s == nil || cacheKey == "" || mode == AffinityOff {
		return nil
	}
	now := nowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	e := s.entries[cacheKey]
	if e == nil {
		return nil
	}
	if mode == AffinityTurn && turnKey != "" && e.TurnKey != "" && e.TurnKey != turnKey {
		s.dropLocked(cacheKey)
		return nil
	}
	if mode == AffinityAuto {
		if e.LastCacheRead < CacheWorthTokens || now-e.LastAnswerMs > CacheColdMs {
			s.dropLocked(cacheKey)
			return nil
		}
	}
	cp := *e
	if refresh {
		e.LastUsedMs = now
		e.ExpiresAtMs = now + ttlMs
		if turnKey != "" {
			e.TurnKey = turnKey
		}
		cp = *e
	}
	return &cp
}

// GetBySession finds a binding across model scopes, used by routing-group affinity.
func (s *AffinityStore) GetBySession(sessionKey, turnKey, mode string) *AffinityEntry {
	if s == nil || sessionKey == "" {
		return nil
	}
	now := nowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	var best *AffinityEntry
	for key := range s.sessionIndex[sessionKey] {
		e := s.entries[key]
		if e != nil && (best == nil || e.LastUsedMs > best.LastUsedMs) {
			best = e
		}
	}
	if best == nil {
		return nil
	}
	if mode == AffinityTurn && turnKey != "" && best.TurnKey != "" && best.TurnKey != turnKey {
		return nil
	}
	if mode == AffinityAuto && (best.LastCacheRead < CacheWorthTokens || now-best.LastAnswerMs > CacheColdMs) {
		return nil
	}
	cp := *best
	return &cp
}

func (s *AffinityStore) Set(cacheKey, sessionKey, authKey, model, turnKey string, ttlMs int64) {
	if s == nil || cacheKey == "" || authKey == "" {
		return
	}
	now := nowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	s.dropLocked(cacheKey)
	e := &AffinityEntry{
		AuthKey:     authKey,
		Model:       shortHash(model),
		SessionKey:  sessionKey,
		LastUsedMs:  now,
		ExpiresAtMs: now + ttlMs,
		TurnKey:     turnKey,
	}
	s.entries[cacheKey] = e
	if sessionKey != "" {
		idx := s.sessionIndex[sessionKey]
		if idx == nil {
			idx = make(map[string]struct{})
			s.sessionIndex[sessionKey] = idx
		}
		idx[cacheKey] = struct{}{}
	}
}

func (s *AffinityStore) InvalidateAuth(authKey string) {
	if s == nil || authKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, e := range s.entries {
		if e.AuthKey == authKey {
			s.dropLocked(key)
		}
	}
}

func (s *AffinityStore) NoteCacheRead(cacheKey, authKey string, tokens int64) {
	if s == nil || cacheKey == "" || authKey == "" || tokens <= 0 {
		return
	}
	now := nowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[cacheKey]
	if e == nil || e.AuthKey != authKey {
		return
	}
	e.LastCacheRead = tokens
	e.LastAnswerMs = now
}

func (s *AffinityStore) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.entries = make(map[string]*AffinityEntry)
	s.sessionIndex = make(map[string]map[string]struct{})
	s.mu.Unlock()
}
