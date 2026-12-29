package minimax

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	DefaultGlobalBaseURL = "https://api.minimax.io/anthropic/v1"
	DefaultCNBaseURL     = "https://api.minimaxi.com/anthropic/v1"
	DefaultUserAgent     = "MiniMax-Code/1.0"
)

// Plugin implements MiniMax Code native Anthropic Messages transport with mandatory Bearer auth
// and synchronous repair of stray `input_json_delta` frames targeting subsequent thinking blocks.
type Plugin struct{}

func New() pluginbus.ProviderPlugin {
	return &Plugin{}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "minimax",
		Version:     "1.0.0",
		DisplayName: "MiniMax Code",
		Category:    "domestic",
		Icon:        "minimax",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"minimax-native", "minimax"},
		Features:    []string{"native_messages", "oauth_refresh", "quota", "cooldown"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "device_flow", Label: "MiniMax Code OAuth 设备码授权"},
			{Type: "api_key", Label: "MiniMax Bearer Token"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField: "value",
			ContextKeys:  []string{"region", "refreshToken", "expiresAtMs"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"messages"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{
		PromptsForJsonObject: true,
	}
}
func (p *Plugin) Dialect() dialect.Dialect { return nil }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "MiniMax-M2.5", UpstreamID: "MiniMax-M2.5", Vendor: "minimax", Endpoints: []string{"messages"}, Enabled: true},
		{PublicID: "MiniMax-M2.1", UpstreamID: "MiniMax-M2.1", Vendor: "minimax", Endpoints: []string{"messages"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

func resolveBaseURL(conn store.ProviderConnection, cred store.ApiCredential) string {
	if u := strings.TrimSpace(conn.BaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	region := strings.ToLower(httpx.SettingsString(conn, "region"))
	if region == "" {
		region = strings.ToLower(httpx.MapString(cred.Context, "region"))
	}
	if region == "cn" || region == "china" {
		return DefaultCNBaseURL
	}
	return DefaultGlobalBaseURL
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	targetURL := httpx.JoinV1URL(resolveBaseURL(req.Connection, req.Credential), "/messages")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// MiniMax Messages endpoint strictly requires Authorization: Bearer (x-api-key returns 401).
	if req.Credential.Value != "" {
		httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
	}
	ver := "2023-06-01"
	if req.ForwardedHeaders != nil && req.ForwardedHeaders.Get("anthropic-version") != "" {
		ver = req.ForwardedHeaders.Get("anthropic-version")
	}
	httpReq.Header.Set("anthropic-version", ver)
	httpReq.Header.Set("User-Agent", DefaultUserAgent)
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := httpx.DoJSONOrSSE(ctx, "minimax", httpReq, req.Connection.ProxyURL, req.Stream)
	if err != nil {
		return nil, err
	}
	if resp.Stream && resp.StreamBody != nil {
		resp.StreamBody = httpx.WrapSSEStream(resp.StreamBody, NewToolArgsRepairTransformer())
	}
	return resp, nil
}

// OAuthMessagesBaseURL returns the MiniMax Code subscription Messages endpoint for a region (cn/en).
func OAuthMessagesBaseURL(region string) string {
	if NormalizeRegion(region) == "en" {
		return "https://agent.minimax.io/mavis/api/v1/llm/v1"
	}
	return "https://agent.minimax.cn/mavis/api/v1/llm/v1"
}

// AccountOAuthBaseURL returns the MiniMax account OAuth host for a region (cn/en).
func AccountOAuthBaseURL(region string) string {
	if NormalizeRegion(region) == "en" {
		return "https://account.minimax.io"
	}
	return "https://account.minimax.cn"
}

func NormalizeRegion(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "en", "global", "intl", "io", "international", "overseas":
		return "en"
	default:
		return "cn"
	}
}

// RefreshAuth rotates MiniMax OAuth tokens (RFC 6749 refresh_token grant, rotating refresh token).
func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("minimax credential missing refreshToken")
	}
	region := httpx.MapString(cred.Context, "region")
	if region == "" {
		region = httpx.SettingsString(conn, "region")
	}
	region = NormalizeRegion(region)
	tokenURL := httpx.MapString(cred.Context, "tokenUrl")
	if tokenURL == "" {
		tokenURL = AccountOAuthBaseURL(region) + "/oauth2/token"
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {"mcode-public"},
		"scope":         {"agent.default"},
		"audience":      {"agent-backend"},
	}
	tok, err := httpx.PostOAuthForm(ctx, tokenURL, conn.ProxyURL, form)
	if err != nil {
		return nil, err
	}
	patch := httpx.BuildOAuthAuthPatch(tok)
	if tok.RefreshToken == "" {
		patch.ContextPatch["refreshToken"] = refreshTok
	}
	return patch, nil
}

// ToolArgsRepairTransformer is a synchronous, goroutine-free port of copilot-api's
// `repairMinimaxToolArguments`: holds `content_block_stop` of a `tool_use` block while a
// subsequent `thinking` block streams, moving stray `input_json_delta` chunks back onto
// the tool's index before releasing the tool's `content_block_stop`.
type ToolArgsRepairTransformer struct {
	blockTypes   map[int]string
	hasToolIndex bool
	toolIndex    int
	held         []wire.SSEFrame
	moved        []wire.SSEFrame
}

func NewToolArgsRepairTransformer() *ToolArgsRepairTransformer {
	return &ToolArgsRepairTransformer{
		blockTypes: make(map[int]string),
	}
}

func (t *ToolArgsRepairTransformer) release() []wire.SSEFrame {
	if len(t.moved) == 0 && len(t.held) == 0 {
		return nil
	}
	out := make([]wire.SSEFrame, 0, len(t.moved)+len(t.held))
	out = append(out, t.moved...)
	out = append(out, t.held...)
	t.moved = nil
	t.held = nil
	return out
}

func rewriteFrameIndex(frame wire.SSEFrame, rawObj map[string]any, newIndex int) wire.SSEFrame {
	rawObj["index"] = newIndex
	if b, err := json.Marshal(rawObj); err == nil {
		frame.Data = b
	}
	return frame
}

func (t *ToolArgsRepairTransformer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	if len(bytes.TrimSpace(frame.Data)) == 0 {
		out := t.release()
		return append(out, frame), nil
	}
	var rawObj map[string]any
	if err := json.Unmarshal(frame.Data, &rawObj); err != nil {
		out := t.release()
		return append(out, frame), nil
	}

	evType, _ := rawObj["type"].(string)
	idx := -1
	if f, ok := rawObj["index"].(float64); ok {
		idx = int(f)
	}
	deltaType := ""
	if d, ok := rawObj["delta"].(map[string]any); ok {
		deltaType, _ = d["type"].(string)
	}
	cbType := ""
	if cb, ok := rawObj["content_block"].(map[string]any); ok {
		cbType, _ = cb["type"].(string)
	}

	strayArgs := evType == "content_block_delta" &&
		deltaType == "input_json_delta" &&
		t.blockTypes[idx] != "tool_use" &&
		t.hasToolIndex

	if len(t.held) > 0 {
		if strayArgs {
			t.moved = append(t.moved, rewriteFrameIndex(frame, rawObj, t.toolIndex))
			return nil, nil
		}
		if evType == "content_block_start" && cbType == "thinking" {
			t.blockTypes[idx] = "thinking"
			t.held = append(t.held, frame)
			return nil, nil
		}
		if evType == "ping" || (evType == "content_block_delta" && t.blockTypes[idx] == "thinking") {
			t.held = append(t.held, frame)
			return nil, nil
		}
		if evType == "content_block_stop" && t.blockTypes[idx] == "thinking" {
			t.held = append(t.held, frame)
			return t.release(), nil
		}
		out := t.release()
		next, err := t.processCurrent(frame, rawObj, evType, idx, cbType, strayArgs)
		return append(out, next...), err
	}

	return t.processCurrent(frame, rawObj, evType, idx, cbType, strayArgs)
}

func (t *ToolArgsRepairTransformer) processCurrent(
	frame wire.SSEFrame,
	rawObj map[string]any,
	evType string,
	idx int,
	cbType string,
	strayArgs bool,
) ([]wire.SSEFrame, error) {
	if evType == "content_block_start" {
		if cbType == "" {
			cbType = "text"
		}
		t.blockTypes[idx] = cbType
		if cbType == "tool_use" {
			t.toolIndex = idx
			t.hasToolIndex = true
		}
		return []wire.SSEFrame{frame}, nil
	}
	if strayArgs {
		return []wire.SSEFrame{rewriteFrameIndex(frame, rawObj, t.toolIndex)}, nil
	}
	if evType == "content_block_stop" && t.blockTypes[idx] == "tool_use" {
		t.held = append(t.held, frame)
		return nil, nil
	}
	return []wire.SSEFrame{frame}, nil
}

func (t *ToolArgsRepairTransformer) Flush() ([]wire.SSEFrame, error) {
	return t.release(), nil
}
