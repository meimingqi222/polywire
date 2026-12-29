package pluginbus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/proto/dialect"
)

// ExternalUDSPlugin bridges an out-of-process Track 2 plugin running over a Unix Domain Socket
// into the exact same ProviderPlugin interface used by Track 1 built-in Go plugins.
type ExternalUDSPlugin struct {
	socketPath string
	token      string
	client     *http.Client
	manifest   PluginManifest
	endpoints  []string
	traits     dialect.TranslationTraits
}

type externalManifestEnvelope struct {
	Manifest  PluginManifest            `json:"manifest"`
	Endpoints []string                  `json:"endpoints"`
	Traits    dialect.TranslationTraits `json:"traits"`
}

// ConnectExternalUDS dials socketPath over Unix Domain Socket, fetches the remote plugin's
// Manifest + capabilities, and returns a live ProviderPlugin handle.
func ConnectExternalUDS(ctx context.Context, socketPath, token string) (*ExternalUDSPlugin, error) {
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(dialCtx, "unix", socketPath)
		},
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 0, // Streaming LLM responses may take time before first token
	}
	client := &http.Client{Transport: transport}

	p := &ExternalUDSPlugin{
		socketPath: socketPath,
		token:      token,
		client:     client,
	}
	if err := p.loadManifest(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *ExternalUDSPlugin) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://polywire.uds"+path, body)
	if err != nil {
		return nil, err
	}
	if p.token != "" {
		req.Header.Set("X-Polywire-Plugin-Token", p.token)
	}
	return req, nil
}

func (p *ExternalUDSPlugin) loadManifest(ctx context.Context) error {
	req, err := p.newRequest(ctx, http.MethodGet, "/v1/manifest", nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("uds manifest request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("uds manifest status %d: %s", resp.StatusCode, string(b))
	}
	var env externalManifestEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return fmt.Errorf("decode uds manifest: %w", err)
	}
	env.Manifest.Track = TrackOutOfProc
	p.manifest = env.Manifest
	p.endpoints = env.Endpoints
	p.traits = env.Traits
	return nil
}

// Health checks whether the external UDS plugin is alive.
func (p *ExternalUDSPlugin) Health(ctx context.Context) error {
	req, err := p.newRequest(ctx, http.MethodGet, "/v1/health", nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("uds health status %d", resp.StatusCode)
	}
	return nil
}

func (p *ExternalUDSPlugin) Manifest() PluginManifest                                  { return p.manifest }
func (p *ExternalUDSPlugin) Transport() TransportCapability                            { return p }
func (p *ExternalUDSPlugin) Auth() AuthCapability                                      { return p }
func (p *ExternalUDSPlugin) Catalog() CatalogCapability                                { return p }
func (p *ExternalUDSPlugin) Quota() QuotaCapability                                    { return p }
func (p *ExternalUDSPlugin) Hooks() HooksCapability                                    { return p }
func (p *ExternalUDSPlugin) SupportedEndpoints() []string                              { return p.endpoints }
func (p *ExternalUDSPlugin) TranslationTraits() dialect.TranslationTraits              { return p.traits }
func (p *ExternalUDSPlugin) Dialect() dialect.Dialect                                  { return nil }
func (p *ExternalUDSPlugin) FallbackModels() []store.ModelMapping                      { return nil }
func (p *ExternalUDSPlugin) Admit(_ context.Context, _ store.ProviderConnection) error { return nil }

type udsInvokePayload struct {
	Endpoint         string                   `json:"endpoint"`
	UpstreamModelID  string                   `json:"upstreamModelId"`
	Stream           bool                     `json:"stream"`
	Body             json.RawMessage          `json:"body"`
	ForwardedHeaders map[string]string        `json:"forwardedHeaders,omitempty"`
	Connection       store.ProviderConnection `json:"connection"`
	Credential       store.ApiCredential      `json:"credential"`
}

func (p *ExternalUDSPlugin) Invoke(ctx context.Context, inv *InvokeRequest) (*InvokeResponse, error) {
	fwd := make(map[string]string, len(inv.ForwardedHeaders))
	for k, vals := range inv.ForwardedHeaders {
		if len(vals) > 0 {
			fwd[k] = vals[0]
		}
	}
	payload := udsInvokePayload{
		Endpoint:         inv.Endpoint,
		UpstreamModelID:  inv.UpstreamModelID,
		Stream:           inv.Stream,
		Body:             inv.Body,
		ForwardedHeaders: fwd,
		Connection:       inv.Connection,
		Credential:       inv.Credential,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := p.newRequest(ctx, http.MethodPost, "/v1/invoke", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Polywire-Endpoint", inv.Endpoint)
	req.Header.Set("X-Polywire-Model", inv.UpstreamModelID)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, &UpstreamError{
			StatusCode: resp.StatusCode,
			Body:       string(b),
			Provider:   p.manifest.ID,
		}
	}

	ct := resp.Header.Get("Content-Type")
	isStream := inv.Stream && strings.Contains(strings.ToLower(ct), "text/event-stream")
	if isStream {
		return &InvokeResponse{
			StatusCode:  resp.StatusCode,
			ContentType: ct,
			Headers:     resp.Header.Clone(),
			Stream:      true,
			StreamBody:  resp.Body,
		}, nil
	}

	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &InvokeResponse{
		StatusCode:  resp.StatusCode,
		ContentType: ct,
		Headers:     resp.Header.Clone(),
		Stream:      false,
		Body:        body,
	}, nil
}

func (p *ExternalUDSPlugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*AuthPatch, error) {
	raw, _ := json.Marshal(map[string]any{"connection": conn, "credential": cred})
	req, err := p.newRequest(ctx, http.MethodPost, "/v1/auth/refresh", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("uds refresh failed (%d): %s", resp.StatusCode, string(b))
	}
	var patch AuthPatch
	if err := json.NewDecoder(resp.Body).Decode(&patch); err != nil {
		return nil, err
	}
	return &patch, nil
}

func (p *ExternalUDSPlugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	raw, _ := json.Marshal(map[string]any{"connection": conn, "credential": cred})
	req, err := p.newRequest(ctx, http.MethodPost, "/v1/catalog/discover", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("uds discover failed (%d): %s", resp.StatusCode, string(b))
	}
	var out struct {
		Models []store.ModelMapping `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

func (p *ExternalUDSPlugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	raw, _ := json.Marshal(map[string]any{"connection": conn, "credential": cred})
	req, err := p.newRequest(ctx, http.MethodPost, "/v1/quota/fetch", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("uds quota failed (%d): %s", resp.StatusCode, string(b))
	}
	var snap store.QuotaSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (p *ExternalUDSPlugin) ExecuteAction(ctx context.Context, conn store.ProviderConnection, action string, params json.RawMessage) (json.RawMessage, error) {
	raw, _ := json.Marshal(map[string]any{"connection": conn, "params": params})
	req, err := p.newRequest(ctx, http.MethodPost, "/v1/actions/"+action, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("uds action %q failed (%d): %s", action, resp.StatusCode, string(b))
	}
	return b, nil
}
