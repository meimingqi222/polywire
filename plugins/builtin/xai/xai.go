package xai

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	xaidialect "github.com/meimingqi222/polywire/proto/dialect/xai"
)

const (
	OfficialAPIBaseURL   = "https://api.x.ai/v1"
	CLIChatProxyBaseURL  = "https://cli-chat-proxy.grok.com/v1"
	DefaultOAuthTokenURL = "https://accounts.x.ai/oauth/token"
	DefaultClientID      = "b1a00492-073a-47ea-816f-4c329264a828"
)

// Plugin implements xAI Grok native Responses & Chat transport with dual endpoint routing
// (cli-chat-proxy.grok.com vs api.x.ai) and namespace/entropy dialect enforcement.
type Plugin struct {
	dialect dialect.Dialect
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{dialect: xaidialect.New()}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "xai",
		Version:     "1.0.0",
		DisplayName: "xAI (Grok)",
		Category:    "official",
		Icon:        "xai",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"xai-native", "xai"},
		Features:    []string{"native_responses", "native_chat", "compact", "oauth_refresh", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "oauth_pkce", Label: "xAI OAuth"},
			{Type: "api_key", Label: "xAI API Key"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField: "value",
			ContextKeys:  []string{"refreshToken", "expiresAtMs", "clientId"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"responses", "chat"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return p.dialect.Traits()
}
func (p *Plugin) Dialect() dialect.Dialect { return p.dialect }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "grok-4", UpstreamID: "grok-4", Vendor: "xai", Endpoints: []string{"responses", "chat"}, Enabled: true},
		{PublicID: "grok-4-fast", UpstreamID: "grok-4-fast", Vendor: "xai", Endpoints: []string{"responses", "chat"}, Enabled: true},
		{PublicID: "grok-code-fast-1", UpstreamID: "grok-code-fast-1", Vendor: "xai", Endpoints: []string{"responses", "chat"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

// ResolveBaseURL selects between cli-chat-proxy.grok.com/v1 and api.x.ai/v1 based on settings.useApi
// and explicit connection.BaseURL (matching copilot-api/src/services/xai/endpoint.ts).
func ResolveBaseURL(conn store.ProviderConnection) string {
	if u := strings.TrimSpace(conn.BaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	if httpx.SettingsBool(conn, "useApi") {
		return OfficialAPIBaseURL
	}
	return CLIChatProxyBaseURL
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	path := "/responses"
	if req.Endpoint == "chat" {
		path = "/chat/completions"
	}
	targetURL := httpx.JoinV1URL(ResolveBaseURL(req.Connection), path)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpx.ApplyBaseHeaders(httpReq.Header, req.Connection, req.Credential)
	if req.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	return httpx.DoJSONOrSSE(ctx, "xai", httpReq, req.Connection.ProxyURL, req.Stream)
}

func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("xai credential missing refreshToken")
	}
	tokenURL := httpx.MapString(cred.Context, "tokenUrl")
	if tokenURL == "" {
		tokenURL = httpx.SettingsString(conn, "tokenUrl", "tokenEndpoint")
	}
	if tokenURL == "" {
		tokenURL = DefaultOAuthTokenURL
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {DefaultClientID},
	}
	if cid := httpx.MapString(cred.Context, "clientId", "client_id"); cid != "" {
		form.Set("client_id", cid)
	}
	tok, err := httpx.PostOAuthForm(ctx, tokenURL, conn.ProxyURL, form)
	if err != nil {
		return nil, err
	}
	return httpx.BuildOAuthAuthPatch(tok), nil
}
