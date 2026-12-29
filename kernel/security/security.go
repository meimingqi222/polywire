package security

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Role defines access level for API keys and Control Plane callers.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// User represents a multi-tenant API user with an assigned key and role.
type User struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      Role   `json:"role"`
	APIKey    string `json:"apiKey,omitempty"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"createdAt"`
}

// GuardConfig configures client UA/IP access controls.
type GuardConfig struct {
	UAWhitelist []string `json:"uaWhitelist,omitempty"`
	UABlacklist []string `json:"uaBlacklist,omitempty"`
	IPBlacklist []string `json:"ipBlacklist,omitempty"`
}

// Principal identifies the authenticated caller of an HTTP request.
type Principal struct {
	UserID string
	Name   string
	Role   Role
}

// Manager provides dual-mode authentication (Desktop loopback auto-session vs Server API key/RBAC)
// and lightweight Client Guard protection.
type Manager struct {
	mu           sync.RWMutex
	saveMu       sync.Mutex
	mode         string // "server" | "desktop"
	masterAPIKey string
	adminKey     string
	usersPath    string
	users        map[string]User
	guard        GuardConfig
	lanExposed   bool
}

type Config struct {
	Mode         string // "server" | "desktop"
	MasterAPIKey string
	AdminKey     string
	UsersPath    string
	Guard        GuardConfig
}

func NewManager(cfg Config) *Manager {
	if cfg.Mode == "" {
		cfg.Mode = "server"
	}
	if cfg.AdminKey == "" {
		cfg.AdminKey = cfg.MasterAPIKey
	}
	return &Manager{
		mode:         cfg.Mode,
		masterAPIKey: cfg.MasterAPIKey,
		adminKey:     cfg.AdminKey,
		usersPath:    cfg.UsersPath,
		users:        make(map[string]User),
		guard:        cfg.Guard,
	}
}

func (m *Manager) LoadUsers() error {
	if m.usersPath == "" {
		return nil
	}
	raw, err := os.ReadFile(m.usersPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var list []User
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users = make(map[string]User, len(list))
	for _, u := range list {
		if u.ID != "" {
			m.users[u.ID] = u
		}
	}
	return nil
}

func (m *Manager) SaveUsers() error {
	if m.usersPath == "" {
		return nil
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	m.mu.RLock()
	list := make([]User, 0, len(m.users))
	for _, u := range m.users {
		list = append(list, u)
	}
	m.mu.RUnlock()

	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.usersPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(m.usersPath)+".tmp.*")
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
	if _, err := f.Write(append(raw, '\n')); err != nil {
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
	if err := os.Rename(tmpPath, m.usersPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (m *Manager) ListUsers() []User {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]User, 0, len(m.users))
	for _, u := range m.users {
		cp := u
		if len(cp.APIKey) > 8 {
			cp.APIKey = cp.APIKey[:6] + "..." + cp.APIKey[len(cp.APIKey)-4:]
		} else if cp.APIKey != "" {
			cp.APIKey = "***"
		}
		out = append(out, cp)
	}
	return out
}

func (m *Manager) CreateUser(name string, role Role) User {
	if role != RoleAdmin {
		role = RoleUser
	}
	var rb [20]byte
	_, _ = rand.Read(rb[:])
	id := "usr_" + hex.EncodeToString(rb[:6])
	key := "pw_" + hex.EncodeToString(rb[6:])
	u := User{
		ID:        id,
		Name:      name,
		Role:      role,
		APIKey:    key,
		Enabled:   true,
		CreatedAt: time.Now().UnixMilli(),
	}
	m.mu.Lock()
	m.users[u.ID] = u
	m.mu.Unlock()
	return u
}

func (m *Manager) DeleteUser(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[id]; !ok {
		return false
	}
	delete(m.users, id)
	return true
}

func (m *Manager) UpdateGuard(cfg GuardConfig) {
	m.mu.Lock()
	m.guard = cfg
	m.mu.Unlock()
}

// SetMasterAPIKey updates the master inference/admin key at runtime (also mirrors into adminKey
// unless a separate admin key was explicitly configured).
func (m *Manager) SetMasterAPIKey(key string) {
	m.mu.Lock()
	old := m.masterAPIKey
	m.masterAPIKey = key
	if m.adminKey == "" || m.adminKey == old {
		m.adminKey = key
	}
	m.mu.Unlock()
}

func (m *Manager) MasterAPIKey() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.masterAPIKey
}

// SetLANExposed marks whether the gateway is listening on a non-loopback interface.
// When true, non-loopback requests must present a configured API key.
func (m *Manager) SetLANExposed(v bool) {
	m.mu.Lock()
	m.lanExposed = v
	m.mu.Unlock()
}

func (m *Manager) LANExposed() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lanExposed
}

// CheckClientGuard validates client User-Agent and remote IP against configured blacklists/whitelists.
func (m *Manager) CheckClientGuard(r *http.Request) (bool, string) {
	m.mu.RLock()
	g := m.guard
	m.mu.RUnlock()

	if len(g.IPBlacklist) > 0 {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		for _, blocked := range g.IPBlacklist {
			if strings.EqualFold(strings.TrimSpace(blocked), strings.TrimSpace(host)) {
				return false, "client IP blocked"
			}
		}
	}

	ua := strings.ToLower(r.UserAgent())
	for _, bad := range g.UABlacklist {
		if b := strings.ToLower(strings.TrimSpace(bad)); b != "" && strings.Contains(ua, b) {
			return false, "client user-agent blocked"
		}
	}
	if len(g.UAWhitelist) > 0 {
		matched := false
		for _, good := range g.UAWhitelist {
			if w := strings.ToLower(strings.TrimSpace(good)); w != "" && strings.Contains(ua, w) {
				matched = true
				break
			}
		}
		if !matched {
			return false, "client user-agent not in whitelist"
		}
	}
	return true, ""
}

func extractToken(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if strings.HasPrefix(auth, "Bearer ") {
			return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
		return strings.TrimSpace(auth)
	}
	if k := r.Header.Get("X-Api-Key"); k != "" {
		return strings.TrimSpace(k)
	}
	if k := r.Header.Get("x-goog-api-key"); k != "" {
		return strings.TrimSpace(k)
	}
	if k := r.URL.Query().Get("key"); k != "" {
		return strings.TrimSpace(k)
	}
	return ""
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func secureEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// AuthenticateInference checks Data Plane authorization.
func (m *Manager) AuthenticateInference(r *http.Request) (Principal, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	local := r.RemoteAddr == "" || isLoopbackRemote(r.RemoteAddr)
	hasAnyKey := m.masterAPIKey != "" || m.adminKey != "" || len(m.users) > 0
	if !hasAnyKey {
		// LAN-exposed gateways never allow unauthenticated non-loopback inference.
		if m.lanExposed && !local {
			return Principal{}, false
		}
		return Principal{UserID: "local", Name: "Local", Role: RoleAdmin}, true
	}

	tok := extractToken(r)
	if m.mode == "desktop" && local && tok == "polywire-local" {
		// Existing local agent configs use this placeholder; loopback stays trusted in desktop mode.
		return Principal{UserID: "local", Name: "Local", Role: RoleAdmin}, true
	}
	if tok == "" {
		return Principal{}, false
	}
	if secureEqual(tok, m.masterAPIKey) || secureEqual(tok, m.adminKey) {
		return Principal{UserID: "root", Name: "Master Key", Role: RoleAdmin}, true
	}
	for _, u := range m.users {
		if u.Enabled && secureEqual(tok, u.APIKey) {
			return Principal{UserID: u.ID, Name: u.Name, Role: u.Role}, true
		}
	}
	return Principal{}, false
}

// AuthenticateAdmin checks Control Plane (`/api/v1/*`) authorization.
// In Desktop mode, loopback requests are auto-authorized for seamless native UX.
func (m *Manager) AuthenticateAdmin(r *http.Request) (Principal, bool) {
	m.mu.RLock()
	mode := m.mode
	adminKey := m.adminKey
	lanExposed := m.lanExposed
	m.mu.RUnlock()

	local := r.RemoteAddr == "" || isLoopbackRemote(r.RemoteAddr)
	if mode == "desktop" && local {
		return Principal{UserID: "desktop", Name: "Desktop Local", Role: RoleAdmin}, true
	}
	if lanExposed && !local && adminKey == "" {
		// LAN-exposed control plane requires an admin/master API key.
		return Principal{}, false
	}
	if adminKey == "" {
		// No admin key configured in server mode -> open for local dev / self-hosted behind reverse proxy
		return Principal{UserID: "admin", Name: "Admin", Role: RoleAdmin}, true
	}
	tok := extractToken(r)
	if secureEqual(tok, adminKey) {
		return Principal{UserID: "root", Name: "Admin", Role: RoleAdmin}, true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.Enabled && u.Role == RoleAdmin && secureEqual(tok, u.APIKey) {
			return Principal{UserID: u.ID, Name: u.Name, Role: RoleAdmin}, true
		}
	}
	return Principal{}, false
}

// EnsureNamedAPIKey returns the existing plaintext key for a named internal user (stored with a
// recoverable marker only in-process is not possible after restart, so we persist an encrypted-free
// internal local key file in the data dir for desktop loopback use). Instead, this reuses or creates
// a dedicated internal principal whose plaintext key is tracked by the caller.
func (m *Manager) HasAnyInferenceKey() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.masterAPIKey != "" || m.adminKey != "" || len(m.users) > 0
}

func (m *Manager) HasAdminKeyConfigured() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.adminKey != ""
}

// SetUserAPIKeyByName creates or updates an internal named user with a specific API key (persisted in users.json).
func (m *Manager) SetUserAPIKeyByName(name, role, key string) User {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, u := range m.users {
		if u.Name == name {
			u.APIKey = key
			m.users[id] = u
			return u
		}
	}
	u := User{
		ID:        "usr_" + randomHexLocal(6),
		Name:      name,
		Role:      Role(role),
		APIKey:    key,
		Enabled:   true,
		CreatedAt: time.Now().UnixMilli(),
	}
	m.users[u.ID] = u
	return u
}

func randomHexLocal(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
