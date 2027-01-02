package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/observability"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/resilience"
	"github.com/meimingqi222/polywire/kernel/routing"
	"github.com/meimingqi222/polywire/kernel/security"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/kernel/update"
	"github.com/meimingqi222/polywire/plugins/builtin"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/web"
)

// Config configures a complete Polywire gateway instance shared identically by
// both `polywire serve` (Web Server / CLI) and `polywire-desktop` (Wails v3 Desktop).
type Config struct {
	Host           string
	Port           int
	DataDir        string
	Mode           string // "server" | "desktop"
	Version        string
	APIKey         string
	AdminKey       string
	MaxConcurrency int
	// UpdateAvailableTrigger is signaled in desktop mode when an admin-initiated
	// update check finds a newer release. The desktop shell owns the actual
	// updater window; the kernel only uses this as a non-blocking notification.
	UpdateAvailableTrigger chan<- struct{}
}

// DefaultDataDir returns the standard per-user Polywire data directory.
func DefaultDataDir() string {
	if env := os.Getenv("POLYWIRE_DATA_DIR"); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".polywire"
	}
	return filepath.Join(home, ".local", "share", "polywire")
}

// Gateway owns the live HTTP listener, SQLite WAL stats store, plugin supervisor, and dispatch engine.
type Gateway struct {
	Addr        string
	URL         string
	Store       *store.ConnectionStore
	Groups      *store.RoutingGroupStore
	Stats       *store.StatsStore
	LogHub      *observability.LogHub
	Bus         *pluginbus.Registry
	Supervisor  *pluginbus.ProcessSupervisor
	Engine      *dispatch.Engine
	HTTPHandler http.Handler

	httpSrv      *http.Server
	listener     net.Listener
	closeOnce    sync.Once
	mu           sync.Mutex
	settingsPath string
	settings     gatewaySettings
	host         string
	port         int
	secMgr       *security.Manager
}

// gatewaySettings is persisted at <data-dir>/gateway.json (0600).
type gatewaySettings struct {
	Host     string `json:"host,omitempty"`
	APIKey   string `json:"apiKey,omitempty"`
	AdminKey string `json:"adminKey,omitempty"`
}

// Start initializes storage, plugins, supervisor, HTTP server, and begins serving on cfg.Host:cfg.Port.
func Start(ctx context.Context, cfg Config) (*Gateway, error) {
	if cfg.Port == 0 {
		cfg.Port = 4141
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir()
	}
	if cfg.Mode == "" {
		cfg.Mode = "server"
	}
	if cfg.Version == "" {
		cfg.Version = "0.2.0-dev"
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	settingsPath := filepath.Join(cfg.DataDir, "gateway.json")
	gatewayCfg := loadGatewaySettings(settingsPath)
	if strings.TrimSpace(cfg.Host) == "" {
		if gatewayCfg.Host != "" {
			cfg.Host = gatewayCfg.Host
		} else {
			cfg.Host = "127.0.0.1"
		}
	}
	if cfg.APIKey == "" {
		cfg.APIKey = gatewayCfg.APIKey
	}
	if cfg.AdminKey == "" {
		cfg.AdminKey = gatewayCfg.AdminKey
	}
	lanExposed := !isLoopbackHost(cfg.Host)

	connStore := store.NewConnectionStore(filepath.Join(cfg.DataDir, "provider-connections.json"))
	if err := connStore.Load(); err != nil {
		return nil, fmt.Errorf("load connections: %w", err)
	}

	groupStore := store.NewRoutingGroupStore(filepath.Join(cfg.DataDir, "routing-groups.json"))
	if err := groupStore.Load(); err != nil {
		return nil, fmt.Errorf("load routing groups: %w", err)
	}

	defaultLogCfg := store.DefaultLogConfig()
	if cfg.Mode == "desktop" {
		defaultLogCfg = store.DefaultDesktopLogConfig()
	}
	statsStore, err := store.OpenStatsStoreWithDefault(filepath.Join(cfg.DataDir, "stats.db"), defaultLogCfg)
	if err != nil {
		return nil, fmt.Errorf("open stats sqlite: %w", err)
	}

	logHub := observability.NewLogHub(200)

	secMgr := security.NewManager(security.Config{
		Mode:         cfg.Mode,
		MasterAPIKey: cfg.APIKey,
		AdminKey:     cfg.AdminKey,
		UsersPath:    filepath.Join(cfg.DataDir, "users.json"),
	})
	if err := secMgr.LoadUsers(); err != nil {
		_ = statsStore.Close()
		return nil, fmt.Errorf("load users: %w", err)
	}
	secMgr.SetLANExposed(lanExposed)

	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		_ = statsStore.Close()
		return nil, fmt.Errorf("register builtin plugins: %w", err)
	}

	pluginsDir := filepath.Join(cfg.DataDir, "plugins")
	sup, err := pluginbus.NewProcessSupervisor(bus, pluginsDir)
	if err != nil {
		_ = statsStore.Close()
		return nil, fmt.Errorf("init plugin supervisor: %w", err)
	}

	if summary, rerr := sup.Reload(ctx); rerr != nil {
		log.Printf("warning: scan external plugins failed: %v", rerr)
	} else if len(summary.Loaded) > 0 {
		log.Printf("loaded %d external Track 2 plugins: %v", len(summary.Loaded), summary.Loaded)
	}

	engine := dispatch.NewEngine(connStore, bus, pipeline.NewDefaultTranslator(nil, nil))
	engine.RoutingGroups = groupStore
	routingSettings := routing.NewSettingsStore(filepath.Join(cfg.DataDir, "routing-settings.json"))
	if err := routingSettings.Load(); err != nil {
		_ = statsStore.Close()
		return nil, fmt.Errorf("load routing settings: %w", err)
	}
	engine.RoutingSettings = routingSettings
	if cfg.MaxConcurrency > 0 {
		engine.Queue.UpdateConfig(resilience.QueueConfig{MaxConcurrentPerCred: cfg.MaxConcurrency})
	}
	engine.OnComplete = func(m dispatch.DispatchMetric) {
		entry := store.RequestLogEntry{
			TimestampMs:      m.TimestampMs,
			UserID:           m.UserID,
			Model:            m.Model,
			UpstreamModel:    m.UpstreamModel,
			SourceEndpoint:   m.SourceEndpoint,
			TargetEndpoint:   m.TargetEndpoint,
			ConnectionID:     m.ConnectionID,
			ConnectionName:   m.ConnectionName,
			Protocol:         m.Protocol,
			PluginID:         m.PluginID,
			CredentialID:     m.CredentialID,
			Stream:           m.Stream,
			Translated:       m.Translated,
			StatusCode:       m.StatusCode,
			ErrorMessage:     m.ErrorMessage,
			InputTokens:      m.InputTokens,
			OutputTokens:     m.OutputTokens,
			CacheReadTokens:  m.CacheReadTokens,
			CacheWriteTokens: m.CacheWriteTokens,
			DurationMs:       m.DurationMs,
			TTFTMs:           m.TTFTMs,
			FirstTokenMs:     m.FirstTokenMs,
			TranslationMs:    m.TranslationMs,
			RequestBody:      m.RequestBody,
			ResponseBody:     m.ResponseBody,
			RequestHeaders:   m.RequestHeaders,
			ResponseHeaders:  m.ResponseHeaders,
			BodiesTruncated:  m.BodiesTruncated,
		}
		statsStore.Record(entry)
		logHub.Publish(entry)
	}

	gw := &Gateway{
		Store:        connStore,
		Groups:       groupStore,
		Stats:        statsStore,
		LogHub:       logHub,
		Bus:          bus,
		Supervisor:   sup,
		Engine:       engine,
		settingsPath: settingsPath,
		settings:     gatewayCfg,
		host:         cfg.Host,
		port:         cfg.Port,
		secMgr:       secMgr,
	}
	srv := ingress.NewServer(engine, ingress.ServerConfig{
		Version:                cfg.Version,
		DataDir:                cfg.DataDir,
		Mode:                   cfg.Mode,
		APIKey:                 cfg.APIKey,
		AdminKey:               cfg.AdminKey,
		Supervisor:             sup,
		Stats:                  statsStore,
		LogHub:                 logHub,
		Security:               secMgr,
		RoutingGroups:          groupStore,
		StaticHandler:          web.StaticHandler(),
		GatewayControl:         gw,
		UpdateChecker:          update.NewChecker(),
		UpdateAvailableTrigger: cfg.UpdateAvailableTrigger,
	})

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		sup.StopAll()
		_ = statsStore.Close()
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}

	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 15 * time.Second,
	}
	gw.Addr = ln.Addr().String()
	gw.URL = "http://" + ln.Addr().String()
	gw.HTTPHandler = srv
	gw.httpSrv = httpSrv
	gw.listener = ln

	go func() {
		log.Printf("Polywire %s (%s) listening on %s (plugins=%d, connections=%d)",
			cfg.Version, cfg.Mode, gw.URL, len(bus.Manifests()), len(connStore.List()))
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("polywire http server stopped: %v", err)
		}
	}()
	go bootstrapMissingModels(connStore, bus)
	go refreshConnectionMetadata(connStore, bus)
	go func() {
		prune := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = statsStore.PruneLogs(ctx)
		}
		prune()
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshConnectionMetadata(connStore, bus)
			}
		}
	}()

	return gw, nil
}

// refreshConnectionMetadata refreshes account identity and quota snapshots for all enabled
// connections whose plugin supports either capability.
func refreshConnectionMetadata(connStore *store.ConnectionStore, bus *pluginbus.Registry) {
	for _, conn := range connStore.List() {
		if !conn.Enabled || len(conn.Credentials) == 0 {
			continue
		}
		plug, ok := bus.ByProtocol(conn.Protocol)
		if !ok || plug == nil {
			continue
		}
		acctCap := pluginbus.AccountOf(plug)
		quotaCap := plug.Quota()
		if acctCap == nil && quotaCap == nil {
			continue
		}
		c := conn
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			changed := false
			for _, cred := range c.Credentials {
				if !cred.Enabled {
					continue
				}
				acct := store.DeriveAccountInfo(cred)
				if acctCap != nil {
					if live, err := acctCap.FetchAccount(ctx, c, cred); err == nil && live != nil {
						store.PreserveCustomAccountName(cred.Account, live)
						acct = live
					}
				}
				if acct != nil {
					acct.FetchedAt = time.Now().UnixMilli()
					if connStore.UpdateCredentialAccount(c.ID, cred.ID, acct) {
						changed = true
					}
				}
				if quotaCap != nil {
					if snap, err := quotaCap.FetchQuota(ctx, c, cred); err == nil && snap != nil {
						if connStore.UpdateCredentialQuota(c.ID, cred.ID, snap) {
							changed = true
						}
					}
				}
			}
			if changed {
				_ = connStore.Save()
			}
		}()
	}
}

// bootstrapMissingModels fills in model catalogs for existing connections that were created before
// discovery existed or whose last discovery failed, so /v1/models is populated right after startup.
func bootstrapMissingModels(connStore *store.ConnectionStore, bus *pluginbus.Registry) {
	for _, conn := range connStore.List() {
		if !conn.Enabled || len(conn.Models) > 0 || len(conn.Credentials) == 0 {
			continue
		}
		plug, ok := bus.ByProtocol(conn.Protocol)
		if !ok || plug.Catalog() == nil {
			continue
		}
		c := conn
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			models, err := plug.Catalog().DiscoverModels(ctx, c, c.Credentials[0])
			if err == nil && len(models) > 0 {
				connStore.UpdateConnectionModels(c.ID, models, "")
				_ = connStore.Save()
			}
		}()
	}
}

// Shutdown gracefully drains HTTP connections, stops Track 2 plugin children, and checkpoints SQLite WAL.
func (g *Gateway) Shutdown(ctx context.Context) error {
	var firstErr error
	g.closeOnce.Do(func() {
		if g.httpSrv != nil {
			if err := g.httpSrv.Shutdown(ctx); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if g.Supervisor != nil {
			g.Supervisor.StopAll()
		}
		if g.Stats != nil {
			if err := g.Stats.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "" || h == "127.0.0.1" || h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}

func loadGatewaySettings(path string) gatewaySettings {
	var out gatewaySettings
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (g *Gateway) saveSettingsLocked() error {
	if g.settingsPath == "" {
		return nil
	}
	raw, err := json.MarshalIndent(g.settings, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(g.settingsPath, append(raw, '\n'))
}

func (g *Gateway) authStatusLocked() ingress.GatewayAuthStatus {
	status := ingress.GatewayAuthStatus{
		Host:       g.host,
		Port:       g.port,
		LANEnabled: !isLoopbackHost(g.host),
		HasAPIKey:  g.settings.APIKey != "",
		APIKey:     g.settings.APIKey,
	}
	if status.LANEnabled {
		status.LANUrls = detectLANURLs(g.port)
	}
	return status
}

func detectLANURLs(port int) []string {
	var out []string
	seen := map[string]bool{}
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			host := ip4.String()
			if seen[host] {
				continue
			}
			seen[host] = true
			out = append(out, fmt.Sprintf("http://%s:%d", host, port))
		}
	}
	return out
}

// AuthStatus implements ingress.GatewayControl.
func (g *Gateway) AuthStatus() ingress.GatewayAuthStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.authStatusLocked()
}

// SetAPIKey updates the gateway master API key at runtime and persists it.
func (g *Gateway) SetAPIKey(key string) (ingress.GatewayAuthStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settings.APIKey = strings.TrimSpace(key)
	if g.secMgr != nil {
		g.secMgr.SetMasterAPIKey(g.settings.APIKey)
	}
	if err := g.saveSettingsLocked(); err != nil {
		return g.authStatusLocked(), err
	}
	return g.authStatusLocked(), nil
}

// SetLANEnabled toggles between loopback-only and LAN (0.0.0.0) binding, rebinding the listener live.
// Enabling LAN auto-generates an API key when none exists.
func (g *Gateway) SetLANEnabled(enabled bool) (ingress.GatewayAuthStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if enabled && g.settings.APIKey == "" {
		var rb [24]byte
		_, _ = rand.Read(rb[:])
		g.settings.APIKey = "pw_" + hex.EncodeToString(rb[:])
		if g.secMgr != nil {
			g.secMgr.SetMasterAPIKey(g.settings.APIKey)
		}
	}
	newHost := "127.0.0.1"
	if enabled {
		newHost = "0.0.0.0"
	}
	if newHost != g.host {
		if err := g.rebindLocked(newHost, g.port); err != nil {
			return g.authStatusLocked(), err
		}
		g.host = newHost
		g.settings.Host = newHost
	}
	if g.secMgr != nil {
		g.secMgr.SetLANExposed(enabled)
	}
	if err := g.saveSettingsLocked(); err != nil {
		return g.authStatusLocked(), err
	}
	return g.authStatusLocked(), nil
}

func (g *Gateway) rebindLocked(host string, port int) error {
	addr := fmt.Sprintf("%s:%d", host, port)
	oldLn := g.listener
	oldSrv := g.httpSrv
	oldAddr := ""
	if oldLn != nil {
		oldAddr = oldLn.Addr().String()
	}

	// If switching between two distinct non-wildcard interfaces, test binding the new address
	// before closing the old listener so a conflict cannot drop active service.
	var ln net.Listener
	var err error
	canProbeFirst := oldLn != nil && host != "0.0.0.0" && host != "::" && !strings.HasPrefix(oldAddr, "0.0.0.0:") && !strings.HasPrefix(oldAddr, "[::]:")
	if canProbeFirst {
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		_ = oldLn.Close()
	} else {
		if oldLn != nil {
			_ = oldLn.Close()
		}
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			// Best-effort restore of the previous listener.
			if oldAddr != "" {
				if ln2, err2 := net.Listen("tcp", oldAddr); err2 == nil {
					restoredSrv := &http.Server{Handler: g.HTTPHandler, ReadHeaderTimeout: 15 * time.Second}
					g.listener = ln2
					g.httpSrv = restoredSrv
					g.Addr = ln2.Addr().String()
					g.URL = "http://" + ln2.Addr().String()
					go func() {
						if serr := restoredSrv.Serve(ln2); serr != nil && serr != http.ErrServerClosed {
							log.Printf("polywire restored http server stopped: %v", serr)
						}
					}()
					return err
				} else {
					g.listener = nil
					g.httpSrv = nil
					return fmt.Errorf("rebind to %s failed (%w) and rollback to %s also failed (%v)", addr, err, oldAddr, err2)
				}
			}
			g.listener = nil
			g.httpSrv = nil
			return err
		}
	}

	if oldSrv != nil {
		go func(srv *http.Server) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}(oldSrv)
	}

	g.listener = ln
	g.Addr = ln.Addr().String()
	g.URL = "http://" + ln.Addr().String()
	newSrv := &http.Server{Handler: g.HTTPHandler, ReadHeaderTimeout: 15 * time.Second}
	g.httpSrv = newSrv
	go func() {
		if err := newSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("polywire http server stopped: %v", err)
		}
	}()
	return nil
}
