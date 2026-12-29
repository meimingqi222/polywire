package pluginbus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/proto/dialect"
)

// LifecycleMode controls process lifetime for Track 2 out-of-process UDS plugins.
type LifecycleMode string

const (
	LifecycleOnDemand LifecycleMode = "on-demand"
	LifecycleResident LifecycleMode = "resident"
	LifecycleOneShot  LifecycleMode = "one-shot"
)

// ExternalPluginSpec mirrors a Track 2 plugin's plugin.json declaration on disk.
type ExternalPluginSpec struct {
	Manifest            PluginManifest            `json:"manifest"`
	Endpoints           []string                  `json:"endpoints"`
	Traits              dialect.TranslationTraits `json:"traits,omitempty"`
	Exec                []string                  `json:"exec"`
	Lifecycle           LifecycleMode             `json:"lifecycle,omitempty"`
	IdleTTLSeconds      int                       `json:"idleTtlSeconds,omitempty"`
	StartTimeoutSeconds int                       `json:"startTimeoutSeconds,omitempty"`
	Env                 map[string]string         `json:"env,omitempty"`
}

// SupervisedStatus describes the live runtime state of one Track 2 plugin process.
type SupervisedStatus struct {
	ID        string        `json:"id"`
	Lifecycle LifecycleMode `json:"lifecycle"`
	State     string        `json:"state"` // "stopped" | "starting" | "running"
	PID       int           `json:"pid,omitempty"`
	InFlight  int64         `json:"inFlight"`
	Restarts  int64         `json:"restarts"`
	LastUsed  int64         `json:"lastUsedMs,omitempty"`
	LastError string        `json:"lastError,omitempty"`
}

// ReloadSummary reports what changed during a hot-reload scan of pluginsDir.
type ReloadSummary struct {
	Loaded   []string `json:"loaded"`
	Unloaded []string `json:"unloaded"`
	Errors   []string `json:"errors,omitempty"`
}

// ProcessSupervisor manages discovery, lazy startup, idle reaping, health restarts,
// and hot-reloading of Track 2 external UDS plugins.
type ProcessSupervisor struct {
	bus        *Registry
	pluginsDir string
	socketDir  string

	mu      sync.Mutex
	plugins map[string]*SupervisedPlugin
}

// NewProcessSupervisor creates a supervisor scanning pluginsDir for */plugin.json manifests.
// Socket files are placed in a short /tmp/pw-sock-<uid> directory to avoid macOS 104-byte sun_path limits.
func NewProcessSupervisor(bus *Registry, pluginsDir string) (*ProcessSupervisor, error) {
	sockDir := filepath.Join("/tmp", fmt.Sprintf("pw-sock-%d", os.Getuid()))
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		return nil, fmt.Errorf("create socket dir %s: %w", sockDir, err)
	}
	return &ProcessSupervisor{
		bus:        bus,
		pluginsDir: pluginsDir,
		socketDir:  sockDir,
		plugins:    make(map[string]*SupervisedPlugin),
	}, nil
}

// RegisterSpec programmatically registers one Track 2 plugin spec with the supervisor and registry.
func (s *ProcessSupervisor) RegisterSpec(ctx context.Context, spec ExternalPluginSpec, workDir string) (*SupervisedPlugin, error) {
	if err := validateExternalSpec(&spec); err != nil {
		return nil, err
	}
	sp := newSupervisedPlugin(spec, workDir, s.socketDir)

	s.mu.Lock()
	if old, exists := s.plugins[spec.Manifest.ID]; exists {
		s.bus.Unregister(spec.Manifest.ID)
		old.Stop()
	}
	if err := s.bus.Register(sp); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.plugins[spec.Manifest.ID] = sp
	s.mu.Unlock()

	if spec.Lifecycle == LifecycleResident {
		if err := sp.ensureStarted(ctx); err != nil {
			return sp, err
		}
		sp.startResidentWatchdog()
	}
	return sp, nil
}

// Reload scans pluginsDir/*/plugin.json, hot-registers new or updated plugins,
// and cleanly stops & unregisters removed ones.
func (s *ProcessSupervisor) Reload(ctx context.Context) (ReloadSummary, error) {
	summary := ReloadSummary{}
	if s.pluginsDir == "" {
		return summary, nil
	}
	entries, err := os.ReadDir(s.pluginsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return summary, nil
		}
		return summary, err
	}

	discovered := make(map[string]struct {
		spec    ExternalPluginSpec
		workDir string
	})

	for _, entry := range entries {
		dir := filepath.Join(s.pluginsDir, entry.Name())
		// Follow symlinks so symlinked plugin directories under pluginsDir are discovered cleanly.
		info, serr := os.Stat(dir)
		if serr != nil || !info.IsDir() {
			continue
		}
		manifestPath := filepath.Join(dir, "plugin.json")
		raw, rerr := os.ReadFile(manifestPath)
		if rerr != nil {
			if !os.IsNotExist(rerr) {
				summary.Errors = append(summary.Errors, fmt.Sprintf("%s: %v", manifestPath, rerr))
			}
			continue
		}
		var spec ExternalPluginSpec
		if jerr := json.Unmarshal(raw, &spec); jerr != nil {
			summary.Errors = append(summary.Errors, fmt.Sprintf("%s: %v", manifestPath, jerr))
			continue
		}
		if verr := validateExternalSpec(&spec); verr != nil {
			summary.Errors = append(summary.Errors, fmt.Sprintf("%s: %v", manifestPath, verr))
			continue
		}
		discovered[spec.Manifest.ID] = struct {
			spec    ExternalPluginSpec
			workDir string
		}{spec: spec, workDir: dir}
	}

	// Unload removed plugins
	s.mu.Lock()
	var toRemove []string
	for id := range s.plugins {
		if _, stillPresent := discovered[id]; !stillPresent {
			toRemove = append(toRemove, id)
		}
	}
	for _, id := range toRemove {
		sp := s.plugins[id]
		delete(s.plugins, id)
		s.bus.Unregister(id)
		sp.Stop()
		summary.Unloaded = append(summary.Unloaded, id)
	}
	s.mu.Unlock()

	// Register discovered plugins
	for id, item := range discovered {
		if _, err := s.RegisterSpec(ctx, item.spec, item.workDir); err != nil {
			summary.Errors = append(summary.Errors, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		summary.Loaded = append(summary.Loaded, id)
	}
	sort.Strings(summary.Loaded)
	sort.Strings(summary.Unloaded)
	return summary, nil
}

// Status returns runtime status for all supervised Track 2 plugins.
func (s *ProcessSupervisor) Status() []SupervisedStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SupervisedStatus, 0, len(s.plugins))
	for _, sp := range s.plugins {
		out = append(out, sp.Status())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// StopAll terminates all supervised external plugin processes cleanly.
func (s *ProcessSupervisor) StopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sp := range s.plugins {
		s.bus.Unregister(id)
		sp.Stop()
	}
	s.plugins = make(map[string]*SupervisedPlugin)
}

func validateExternalSpec(spec *ExternalPluginSpec) error {
	if spec.Manifest.ID == "" {
		return errors.New("external plugin manifest missing id")
	}
	if len(spec.Manifest.Protocols) == 0 {
		return fmt.Errorf("external plugin %q declares no protocols", spec.Manifest.ID)
	}
	if len(spec.Exec) == 0 || strings.TrimSpace(spec.Exec[0]) == "" {
		return fmt.Errorf("external plugin %q missing exec command", spec.Manifest.ID)
	}
	spec.Manifest.Track = TrackOutOfProc
	if spec.Lifecycle == "" {
		spec.Lifecycle = LifecycleOnDemand
	}
	if spec.IdleTTLSeconds <= 0 {
		spec.IdleTTLSeconds = 300
	}
	if spec.StartTimeoutSeconds <= 0 {
		spec.StartTimeoutSeconds = 10
	}
	return nil
}

// SupervisedPlugin wraps one Track 2 process behind the standard ProviderPlugin interface.
// For on-demand / one-shot plugins, Manifest() and routing metadata are served directly from
// plugin.json with zero running child process and 0 MB idle overhead.
type SupervisedPlugin struct {
	spec      ExternalPluginSpec
	workDir   string
	socketDir string

	mu          sync.Mutex
	cmd         *exec.Cmd
	client      *ExternalUDSPlugin
	socketPath  string
	state       string // "stopped" | "starting" | "running"
	stopCh      chan struct{}
	closed      bool
	lastError   string
	restarts    atomic.Int64
	inFlight    atomic.Int64
	lastUsedMs  atomic.Int64
	startSignal chan struct{} // non-nil while starting (coalesces concurrent spawns)
}

func newSupervisedPlugin(spec ExternalPluginSpec, workDir, socketDir string) *SupervisedPlugin {
	return &SupervisedPlugin{
		spec:      spec,
		workDir:   workDir,
		socketDir: socketDir,
		state:     "stopped",
	}
}

func (p *SupervisedPlugin) Manifest() PluginManifest                     { return p.spec.Manifest }
func (p *SupervisedPlugin) Transport() TransportCapability               { return p }
func (p *SupervisedPlugin) Auth() AuthCapability                         { return p }
func (p *SupervisedPlugin) Catalog() CatalogCapability                   { return p }
func (p *SupervisedPlugin) Quota() QuotaCapability                       { return p }
func (p *SupervisedPlugin) Hooks() HooksCapability                       { return p }
func (p *SupervisedPlugin) SupportedEndpoints() []string                 { return p.spec.Endpoints }
func (p *SupervisedPlugin) TranslationTraits() dialect.TranslationTraits { return p.spec.Traits }
func (p *SupervisedPlugin) Dialect() dialect.Dialect                     { return nil }
func (p *SupervisedPlugin) FallbackModels() []store.ModelMapping         { return nil }
func (p *SupervisedPlugin) Admit(_ context.Context, _ store.ProviderConnection) error {
	return nil
}

func (p *SupervisedPlugin) Status() SupervisedStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	pid := 0
	if p.cmd != nil && p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	return SupervisedStatus{
		ID:        p.spec.Manifest.ID,
		Lifecycle: p.spec.Lifecycle,
		State:     p.state,
		PID:       pid,
		InFlight:  p.inFlight.Load(),
		Restarts:  p.restarts.Load(),
		LastUsed:  p.lastUsedMs.Load(),
		LastError: p.lastError,
	}
}

func (p *SupervisedPlugin) acquireClient(ctx context.Context) (*ExternalUDSPlugin, func(), error) {
	if err := p.ensureStarted(ctx); err != nil {
		return nil, nil, err
	}
	p.mu.Lock()
	client := p.client
	p.mu.Unlock()
	if client == nil {
		return nil, nil, fmt.Errorf("plugin %q client unavailable", p.spec.Manifest.ID)
	}
	p.inFlight.Add(1)
	p.lastUsedMs.Store(time.Now().UnixMilli())
	var once sync.Once
	release := func() {
		once.Do(func() {
			rem := p.inFlight.Add(-1)
			p.lastUsedMs.Store(time.Now().UnixMilli())
			if p.spec.Lifecycle == LifecycleOneShot && rem == 0 {
				go p.stopProcess()
			}
		})
	}
	return client, release, nil
}

func (p *SupervisedPlugin) ensureStarted(ctx context.Context) error {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return fmt.Errorf("plugin %q has been stopped", p.spec.Manifest.ID)
		}
		if p.state == "running" && p.client != nil {
			p.mu.Unlock()
			return nil
		}
		if p.startSignal != nil {
			waitCh := p.startSignal
			p.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		sig := make(chan struct{})
		p.startSignal = sig
		p.state = "starting"
		p.mu.Unlock()

		err := p.spawnAndConnect(ctx)

		p.mu.Lock()
		p.startSignal = nil
		if err != nil {
			p.state = "stopped"
			p.lastError = err.Error()
		}
		close(sig)
		p.mu.Unlock()
		return err
	}
}

func (p *SupervisedPlugin) spawnAndConnect(ctx context.Context) error {
	randBytes := make([]byte, 16)
	_, _ = rand.Read(randBytes)
	token := hex.EncodeToString(randBytes)

	shortID := p.spec.Manifest.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	sockName := fmt.Sprintf("pw-%s-%s.sock", sanitizeFilePart(shortID), hex.EncodeToString(randBytes[:4]))
	sockPath := filepath.Join(p.socketDir, sockName)
	_ = os.Remove(sockPath)

	execBin := p.spec.Exec[0]
	if strings.HasPrefix(execBin, "./") || strings.HasPrefix(execBin, "../") {
		if p.workDir != "" {
			execBin = filepath.Join(p.workDir, execBin)
		}
	}
	cmd := exec.Command(execBin, p.spec.Exec[1:]...)
	if p.workDir != "" {
		cmd.Dir = p.workDir
	}
	env := os.Environ()
	env = append(env,
		"POLYWIRE_PLUGIN_SOCKET="+sockPath,
		"POLYWIRE_PLUGIN_TOKEN="+token,
		"POLYWIRE_PLUGIN_ID="+p.spec.Manifest.ID,
	)
	for k, v := range p.spec.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn plugin %q: %w", p.spec.Manifest.ID, err)
	}

	exitCh := make(chan error, 1)
	go func() {
		exitCh <- cmd.Wait()
	}()

	startTimeout := time.Duration(p.spec.StartTimeoutSeconds) * time.Second
	deadline := time.Now().Add(startTimeout)
	var client *ExternalUDSPlugin
	var lastErr error

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			_ = terminateProcess(cmd)
			_ = os.Remove(sockPath)
			return ctx.Err()
		case werr := <-exitCh:
			_ = os.Remove(sockPath)
			return fmt.Errorf("plugin %q exited before ready: %v", p.spec.Manifest.ID, werr)
		default:
		}

		dialCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		c, err := ConnectExternalUDS(dialCtx, sockPath, token)
		cancel()
		if err == nil {
			client = c
			break
		}
		lastErr = err
		time.Sleep(25 * time.Millisecond)
	}

	if client == nil {
		_ = terminateProcess(cmd)
		_ = os.Remove(sockPath)
		return fmt.Errorf("plugin %q timed out waiting for UDS ready (%s): %v", p.spec.Manifest.ID, startTimeout, lastErr)
	}

	stopCh := make(chan struct{})
	p.mu.Lock()
	p.cmd = cmd
	p.client = client
	p.socketPath = sockPath
	p.state = "running"
	p.stopCh = stopCh
	p.lastError = ""
	p.lastUsedMs.Store(time.Now().UnixMilli())
	p.mu.Unlock()

	// Monitor unexpected child exit
	go func() {
		werr := <-exitCh
		p.mu.Lock()
		if p.cmd == cmd {
			p.cmd = nil
			p.client = nil
			p.state = "stopped"
			if werr != nil && !p.closed {
				p.lastError = werr.Error()
			}
			_ = os.Remove(sockPath)
			if p.stopCh == stopCh {
				select {
				case <-stopCh:
				default:
					close(stopCh)
				}
			}
		}
		p.mu.Unlock()
	}()

	// Idle reaper for on-demand lifecycle (exits cleanly once process stops)
	if p.spec.Lifecycle == LifecycleOnDemand {
		go p.runIdleReaper(stopCh)
	}
	return nil
}

func (p *SupervisedPlugin) runIdleReaper(stopCh <-chan struct{}) {
	ttl := time.Duration(p.spec.IdleTTLSeconds) * time.Second
	interval := ttl / 4
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			if p.inFlight.Load() > 0 {
				continue
			}
			last := p.lastUsedMs.Load()
			if last > 0 && time.Since(time.UnixMilli(last)) >= ttl {
				p.stopProcess()
				return
			}
		}
	}
}

func (p *SupervisedPlugin) startResidentWatchdog() {
	go func() {
		backoff := 500 * time.Millisecond
		for {
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			stopCh := p.stopCh
			p.mu.Unlock()

			if stopCh != nil {
				<-stopCh
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()

			time.Sleep(backoff)
			p.restarts.Add(1)
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(p.spec.StartTimeoutSeconds)*time.Second)
			err := p.ensureStarted(ctx)
			cancel()
			if err == nil {
				backoff = 500 * time.Millisecond
			} else if backoff < 15*time.Second {
				backoff *= 2
			}
		}
	}()
}

func (p *SupervisedPlugin) stopProcess() {
	p.mu.Lock()
	cmd := p.cmd
	sockPath := p.socketPath
	stopCh := p.stopCh
	p.cmd = nil
	p.client = nil
	p.socketPath = ""
	p.state = "stopped"
	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
		p.stopCh = nil
	}
	p.mu.Unlock()

	if cmd != nil {
		_ = terminateProcess(cmd)
	}
	if sockPath != "" {
		_ = os.Remove(sockPath)
	}
}

// Stop permanently shuts down this supervised plugin and prevents future restarts.
func (p *SupervisedPlugin) Stop() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.stopProcess()
}

func terminateProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(2 * time.Second):
		return cmd.Process.Kill()
	}
}

func sanitizeFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "plug"
	}
	return b.String()
}

type trackedReadCloser struct {
	io.ReadCloser
	onClose func()
	once    sync.Once
}

func (t *trackedReadCloser) Close() error {
	err := t.ReadCloser.Close()
	t.once.Do(t.onClose)
	return err
}

func (p *SupervisedPlugin) Invoke(ctx context.Context, req *InvokeRequest) (*InvokeResponse, error) {
	client, release, err := p.acquireClient(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := client.Invoke(ctx, req)
	if err != nil {
		release()
		return nil, err
	}
	if resp.Stream && resp.StreamBody != nil {
		// Hold inFlight count open until caller finishes consuming the stream.
		resp.StreamBody = &trackedReadCloser{
			ReadCloser: resp.StreamBody,
			onClose:    release,
		}
		return resp, nil
	}
	release()
	return resp, nil
}

func (p *SupervisedPlugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*AuthPatch, error) {
	client, release, err := p.acquireClient(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return client.RefreshAuth(ctx, conn, cred)
}

func (p *SupervisedPlugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	client, release, err := p.acquireClient(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return client.DiscoverModels(ctx, conn, cred)
}

func (p *SupervisedPlugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	client, release, err := p.acquireClient(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return client.FetchQuota(ctx, conn, cred)
}

func (p *SupervisedPlugin) ExecuteAction(ctx context.Context, conn store.ProviderConnection, action string, params json.RawMessage) (json.RawMessage, error) {
	client, release, err := p.acquireClient(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return client.ExecuteAction(ctx, conn, action, params)
}

// Unused import guard for http package if needed by callers
var _ = http.StatusOK
