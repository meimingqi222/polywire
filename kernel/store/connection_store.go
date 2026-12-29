package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CredentialAuthMode specifies how a credential authenticates with an upstream.
type CredentialAuthMode string

const (
	AuthModeBearer CredentialAuthMode = "bearer"
	AuthModeHeader CredentialAuthMode = "header"
)

// CredentialStatus tracks credential availability in the routing state machine.
type CredentialStatus string

const (
	StatusReady          CredentialStatus = "ready"
	StatusCooldown       CredentialStatus = "cooldown"
	StatusAuthError      CredentialStatus = "auth_error"
	StatusQuotaExhausted CredentialStatus = "quota_exhausted"
	StatusDisabled       CredentialStatus = "disabled"
)

// QuotaWindow captures a single standardized rolling/fixed quota window.
type QuotaWindow struct {
	ID          string      `json:"id,omitempty"`
	Used        *float64    `json:"used,omitempty"`
	Remaining   *float64    `json:"remaining,omitempty"`
	Total       *float64    `json:"total,omitempty"`
	Unit        string      `json:"unit,omitempty"`
	SpanMs      *int64      `json:"spanMs,omitempty"`
	ResetsAtMs  *int64      `json:"resetsAtMs,omitempty"`
	ExpiresAtMs *int64      `json:"expiresAtMs,omitempty"`
	Scope       *QuotaScope `json:"scope,omitempty"`
	Aside       bool        `json:"aside,omitempty"`
	Priority    bool        `json:"priority,omitempty"`
	Unlimited   bool        `json:"unlimited,omitempty"`
}

type QuotaScope struct {
	Models []string `json:"models"`
}

// QuotaAllowance is the standardized routing quota contract.
type QuotaAllowance struct {
	State   string        `json:"state"` // "known" | "unknown" | "unsupported" | "unlimited" | "not-included"
	Windows []QuotaWindow `json:"windows"`
	Partial bool          `json:"partial,omitempty"`
}

// QuotaSnapshot mirrors copilot-api v2 QuotaSnapshot JSON shape.
type QuotaSnapshot struct {
	FetchedAt int64           `json:"fetchedAt"`
	Allowance *QuotaAllowance `json:"allowance,omitempty"`
	Unlimited bool            `json:"unlimited"`
	Provider  string          `json:"provider,omitempty"`
	Details   map[string]any  `json:"details,omitempty"`
}

// AccountInfo is the normalized identity/plan metadata of an upstream account.
type AccountInfo struct {
	AccountID   string `json:"accountId,omitempty"`
	Email       string `json:"email,omitempty"`
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	CustomName  string `json:"customName,omitempty"`
	Plan        string `json:"plan,omitempty"`
	Org         string `json:"org,omitempty"`
	Region      string `json:"region,omitempty"`
	Site        string `json:"site,omitempty"`
	AuthKind    string `json:"authKind,omitempty"`
	ExpiresAtMs int64  `json:"expiresAtMs,omitempty"`
	AvatarURL   string `json:"avatarUrl,omitempty"`
	FetchedAt   int64  `json:"fetchedAt,omitempty"`
}

// DeriveAccountInfo builds a best-effort AccountInfo from credential context fields.
// Plugins may override it with a live FetchAccount result.
func DeriveAccountInfo(cred ApiCredential) *AccountInfo {
	ctx := cred.Context
	if ctx == nil {
		return nil
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := ctx[k]; ok {
				if s, ok := v.(string); ok && s != "" {
					return s
				}
			}
		}
		return ""
	}
	acct := &AccountInfo{
		AccountID:   str("accountId", "account_id", "uid", "userId", "user_id", "sub", "oauthAccountId"),
		Email:       str("email", "mail"),
		Username:    str("username", "preferred_username", "login", "phone"),
		DisplayName: str("displayName", "nickname", "name", "userName"),
		Plan:        str("plan", "planType", "plan_type", "tier"),
		Org:         str("org", "organization", "organizationId", "orgId", "enterpriseId"),
		Region:      str("region"),
		Site:        str("site"),
		AuthKind:    str("authKind"),
	}
	if v, ok := ctx["expiresAtMs"].(float64); ok && v > 0 {
		acct.ExpiresAtMs = int64(v)
	} else if v, ok := ctx["expiresAtMs"].(int64); ok && v > 0 {
		acct.ExpiresAtMs = v
	}
	if acct.AccountID == "" && acct.Email == "" && acct.DisplayName == "" && acct.Username == "" && acct.Plan == "" && acct.Site == "" {
		return nil
	}
	return acct
}

// ApiCredential stores one credential attached to a ProviderConnection (v2 schema compatible).
type ApiCredential struct {
	ID                  string             `json:"id"`
	Label               string             `json:"label,omitempty"`
	AuthMode            CredentialAuthMode `json:"authMode"`
	HeaderName          string             `json:"headerName,omitempty"`
	Value               string             `json:"value"`
	Enabled             bool               `json:"enabled"`
	Priority            int                `json:"priority,omitempty"`
	Weight              int                `json:"weight,omitempty"`
	Status              CredentialStatus   `json:"status"`
	CooldownUntil       int64              `json:"cooldownUntil,omitempty"`
	LastRateLimitAt     int64              `json:"lastRateLimitAt,omitempty"`
	LastErrorAt         int64              `json:"lastErrorAt,omitempty"`
	LastError           string             `json:"lastError,omitempty"`
	LastErrorStatus     int                `json:"lastErrorStatus,omitempty"`
	CreatedAt           int64              `json:"createdAt"`
	UpdatedAt           int64              `json:"updatedAt,omitempty"`
	RefresherType       string             `json:"refresherType,omitempty"`
	Context             map[string]any     `json:"context,omitempty"`
	Quota               *QuotaSnapshot     `json:"quota,omitempty"`
	Account             *AccountInfo       `json:"account,omitempty"`
	ExhaustedAt         int64              `json:"exhaustedAt,omitempty"`
	LastRateLimitReason string             `json:"lastRateLimitReason,omitempty"`
}

// IsAvailable reports whether the credential can currently accept traffic at nowMs.
func (c *ApiCredential) IsAvailable(nowMs int64) bool {
	if !c.Enabled {
		return false
	}
	switch c.Status {
	case StatusReady, "":
		return true
	case StatusCooldown, StatusQuotaExhausted, StatusAuthError:
		return c.CooldownUntil > 0 && nowMs >= c.CooldownUntil
	default:
		return false
	}
}

// ModelMapping declares one exposed model on a ProviderConnection.
type ModelMapping struct {
	PublicID       string         `json:"publicId"`
	UpstreamID     string         `json:"upstreamId"`
	Aliases        []string       `json:"aliases,omitempty"`
	HiddenAliases  []string       `json:"hiddenAliases,omitempty"`
	Hidden         bool           `json:"hidden,omitempty"`
	Name           string         `json:"name,omitempty"`
	Vendor         string         `json:"vendor,omitempty"`
	Endpoints      []string       `json:"endpoints"`
	Enabled        bool           `json:"enabled"`
	PickerEnabled  *bool          `json:"pickerEnabled,omitempty"`
	PickerCategory string         `json:"pickerCategory,omitempty"`
	Efforts        []string       `json:"efforts,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// MatchesModel reports whether modelID matches publicId, aliases, or hiddenAliases.
func (m *ModelMapping) MatchesModel(modelID string) bool {
	if !m.Enabled {
		return false
	}
	if m.PublicID == modelID {
		return true
	}
	for _, a := range m.Aliases {
		if a == modelID {
			return true
		}
	}
	for _, ha := range m.HiddenAliases {
		if ha == modelID {
			return true
		}
	}
	return false
}

// ModelDiscoveryConfig mirrors copilot-api v2 discovery configuration.
type ModelDiscoveryConfig struct {
	Enabled    bool     `json:"enabled"`
	Endpoint   string   `json:"endpoint,omitempty"`
	IntervalMs int64    `json:"intervalMs,omitempty"`
	Mode       string   `json:"mode,omitempty"` // "merge" | "replace" | "manual-only"
	Include    []string `json:"include,omitempty"`
	Exclude    []string `json:"exclude,omitempty"`
	FreeOnly   bool     `json:"freeOnly,omitempty"`
}

// ProviderConnection is the single runtime and persistence source of truth.
// Its JSON tags match copilot-api's provider-connections.json v2 schema for zero-friction import.
type ProviderConnection struct {
	ID                      string                `json:"id"`
	OwnerUserID             string                `json:"ownerUserId,omitempty"`
	Name                    string                `json:"name"`
	Protocol                string                `json:"protocol"`
	PluginID                string                `json:"pluginId,omitempty"`
	BaseURL                 string                `json:"baseUrl"`
	Enabled                 bool                  `json:"enabled"`
	Priority                int                   `json:"priority"`
	Weight                  int                   `json:"weight,omitempty"`
	Headers                 map[string]string     `json:"headers,omitempty"`
	ModelDiscovery          *ModelDiscoveryConfig `json:"modelDiscovery,omitempty"`
	Models                  []ModelMapping        `json:"models,omitempty"`
	Credentials             []ApiCredential       `json:"credentials"`
	LastModelDiscoveryAt    int64                 `json:"lastModelDiscoveryAt,omitempty"`
	LastModelDiscoveryError string                `json:"lastModelDiscoveryError,omitempty"`
	CreatedAt               int64                 `json:"createdAt"`
	UpdatedAt               int64                 `json:"updatedAt,omitempty"`
	Metadata                map[string]any        `json:"metadata,omitempty"`
	ProxyURL                string                `json:"proxyUrl,omitempty"`
	ModelPrefix             string                `json:"modelPrefix,omitempty"`
	StripPreviousResponseID bool                  `json:"stripPreviousResponseId,omitempty"`
}

type connectionFileEnvelope struct {
	Version     int                  `json:"version"`
	Connections []ProviderConnection `json:"connections"`
}

// ConnectionStore manages connections in memory with optional atomic JSON file persistence.
type ConnectionStore struct {
	mu          sync.RWMutex
	saveMu      sync.Mutex
	filePath    string
	connections map[string]*ProviderConnection
	order       []string
}

const defaultAuthErrorCooldownMs = 5 * 60 * 1000 // 5 minutes before re-probing an auth_error credential

// WriteFileAtomic writes data to a unique temporary file in path's directory, syncs it,
// sets 0600 permissions, and atomically renames it over path.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// NewConnectionStore constructs a ConnectionStore. Pass empty filePath for in-memory operation.
func NewConnectionStore(filePath string) *ConnectionStore {
	return &ConnectionStore{
		filePath:    filePath,
		connections: make(map[string]*ProviderConnection),
	}
}

// Load reads a v2 provider-connections.json file into memory.
func (s *ConnectionStore) Load() error {
	if s.filePath == "" {
		return nil
	}
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read connections file: %w", err)
	}
	return s.ImportJSON(raw, true)
}

// ImportJSON parses a v2 connection envelope (compatible with copilot-api provider-connections.json)
// and merges or replaces the in-memory store.
func (s *ConnectionStore) ImportJSON(raw []byte, replace bool) error {
	var env connectionFileEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("parse connections json: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if replace {
		s.connections = make(map[string]*ProviderConnection, len(env.Connections))
		s.order = nil
	}
	for i := range env.Connections {
		conn := env.Connections[i]
		if conn.Weight <= 0 {
			conn.Weight = 1
		}
		cp := cloneConnection(&conn)
		if _, exists := s.connections[cp.ID]; !exists {
			s.order = append(s.order, cp.ID)
		}
		s.connections[cp.ID] = cp
	}
	return nil
}

// Save atomically persists all connections to disk in v2 schema format.
func (s *ConnectionStore) Save() error {
	if s.filePath == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	conns := s.List()
	env := connectionFileEnvelope{
		Version:     2,
		Connections: conns,
	}
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.filePath, append(raw, '\n'))
}

// List returns deep copies of all connections in insertion order.
func (s *ConnectionStore) List() []ProviderConnection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ProviderConnection, 0, len(s.order))
	for _, id := range s.order {
		if c, ok := s.connections[id]; ok {
			out = append(out, *cloneConnection(c))
		}
	}
	return out
}

// Get returns a deep copy of connection id.
func (s *ConnectionStore) Get(id string) (*ProviderConnection, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.connections[id]
	if !ok {
		return nil, false
	}
	return cloneConnection(c), true
}

// Upsert inserts or replaces a connection.
func (s *ConnectionStore) Upsert(conn ProviderConnection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn.CreatedAt == 0 {
		conn.CreatedAt = time.Now().UnixMilli()
	}
	conn.UpdatedAt = time.Now().UnixMilli()
	if conn.Weight <= 0 {
		conn.Weight = 1
	}
	if _, exists := s.connections[conn.ID]; !exists {
		s.order = append(s.order, conn.ID)
	}
	s.connections[conn.ID] = cloneConnection(&conn)
}

// Delete removes a connection by ID.
func (s *ConnectionStore) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.connections[id]; !ok {
		return false
	}
	delete(s.connections, id)
	for i, oid := range s.order {
		if oid == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	return true
}

// MarkCredentialCooldown places a credential into cooldown until untilMs, recording the
// upstream HTTP status and a human-readable reason so later no-route diagnostics can
// surface why the credential is unavailable.
func (s *ConnectionStore) MarkCredentialCooldown(connID, credID string, untilMs int64, status int, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return
	}
	now := time.Now().UnixMilli()
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			c.Credentials[i].Status = StatusCooldown
			c.Credentials[i].CooldownUntil = untilMs
			c.Credentials[i].LastErrorAt = now
			c.Credentials[i].LastError = reason
			c.Credentials[i].LastErrorStatus = status
			if status == 429 {
				c.Credentials[i].LastRateLimitAt = now
				c.Credentials[i].LastRateLimitReason = reason
			}
			return
		}
	}
}

// CredentialAuthPatch is a concurrency-safe delta applied atomically onto one ApiCredential.
type CredentialAuthPatch struct {
	CredentialValue *string           `json:"credentialValue,omitempty"`
	ContextPatch    map[string]any    `json:"contextPatch,omitempty"`
	ExpiresAtMs     *int64            `json:"expiresAtMs,omitempty"`
	Status          *CredentialStatus `json:"status,omitempty"`
}

// ApplyAuthPatch atomically applies a credential refresh delta without clobbering concurrent
// updates to connection models, quota snapshots, or sibling credentials.
func (s *ConnectionStore) ApplyAuthPatch(connID, credID string, patch *CredentialAuthPatch) (*ApiCredential, bool) {
	if patch == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return nil, false
	}
	now := time.Now().UnixMilli()
	for i := range c.Credentials {
		if c.Credentials[i].ID != credID {
			continue
		}
		cred := &c.Credentials[i]
		if patch.CredentialValue != nil {
			cred.Value = *patch.CredentialValue
		}
		if len(patch.ContextPatch) > 0 || patch.ExpiresAtMs != nil {
			if cred.Context == nil {
				cred.Context = make(map[string]any)
			}
			for k, v := range patch.ContextPatch {
				if v == nil {
					delete(cred.Context, k)
				} else {
					cred.Context[k] = v
				}
			}
			if patch.ExpiresAtMs != nil {
				cred.Context["expiresAtMs"] = *patch.ExpiresAtMs
			}
		}
		if patch.Status != nil {
			cred.Status = *patch.Status
			if *patch.Status == StatusReady {
				cred.CooldownUntil = 0
				cred.LastError = ""
				cred.LastErrorStatus = 0
			}
		}
		cred.UpdatedAt = now
		c.UpdatedAt = now
		cp := cloneCredential(cred)
		return &cp, true
	}
	return nil, false
}

// MarkCredentialAuthError marks a credential as auth_error with a diagnostic reason and
// a backoff cooldown window so transient auth/refresh failures can self-heal on later probes.
func (s *ConnectionStore) MarkCredentialAuthError(connID, credID string, status int, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return
	}
	now := time.Now().UnixMilli()
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			c.Credentials[i].Status = StatusAuthError
			c.Credentials[i].CooldownUntil = now + defaultAuthErrorCooldownMs
			c.Credentials[i].LastErrorAt = now
			c.Credentials[i].LastError = reason
			c.Credentials[i].LastErrorStatus = status
			c.Credentials[i].UpdatedAt = now
			return
		}
	}
}

// UpdateCredentialScheduling atomically updates credential-level priority/weight.
func (s *ConnectionStore) UpdateCredentialScheduling(connID, credID string, priority, weight *int) (*ApiCredential, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return nil, false
	}
	for i := range c.Credentials {
		if c.Credentials[i].ID != credID {
			continue
		}
		if priority != nil {
			c.Credentials[i].Priority = *priority
		}
		if weight != nil && *weight > 0 {
			c.Credentials[i].Weight = *weight
		}
		now := time.Now().UnixMilli()
		c.Credentials[i].UpdatedAt = now
		c.UpdatedAt = now
		cp := cloneCredential(&c.Credentials[i])
		return &cp, true
	}
	return nil, false
}

// UpdateCredentialQuota atomically replaces a credential's quota snapshot.
func (s *ConnectionStore) UpdateCredentialQuota(connID, credID string, snap *QuotaSnapshot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return false
	}
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			c.Credentials[i].Quota = snap
			c.Credentials[i].UpdatedAt = time.Now().UnixMilli()
			return true
		}
	}
	return false
}

// UpdateCredentialAccount atomically updates one credential's cached account identity.
func (s *ConnectionStore) UpdateCredentialAccount(connID, credID string, acct *AccountInfo) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return false
	}
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			c.Credentials[i].Account = acct
			c.Credentials[i].UpdatedAt = time.Now().UnixMilli()
			return true
		}
	}
	return false
}

// UpdateCredentialAccountName sets a user-defined account display name that overrides provider metadata.
func (s *ConnectionStore) UpdateCredentialAccountName(connID, credID, customName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return false
	}
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			if c.Credentials[i].Account == nil {
				if derived := DeriveAccountInfo(c.Credentials[i]); derived != nil {
					c.Credentials[i].Account = derived
				} else {
					c.Credentials[i].Account = &AccountInfo{}
				}
			}
			c.Credentials[i].Account.CustomName = customName
			c.Credentials[i].UpdatedAt = time.Now().UnixMilli()
			return true
		}
	}
	return false
}

// PreserveCustomAccountName copies a user-defined custom name from prev into next.
func PreserveCustomAccountName(prev, next *AccountInfo) {
	if next != nil && prev != nil && prev.CustomName != "" {
		next.CustomName = prev.CustomName
	}
}

// UpdateConnectionModels atomically updates a connection's discovered/configured models.
func (s *ConnectionStore) UpdateConnectionModels(connID string, models []ModelMapping, discErr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return false
	}
	now := time.Now().UnixMilli()
	if models != nil {
		c.Models = models
	}
	c.LastModelDiscoveryAt = now
	c.LastModelDiscoveryError = discErr
	c.UpdatedAt = now
	return true
}

func cloneCredential(c *ApiCredential) ApiCredential {
	if c == nil {
		return ApiCredential{}
	}
	cp := *c
	cp.Context = cloneMapAny(c.Context)
	cp.Quota = cloneQuotaSnapshot(c.Quota)
	cp.Account = cloneAccountInfo(c.Account)
	return cp
}

// MarkCredentialReady clears cooldown/error state on a healthy credential.
func (s *ConnectionStore) MarkCredentialReady(connID, credID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connections[connID]
	if !ok {
		return
	}
	for i := range c.Credentials {
		if c.Credentials[i].ID == credID {
			switch c.Credentials[i].Status {
			case StatusCooldown, StatusAuthError, StatusQuotaExhausted:
				c.Credentials[i].Status = StatusReady
				c.Credentials[i].CooldownUntil = 0
				c.Credentials[i].LastError = ""
				c.Credentials[i].LastErrorStatus = 0
			}
			return
		}
	}
}

func cloneConnection(c *ProviderConnection) *ProviderConnection {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Headers != nil {
		cp.Headers = make(map[string]string, len(c.Headers))
		for k, v := range c.Headers {
			cp.Headers[k] = v
		}
	}
	if c.ModelDiscovery != nil {
		md := *c.ModelDiscovery
		if c.ModelDiscovery.Include != nil {
			md.Include = append([]string(nil), c.ModelDiscovery.Include...)
		}
		if c.ModelDiscovery.Exclude != nil {
			md.Exclude = append([]string(nil), c.ModelDiscovery.Exclude...)
		}
		cp.ModelDiscovery = &md
	}
	if c.Models != nil {
		cp.Models = make([]ModelMapping, len(c.Models))
		for i := range c.Models {
			cp.Models[i] = cloneModelMapping(c.Models[i])
		}
	}
	if c.Credentials != nil {
		cp.Credentials = make([]ApiCredential, len(c.Credentials))
		for i := range c.Credentials {
			cp.Credentials[i] = cloneCredential(&c.Credentials[i])
		}
	}
	cp.Metadata = cloneMapAny(c.Metadata)
	return &cp
}

func cloneModelMapping(m ModelMapping) ModelMapping {
	cp := m
	if m.Aliases != nil {
		cp.Aliases = append([]string(nil), m.Aliases...)
	}
	if m.HiddenAliases != nil {
		cp.HiddenAliases = append([]string(nil), m.HiddenAliases...)
	}
	if m.Endpoints != nil {
		cp.Endpoints = append([]string(nil), m.Endpoints...)
	}
	if m.PickerEnabled != nil {
		v := *m.PickerEnabled
		cp.PickerEnabled = &v
	}
	if m.Efforts != nil {
		cp.Efforts = append([]string(nil), m.Efforts...)
	}
	cp.Metadata = cloneMapAny(m.Metadata)
	return cp
}

func cloneAccountInfo(a *AccountInfo) *AccountInfo {
	if a == nil {
		return nil
	}
	cp := *a
	return &cp
}

func cloneQuotaSnapshot(q *QuotaSnapshot) *QuotaSnapshot {
	if q == nil {
		return nil
	}
	cp := *q
	if q.Allowance != nil {
		al := *q.Allowance
		if q.Allowance.Windows != nil {
			al.Windows = make([]QuotaWindow, len(q.Allowance.Windows))
			for i, w := range q.Allowance.Windows {
				wc := w
				if w.Used != nil {
					v := *w.Used
					wc.Used = &v
				}
				if w.Remaining != nil {
					v := *w.Remaining
					wc.Remaining = &v
				}
				if w.Total != nil {
					v := *w.Total
					wc.Total = &v
				}
				if w.SpanMs != nil {
					v := *w.SpanMs
					wc.SpanMs = &v
				}
				if w.ResetsAtMs != nil {
					v := *w.ResetsAtMs
					wc.ResetsAtMs = &v
				}
				if w.ExpiresAtMs != nil {
					v := *w.ExpiresAtMs
					wc.ExpiresAtMs = &v
				}
				if w.Scope != nil {
					sc := QuotaScope{Models: append([]string(nil), w.Scope.Models...)}
					wc.Scope = &sc
				}
				al.Windows[i] = wc
			}
		}
		cp.Allowance = &al
	}
	cp.Details = cloneMapAny(q.Details)
	return &cp
}

func cloneMapAny(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMapAny(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneAny(item)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

// RedactForPublic strips credential secrets and internal context before returning to Control APIs.
func RedactForPublic(c ProviderConnection) ProviderConnection {
	cp := *cloneConnection(&c)
	for i := range cp.Credentials {
		if cp.Credentials[i].Value != "" {
			cp.Credentials[i].Value = "***"
		}
		cp.Credentials[i].Context = nil
	}
	return cp
}

// DataDir returns the directory holding the connection store file.
func (s *ConnectionStore) DataDir() string {
	if s == nil || s.filePath == "" {
		return ""
	}
	return filepath.Dir(s.filePath)
}
