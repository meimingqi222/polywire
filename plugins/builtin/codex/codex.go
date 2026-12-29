package codex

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
	codexdialect "github.com/meimingqi222/polywire/proto/dialect/codex"
)

const (
	DefaultAPIBaseURL = "https://chatgpt.com/backend-api/codex"
	DefaultTokenURL   = "https://auth.openai.com/oauth/token"
	ClientID          = "app_EMoamEEZ73f0CkXaXp7hrann"
	ClientVersion     = "0.154.0"
	DefaultOriginator = "codex-tui"
)

// Plugin implements ChatGPT Codex OAuth Responses transport and token refresh.
type Plugin struct {
	dialect dialect.Dialect
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{dialect: codexdialect.New()}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "codex",
		Version:     "1.0.0",
		DisplayName: "OpenAI Codex (ChatGPT OAuth)",
		Category:    "official",
		Icon:        "codex",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"codex-native", "codex"},
		Features:    []string{"native_responses", "compact", "oauth_refresh", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "oauth_pkce", Label: "OpenAI Codex OAuth"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField:        "value",
			ContextKeys:         []string{"refreshToken", "accountId", "chatgptAccountId", "expiresAtMs"},
			RequiredContextKeys: []string{"refreshToken"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"responses"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return p.dialect.Traits()
}
func (p *Plugin) Dialect() dialect.Dialect { return p.dialect }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	efforts := []string{"low", "medium", "high", "xhigh"}
	return []store.ModelMapping{
		{PublicID: "gpt-5.4", UpstreamID: "gpt-5.4", Vendor: "openai", Endpoints: []string{"responses"}, Efforts: efforts, Enabled: true},
		{PublicID: "gpt-5.3-codex", UpstreamID: "gpt-5.3-codex", Vendor: "openai", Endpoints: []string{"responses"}, Efforts: efforts, Enabled: true},
		{PublicID: "gpt-5.2-codex", UpstreamID: "gpt-5.2-codex", Vendor: "openai", Endpoints: []string{"responses"}, Efforts: efforts, Enabled: true},
		{PublicID: "gpt-5.1-codex-max", UpstreamID: "gpt-5.1-codex-max", Vendor: "openai", Endpoints: []string{"responses"}, Efforts: efforts, Enabled: true},
		{PublicID: "gpt-5.1-codex-mini", UpstreamID: "gpt-5.1-codex-mini", Vendor: "openai", Endpoints: []string{"responses"}, Efforts: []string{"medium", "high"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	base := strings.TrimSpace(req.Connection.BaseURL)
	if base == "" {
		base = DefaultAPIBaseURL
	}
	targetURL := httpx.JoinRawURL(base, "/responses")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
	httpReq.Header.Set("Originator", DefaultOriginator)
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", DefaultOriginator, ClientVersion))
	if req.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}

	accountID := httpx.MapString(req.Credential.Context, "chatgptAccountId", "accountId", "chatgpt_account_id")
	if accountID == "" {
		accountID = httpx.SettingsString(req.Connection, "chatgptAccountId", "accountId")
	}
	if accountID != "" {
		httpReq.Header.Set("Chatgpt-Account-Id", accountID)
	}

	sessionID := ""
	if req.ForwardedHeaders != nil {
		sessionID = strings.TrimSpace(req.ForwardedHeaders.Get("session-id"))
		if sessionID == "" {
			sessionID = strings.TrimSpace(req.ForwardedHeaders.Get("x-session-id"))
		}
	}
	if sessionID == "" {
		sessionID = httpx.NewUUIDv4()
	}
	httpReq.Header.Set("session-id", sessionID)
	httpReq.Header.Set("thread-id", sessionID)

	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}
	return httpx.DoJSONOrSSE(ctx, "codex", httpReq, req.Connection.ProxyURL, req.Stream)
}

func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("codex credential missing refreshToken")
	}
	tokenURL := httpx.SettingsString(conn, "tokenUrl")
	if tokenURL == "" {
		tokenURL = DefaultTokenURL
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {ClientID},
	}
	tok, err := httpx.PostOAuthForm(ctx, tokenURL, conn.ProxyURL, form)
	if err != nil {
		return nil, err
	}
	return httpx.BuildOAuthAuthPatch(tok), nil
}
