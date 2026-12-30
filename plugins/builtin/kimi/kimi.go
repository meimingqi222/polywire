package kimi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
)

const (
	DefaultAPIBaseURL       = "https://api.kimi.com/coding"
	DefaultGlobalAPIBaseURL = "https://api.kimi.ai/coding"
	DefaultTokenURL         = "https://auth.kimi.com/api/oauth/token"
	DefaultUserAgent        = "KimiCLI/1.0"
	DefaultClientID         = "17e5f671-d194-4dfb-9706-5516cb48c098"
)

// NormalizeRegion maps region aliases to "cn" (default) or "global".
func NormalizeRegion(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "global", "intl", "international", "overseas", "ai":
		return "global"
	default:
		return "cn"
	}
}

// APIBaseURLForRegion returns the Kimi Coding API root for the selected site.
func APIBaseURLForRegion(region string) string {
	if NormalizeRegion(region) == "global" {
		return DefaultGlobalAPIBaseURL
	}
	return DefaultAPIBaseURL
}

// ResolveBaseURL picks the connection base URL, falling back to the selected
// region (settings or credential context) when no explicit BaseURL is set.
func ResolveBaseURL(conn store.ProviderConnection, cred store.ApiCredential) string {
	if base := strings.TrimSpace(conn.BaseURL); base != "" {
		return base
	}
	region := httpx.SettingsString(conn, "region")
	if region == "" {
		region = httpx.MapString(cred.Context, "region")
	}
	return APIBaseURLForRegion(region)
}

// DeviceHeaders returns the Kimi CLI device fingerprint headers required by auth.kimi.com.
func DeviceHeaders(deviceID string) map[string]string {
	if deviceID == "" {
		deviceID = httpx.NewUUIDv4()
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "unknown"
	}
	return map[string]string{
		"X-Msh-Platform":     "kimi_cli",
		"X-Msh-Version":      "1.10.6",
		"X-Msh-Device-Name":  host,
		"X-Msh-Device-Model": runtime.GOOS + " " + runtime.GOARCH,
		"X-Msh-Device-Id":    deviceID,
	}
}

// Plugin implements Kimi Coding native Chat Completions transport and OAuth refresh.
type Plugin struct{}

func New() pluginbus.ProviderPlugin {
	return &Plugin{}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "kimi",
		Version:     "1.0.0",
		DisplayName: "Kimi Code (Moonshot)",
		Category:    "domestic",
		Icon:        "kimi",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"kimi-native", "kimi"},
		Features:    []string{"native_chat", "oauth_refresh", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "device_flow", Label: "Kimi Code 设备码授权"},
			{Type: "api_key", Label: "Kimi Coding API Key"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField: "value",
			ContextKeys:  []string{"refreshToken", "clientId", "expiresAtMs"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"chat"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *Plugin) Dialect() dialect.Dialect { return nil }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "kimi-for-coding", UpstreamID: "kimi-for-coding", Vendor: "moonshot", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "kimi-k2.5", UpstreamID: "kimi-k2.5", Vendor: "moonshot", Endpoints: []string{"chat"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	base := ResolveBaseURL(req.Connection, req.Credential)
	targetURL := httpx.JoinV1URL(base, "/chat/completions")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
	httpReq.Header.Set("User-Agent", DefaultUserAgent)
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}
	return httpx.DoJSONOrSSE(ctx, "kimi", httpReq, req.Connection.ProxyURL, req.Stream)
}

func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("kimi credential missing refreshToken")
	}
	tokenURL := httpx.MapString(cred.Context, "tokenUrl")
	if tokenURL == "" {
		tokenURL = httpx.SettingsString(conn, "tokenUrl")
	}
	if tokenURL == "" {
		tokenURL = DefaultTokenURL
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {DefaultClientID},
	}
	if cid := httpx.MapString(cred.Context, "clientId", "client_id"); cid != "" {
		form.Set("client_id", cid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	for k, v := range DeviceHeaders(httpx.MapString(cred.Context, "deviceId")) {
		req.Header.Set(k, v)
	}
	var tok *httpx.OAuthTokenResponse
	// Reuse PostOAuthForm semantics with device headers via custom transport-free request.
	client, err := httpx.ClientForProxy(conn.ProxyURL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("kimi oauth refresh HTTP %d: %s", resp.StatusCode, string(body))
	}
	tok = &httpx.OAuthTokenResponse{}
	if err := json.Unmarshal(body, tok); err != nil || tok.AccessToken == "" {
		return nil, fmt.Errorf("kimi oauth refresh invalid response: %w", err)
	}
	patch := httpx.BuildOAuthAuthPatch(tok)
	if tok.RefreshToken == "" {
		patch.ContextPatch["refreshToken"] = refreshTok
	}
	return patch, nil
}
