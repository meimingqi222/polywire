package store

import (
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// RoutingGroup maps a virtual model alias (e.g. "smart" or "coding-fast") to an ordered
// fallback chain of concrete model IDs across any configured connections.
type RoutingGroup struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Alias       string   `json:"alias"`
	Models      []string `json:"models"`
	Strategy    string   `json:"strategy,omitempty"` // "priority" (default) | "round-robin"
	Affinity    string   `json:"affinity,omitempty"` // routing group affinity override: session/turn/auto/off/inherit
	Enabled     bool     `json:"enabled"`
	Description string   `json:"description,omitempty"`
	UpdatedAt   int64    `json:"updatedAt,omitempty"`
}

// RoutingGroupStore persists virtual routing groups cleanly as JSON.
type RoutingGroupStore struct {
	mu         sync.RWMutex
	saveMu     sync.Mutex
	filePath   string
	groups     map[string]RoutingGroup
	order      []string
	rrCounters map[string]*atomic.Uint64
}

func NewRoutingGroupStore(filePath string) *RoutingGroupStore {
	return &RoutingGroupStore{
		filePath:   filePath,
		groups:     make(map[string]RoutingGroup),
		rrCounters: make(map[string]*atomic.Uint64),
	}
}

func (s *RoutingGroupStore) Load() error {
	if s.filePath == "" {
		return nil
	}
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var list []RoutingGroup
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.groups = make(map[string]RoutingGroup, len(list))
	s.order = nil
	for _, g := range list {
		if g.ID == "" {
			continue
		}
		s.groups[g.ID] = g
		s.order = append(s.order, g.ID)
		if _, ok := s.rrCounters[g.ID]; !ok {
			s.rrCounters[g.ID] = &atomic.Uint64{}
		}
	}
	return nil
}

func (s *RoutingGroupStore) Save() error {
	if s.filePath == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	list := s.List()
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.filePath, append(raw, '\n'))
}

func (s *RoutingGroupStore) List() []RoutingGroup {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]RoutingGroup, 0, len(s.order))
	for _, id := range s.order {
		if g, ok := s.groups[id]; ok {
			out = append(out, g)
		}
	}
	return out
}

func (s *RoutingGroupStore) Upsert(g RoutingGroup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.Strategy == "" {
		g.Strategy = "priority"
	}
	g.UpdatedAt = time.Now().UnixMilli()
	if _, exists := s.groups[g.ID]; !exists {
		s.order = append(s.order, g.ID)
		if s.rrCounters == nil {
			s.rrCounters = make(map[string]*atomic.Uint64)
		}
		s.rrCounters[g.ID] = &atomic.Uint64{}
	}
	s.groups[g.ID] = g
}

func (s *RoutingGroupStore) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.groups[id]; !ok {
		return false
	}
	delete(s.groups, id)
	delete(s.rrCounters, id)
	for i, oid := range s.order {
		if oid == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	return true
}

// ResolveAlias expands a virtual model alias to its candidate model chain if an enabled group matches.
// When Strategy is "round-robin", the candidate chain rotates on each call while preserving full fallback.
func (s *RoutingGroupStore) ResolveAlias(modelID string) []string {
	_, models, ok := s.ResolveAliasGroup(modelID)
	if !ok {
		return nil
	}
	return models
}

// ResolveAliasGroup returns the matching group alongside its expanded model chain.
func (s *RoutingGroupStore) ResolveAliasGroup(modelID string) (RoutingGroup, []string, bool) {
	if s == nil {
		return RoutingGroup{}, nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, id := range s.order {
		g := s.groups[id]
		if g.Enabled && (g.Alias == modelID || g.ID == modelID) && len(g.Models) > 0 {
			n := len(g.Models)
			cp := make([]string, n)
			if g.Strategy == "round-robin" && n > 1 {
				offset := 0
				if ctr := s.rrCounters[g.ID]; ctr != nil {
					offset = int((ctr.Add(1) - 1) % uint64(n))
				}
				for i := 0; i < n; i++ {
					cp[i] = g.Models[(offset+i)%n]
				}
			} else {
				copy(cp, g.Models)
			}
			return g, cp, true
		}
	}
	return RoutingGroup{}, nil, false
}
