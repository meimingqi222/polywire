package routing

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
)

const (
	StrategyQuota      = "quota"
	StrategyRoundRobin = "round-robin"
	StrategyFillFirst  = "fill-first"
	StrategyLeastUsed  = "least-used"

	AffinitySession = "session"
	AffinityTurn    = "turn"
	AffinityAuto    = "auto"
	AffinityOff     = "off"
)

// Settings controls same-priority multi-account selection and prompt-cache affinity.
type Settings struct {
	Strategy             string  `json:"strategy"`
	SessionAffinity      bool    `json:"sessionAffinity"`
	Affinity             string  `json:"affinity"`
	SessionAffinityTtlMs int64   `json:"sessionAffinityTtlMs"`
	QuotaLowShare        float64 `json:"quotaLowShare,omitempty"`
	QuotaSpentShare      float64 `json:"quotaSpentShare,omitempty"`
	UpdatedAt            int64   `json:"updatedAt,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{
		Strategy:             StrategyQuota,
		SessionAffinity:      true,
		Affinity:             AffinitySession,
		SessionAffinityTtlMs: 2 * 60 * 60 * 1000,
		QuotaLowShare:        0.9,
		QuotaSpentShare:      0.98,
	}
}

func NormalizeSettings(s Settings) Settings {
	d := DefaultSettings()
	switch s.Strategy {
	case StrategyQuota, StrategyRoundRobin, StrategyFillFirst, StrategyLeastUsed:
	default:
		s.Strategy = d.Strategy
	}
	switch s.Affinity {
	case AffinitySession, AffinityTurn, AffinityAuto, AffinityOff:
	default:
		s.Affinity = d.Affinity
	}
	if s.SessionAffinityTtlMs <= 0 {
		s.SessionAffinityTtlMs = d.SessionAffinityTtlMs
	}
	if s.QuotaLowShare <= 0 || s.QuotaLowShare >= 1 {
		s.QuotaLowShare = d.QuotaLowShare
	}
	if s.QuotaSpentShare <= 0 || s.QuotaSpentShare > 1 {
		s.QuotaSpentShare = d.QuotaSpentShare
	}
	return s
}

// SettingsStore keeps hot-reloadable routing settings with optional JSON persistence.
type SettingsStore struct {
	mu       sync.RWMutex
	saveMu   sync.Mutex
	filePath string
	cfg      Settings
}

func NewSettingsStore(filePath string) *SettingsStore {
	return &SettingsStore{filePath: filePath, cfg: DefaultSettings()}
}

func (s *SettingsStore) Load() error {
	if s == nil || s.filePath == "" {
		return nil
	}
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var cfg Settings
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = NormalizeSettings(cfg)
	s.mu.Unlock()
	return nil
}

func (s *SettingsStore) Save() error {
	if s == nil || s.filePath == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	raw, err := json.MarshalIndent(s.Config(), "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(s.filePath, append(raw, '\n'))
}

func (s *SettingsStore) Config() Settings {
	if s == nil {
		return DefaultSettings()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *SettingsStore) Update(patch Settings) Settings {
	s.mu.Lock()
	cfg := NormalizeSettings(patch)
	cfg.UpdatedAt = time.Now().UnixMilli()
	s.cfg = cfg
	s.mu.Unlock()
	return cfg
}
