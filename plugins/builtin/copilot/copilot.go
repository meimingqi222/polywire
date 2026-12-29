package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	copilotdialect "github.com/meimingqi222/polywire/proto/dialect/copilot"
)

const (
	CopilotVersion       = "0.26.7"
	DefaultVSCodeVersion = "1.104.3"
	APIVersion           = "2025-04-01"
	GitHubAPIBaseURL     = "https://api.github.com"
	GitHubClientID       = "Iv1.b507a08c87ecfe98"
)

// Plugin implements GitHub Copilot native transport, token exchange, and model discovery.
type Plugin struct {
	dialect dialect.Dialect
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{dialect: copilotdialect.New()}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "copilot",
		Version:     "1.0.0",
		DisplayName: "GitHub Copilot",
		Category:    "official",
		Icon:        "copilot",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"copilot-native", "copilot"},
		Features:    []string{"native_chat", "native_messages", "native_responses", "embeddings", "oauth_refresh", "model_discovery", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "device_flow", Label: "GitHub Device Flow"},
			{Type: "api_key", Label: "GitHub Token"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField:        "value",
			ContextKeys:         []string{"githubToken", "accountType", "vsCodeVersion", "expiresAtMs"},
			RequiredContextKeys: []string{"githubToken"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string {
	return []string{"chat", "messages", "responses", "embeddings"}
}
func (p *Plugin) TranslationTraits() dialect.TranslationTraits { return dialect.TranslationTraits{} }
func (p *Plugin) Dialect() dialect.Dialect                     { return p.dialect }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "gpt-4o", UpstreamID: "gpt-4o", Vendor: "openai", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "claude-sonnet-4.5", UpstreamID: "claude-sonnet-4.5", Vendor: "anthropic", Endpoints: []string{"chat", "messages"}, Enabled: true},
		{PublicID: "gpt-5.4", UpstreamID: "gpt-5.4", Vendor: "openai", Endpoints: []string{"responses", "chat"}, Enabled: true},
	}
}

func resolveBaseURL(conn store.ProviderConnection, cred store.ApiCredential) string {
	if u := strings.TrimSpace(conn.BaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	acctType := httpx.SettingsString(conn, "accountType")
	if acctType == "" {
		acctType = httpx.MapString(cred.Context, "accountType")
	}
	switch strings.ToLower(acctType) {
	case "business", "enterprise":
		return fmt.Sprintf("https://api.%s.githubcopilot.com", strings.ToLower(acctType))
	default:
		return "https://api.githubcopilot.com"
	}
}

func applyCopilotHeaders(dst http.Header, conn store.ProviderConnection, cred store.ApiCredential, hasVision bool, initiator string) {
	vsVer := httpx.SettingsString(conn, "vsCodeVersion")
	if vsVer == "" {
		vsVer = httpx.MapString(cred.Context, "vsCodeVersion")
	}
	if vsVer == "" {
		vsVer = DefaultVSCodeVersion
	}
	dst.Set("Content-Type", "application/json")
	dst.Set("Authorization", "Bearer "+cred.Value)
	dst.Set("copilot-integration-id", "vscode-chat")
	dst.Set("editor-version", "vscode/"+vsVer)
	dst.Set("editor-plugin-version", "copilot-chat/"+CopilotVersion)
	dst.Set("user-agent", "GitHubCopilotChat/"+CopilotVersion)
	dst.Set("openai-intent", "conversation-panel")
	dst.Set("x-github-api-version", APIVersion)
	dst.Set("x-request-id", httpx.NewUUIDv4())
	dst.Set("x-vscode-user-agent-library-version", "electron-fetch")
	if hasVision {
		dst.Set("copilot-vision-request", "true")
	}
	if initiator != "" {
		dst.Set("X-Initiator", initiator)
	}
	for k, v := range conn.Headers {
		dst.Set(k, v)
	}
}

func detectVisionPayload(body []byte) bool {
	return bytes.Contains(body, []byte(`"image_url"`)) || bytes.Contains(body, []byte(`"input_image"`)) || bytes.Contains(body, []byte(`"type":"image"`))
}

func detectInitiator(endpoint string, body []byte, fwd http.Header) string {
	if fwd != nil {
		if x := strings.TrimSpace(fwd.Get("X-Initiator")); x != "" {
			return x
		}
	}
	// If the conversation already contains assistant/tool turns, mark as agent turn
	if bytes.Contains(body, []byte(`"role":"assistant"`)) || bytes.Contains(body, []byte(`"role":"tool"`)) || bytes.Contains(body, []byte(`"type":"tool_result"`)) || bytes.Contains(body, []byte(`"type":"function_call_output"`)) {
		return "agent"
	}
	_ = endpoint
	return "user"
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	path := "/chat/completions"
	switch req.Endpoint {
	case "messages":
		path = "/v1/messages"
	case "responses":
		path = "/responses"
	case "embeddings":
		path = "/embeddings"
	}
	targetURL := httpx.JoinRawURL(resolveBaseURL(req.Connection, req.Credential), path)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	applyCopilotHeaders(httpReq.Header, req.Connection, req.Credential, detectVisionPayload(req.Body), detectInitiator(req.Endpoint, req.Body, req.ForwardedHeaders))
	if req.Endpoint == "messages" {
		ver := "2023-06-01"
		if req.ForwardedHeaders != nil && req.ForwardedHeaders.Get("anthropic-version") != "" {
			ver = req.ForwardedHeaders.Get("anthropic-version")
		}
		httpReq.Header.Set("anthropic-version", ver)
	}
	return httpx.DoJSONOrSSE(ctx, "copilot", httpReq, req.Connection.ProxyURL, req.Stream)
}

// RefreshAuth exchanges the stored GitHub token for a fresh short-lived GitHub Copilot JWT.
func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	ghToken := httpx.MapString(cred.Context, "githubToken", "github_token")
	if ghToken == "" {
		return nil, fmt.Errorf("copilot credential missing githubToken in context")
	}
	ghBase := httpx.SettingsString(conn, "githubApiBaseUrl")
	if ghBase == "" {
		ghBase = GitHubAPIBaseURL
	}
	url := httpx.JoinRawURL(ghBase, "/copilot_internal/v2/token")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	vsVer := httpx.MapString(cred.Context, "vsCodeVersion")
	if vsVer == "" {
		vsVer = DefaultVSCodeVersion
	}
	req.Header.Set("Authorization", "token "+ghToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("editor-version", "vscode/"+vsVer)
	req.Header.Set("editor-plugin-version", "copilot-chat/"+CopilotVersion)
	req.Header.Set("user-agent", "GitHubCopilotChat/"+CopilotVersion)
	req.Header.Set("x-github-api-version", APIVersion)

	resp, err := httpx.DoJSONOrSSE(ctx, "copilot-auth", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"` // Unix seconds
		RefreshIn int64  `json:"refresh_in"` // seconds
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return nil, fmt.Errorf("decode copilot token response: %w", err)
	}
	if parsed.Token == "" {
		return nil, fmt.Errorf("copilot token exchange returned empty token")
	}
	var expMs int64
	if parsed.ExpiresAt > 0 {
		expMs = parsed.ExpiresAt * 1000
	} else if parsed.RefreshIn > 0 {
		expMs = time.Now().Add(time.Duration(parsed.RefreshIn) * time.Second).UnixMilli()
	} else {
		expMs = time.Now().Add(25 * time.Minute).UnixMilli()
	}
	ready := store.StatusReady
	return &pluginbus.AuthPatch{
		CredentialValue: &parsed.Token,
		ExpiresAtMs:     &expMs,
		Status:          &ready,
	}, nil
}

func (p *Plugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	url := httpx.JoinRawURL(resolveBaseURL(conn, cred), "/models")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	applyCopilotHeaders(req.Header, conn, cred, false, "")
	resp, err := httpx.DoJSONOrSSE(ctx, "copilot", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var body struct {
		Data []struct {
			ID                 string   `json:"id"`
			Name               string   `json:"name"`
			Vendor             string   `json:"vendor"`
			ModelPickerEnabled *bool    `json:"model_picker_enabled"`
			SupportedEndpoints []string `json:"supported_endpoints"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, err
	}
	out := make([]store.ModelMapping, 0, len(body.Data))
	for _, m := range body.Data {
		if m.ID == "" {
			continue
		}
		eps := normalizeCopilotEndpoints(m.SupportedEndpoints)
		out = append(out, store.ModelMapping{
			PublicID:      m.ID,
			UpstreamID:    m.ID,
			Name:          m.Name,
			Vendor:        m.Vendor,
			Endpoints:     eps,
			Enabled:       true,
			PickerEnabled: m.ModelPickerEnabled,
		})
	}
	return out, nil
}

func normalizeCopilotEndpoints(raw []string) []string {
	if len(raw) == 0 {
		return []string{"chat"}
	}
	var out []string
	seen := make(map[string]bool)
	for _, ep := range raw {
		var mapped string
		switch strings.TrimSpace(ep) {
		case "/chat/completions", "chat":
			mapped = "chat"
		case "/v1/messages", "/messages", "messages":
			mapped = "messages"
		case "/responses", "responses":
			mapped = "responses"
		case "/embeddings", "embeddings":
			mapped = "embeddings"
		}
		if mapped != "" && !seen[mapped] {
			seen[mapped] = true
			out = append(out, mapped)
		}
	}
	if len(out) == 0 {
		return []string{"chat"}
	}
	return out
}
