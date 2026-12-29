package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/geminischema"
	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	DefaultCodeAssistBaseURL = "https://cloudcode-pa.googleapis.com"
	DefaultGoogleTokenURL    = "https://oauth2.googleapis.com/token"
)

// Gemini CLI installed-app OAuth client. This is the public client shipped in
// google-gemini/gemini-cli; Google's OAuth docs state that installed-app client
// secrets are not treated as secrets. Environment variables can override it.
const (
	DefaultClientID     = "681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com"
	DefaultClientSecret = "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"
)

func ClientID() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_OAUTH_CLIENT_ID")); v != "" {
		return v
	}
	return DefaultClientID
}

func ClientSecret() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_OAUTH_CLIENT_SECRET")); v != "" {
		return v
	}
	return DefaultClientSecret
}

// Plugin implements Google Gemini Code Assist (`cloudcode-pa.googleapis.com`) native transport:
// wraps Gemini generateContent payloads in the `/v1internal` envelope and unwraps `{response: ...}`
// synchronously on both JSON and SSE responses.
type Plugin struct {
	dialect dialect.Dialect
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{dialect: geminischema.Dialect{Options: geminischema.AntigravityOptions()}}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "gemini",
		Version:     "1.0.0",
		DisplayName: "Google Gemini (Code Assist)",
		Category:    "official",
		Icon:        "gemini",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"gemini-native", "gemini-code-assist"},
		Features:    []string{"native_gemini", "oauth_refresh", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "oauth_pkce", Label: "Google OAuth"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField:        "value",
			ContextKeys:         []string{"refreshToken", "projectId", "clientId", "clientSecret", "expiresAtMs"},
			RequiredContextKeys: []string{"refreshToken"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"gemini"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *Plugin) Dialect() dialect.Dialect { return p.dialect }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "gemini-2.5-pro", UpstreamID: "gemini-2.5-pro", Vendor: "google", Endpoints: []string{"gemini"}, Enabled: true},
		{PublicID: "gemini-2.5-flash", UpstreamID: "gemini-2.5-flash", Vendor: "google", Endpoints: []string{"gemini"}, Enabled: true},
		{PublicID: "gemini-3-pro-preview", UpstreamID: "gemini-3-pro-preview", Vendor: "google", Endpoints: []string{"gemini"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

type codeAssistEnvelope struct {
	Model        string          `json:"model"`
	Project      string          `json:"project,omitempty"`
	UserPromptID string          `json:"user_prompt_id,omitempty"`
	Request      json.RawMessage `json:"request"`
}

func unwrapCodeAssistJSON(body []byte) []byte {
	var env struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(body, &env); err == nil && len(bytes.TrimSpace(env.Response)) > 0 {
		return env.Response
	}
	return body
}

type codeAssistSSEUnwrapper struct{}

func (u *codeAssistSSEUnwrapper) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return []wire.SSEFrame{frame}, nil
	}
	frame.Data = unwrapCodeAssistJSON(trimmed)
	return []wire.SSEFrame{frame}, nil
}

func (u *codeAssistSSEUnwrapper) Flush() ([]wire.SSEFrame, error) { return nil, nil }

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	base := strings.TrimSpace(req.Connection.BaseURL)
	if base == "" {
		base = DefaultCodeAssistBaseURL
	}
	method := "/v1internal:generateContent"
	if req.Stream {
		method = "/v1internal:streamGenerateContent?alt=sse"
	}
	targetURL := httpx.JoinRawURL(base, method)

	projectID := httpx.MapString(req.Credential.Context, "projectId", "project_id", "cloudaicompanionProject")
	if projectID == "" {
		projectID = httpx.SettingsString(req.Connection, "projectId", "project_id")
	}

	wrapped, err := json.Marshal(codeAssistEnvelope{
		Model:        req.UpstreamModelID,
		Project:      projectID,
		UserPromptID: httpx.NewUUIDv4(),
		Request:      json.RawMessage(req.Body),
	})
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(wrapped))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
	httpReq.Header.Set("User-Agent", "google-api-nodejs-client/9.15.1")
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := httpx.DoJSONOrSSE(ctx, "gemini", httpReq, req.Connection.ProxyURL, req.Stream)
	if err != nil {
		return nil, err
	}
	if resp.Stream && resp.StreamBody != nil {
		resp.StreamBody = httpx.WrapSSEStream(resp.StreamBody, &codeAssistSSEUnwrapper{})
		return resp, nil
	}
	resp.Body = unwrapCodeAssistJSON(resp.Body)
	return resp, nil
}

func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("gemini credential missing refreshToken")
	}
	tokenURL := httpx.SettingsString(conn, "tokenUrl")
	if tokenURL == "" {
		tokenURL = DefaultGoogleTokenURL
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
	}
	cid := httpx.MapString(cred.Context, "clientId", "client_id")
	if cid == "" {
		cid = ClientID()
	}
	form.Set("client_id", cid)
	csec := httpx.MapString(cred.Context, "clientSecret", "client_secret")
	if csec == "" {
		csec = ClientSecret()
	}
	form.Set("client_secret", csec)
	tok, err := httpx.PostOAuthForm(ctx, tokenURL, conn.ProxyURL, form)
	if err != nil {
		return nil, err
	}
	return httpx.BuildOAuthAuthPatch(tok), nil
}
