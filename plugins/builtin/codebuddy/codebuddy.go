package codebuddy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/openaicompat"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	DefaultCNBaseURL        = "https://copilot.tencent.com/v2"
	DefaultCNDomain         = "www.codebuddy.cn"
	DefaultWorkBuddyBaseURL = "https://www.workbuddy.ai/v2"
	DefaultWorkBuddyDomain  = "www.workbuddy.ai"
	UserAgent               = "CLI/2.148.0 CodeBuddy/2.148.0"
	Product                 = "SaaS"
	IDEVersion              = "2.148.0"
	StainlessPkgVersion     = "6.25.0"
	ConversationIDSalt      = "codebuddy-conversation-v1"
)

// isWorkBuddyConnection reports whether a connection belongs to Tencent's
// international WorkBuddy service (workbuddy.ai) rather than CodeBuddy CN.
func isWorkBuddyConnection(conn store.ProviderConnection) bool {
	return conn.Protocol == "workbuddy-native" || strings.EqualFold(conn.PluginID, "workbuddy")
}

// Plugin implements Tencent CodeBuddy / CodeBuddy CN native Chat & Messages transport:
// - JWT `sub` -> `X-User-Id` extraction + CLI 2.148.0 headers
// - Deterministic X-Conversation-ID across turns/restarts (preserves upstream prompt cache)
// - Ensures messages[0].role == "system"
// - /v2/chat/completions -> /console/chat/completions fallback on channel-check rejection (11128)
// - Forced stream=true upstream + local SSE aggregation for non-streaming clients
// - Custom /v2/plugin/auth/token/refresh OAuth refresher
type Plugin struct {
	dialect dialect.Dialect
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{dialect: openaicompat.New()}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "codebuddy",
		Version:     "1.0.0",
		DisplayName: "CodeBuddy / CodeBuddy CN",
		Category:    "domestic",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"codebuddy-native", "codebuddy-cn-native"},
		Features:    []string{"native_chat", "native_messages", "oauth_refresh", "cooldown", "quota", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "device_flow", Label: "浏览器 OAuth 授权"},
			{Type: "api_key", Label: "CodeBuddy JWT / API Key"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField: "value",
			ContextKeys:  []string{"refreshToken", "expiresAtMs"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"chat", "messages"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return p.dialect.Traits()
}
func (p *Plugin) Dialect() dialect.Dialect { return p.dialect }
func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "fast-model", UpstreamID: "fast-model", Vendor: "tencent", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "balanced-model", UpstreamID: "balanced-model", Vendor: "tencent", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "deep-model", UpstreamID: "deep-model", Vendor: "tencent", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "deepseek-v4.1-flash", UpstreamID: "deepseek-v4.1-flash", Vendor: "DeepSeek", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "kimi-k3.2-flash", UpstreamID: "kimi-k3.2-flash", Vendor: "Moonshot", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "minimax-m4", UpstreamID: "minimax-m4", Vendor: "MiniMax", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "qwen4-max", UpstreamID: "qwen4-max", Vendor: "Qwen", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "glm-5.4", UpstreamID: "glm-5.4", Vendor: "Zhipu", Endpoints: []string{"chat"}, Enabled: true},
	}
}

// DiscoverModels fetches the account's model catalog from CodeBuddy's config endpoints
// (/v3/config first, then the personal models endpoints). Falls back to a static list on failure.
func (p *Plugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	base := ResolveBaseURL(conn)
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return p.FallbackModels(), nil
	}
	origin := u.Scheme + "://" + u.Host
	host := strings.ToLower(u.Hostname())
	isCN := strings.HasSuffix(host, "codebuddy.cn") || strings.HasSuffix(host, "workbuddy.cn") || strings.Contains(host, "tencent.com")
	ua := "WorkBuddy/5.5.4 WorkBuddy/5.5.4 CLI/2.137.1"
	if !isCN {
		ua = "WorkBuddy/5.5.4 WorkBuddy AI/5.5.4 CLI/2.137.1"
	}
	paths := []string{"/v3/config"}
	if isCN {
		paths = append(paths, "/console/enterprises/personal/models")
	} else {
		paths = append(paths, "/v2/enterprises/personal/models", "/console/enterprises/personal/models")
	}
	for _, path := range paths {
		if models := p.discoverCodebuddyModelsAt(ctx, conn, cred, origin+path, ua, isCN); len(models) > 0 {
			return models, nil
		}
	}
	return p.FallbackModels(), nil
}

func (p *Plugin) discoverCodebuddyModelsAt(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential, targetURL, ua string, isCN bool) []store.ModelMapping {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil
	}
	buildHeaders(httpReq.Header, conn, cred, "")
	httpReq.Header.Set("User-Agent", ua)
	resp, err := httpx.DoJSONOrSSE(ctx, "codebuddy-discover", httpReq, conn.ProxyURL, false)
	if err != nil {
		return nil
	}
	var env struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(resp.Body, &env) != nil || (env.Code != 0 && env.Code != 200) || len(env.Data) == 0 {
		return nil
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(env.Data, &data) != nil {
		return nil
	}
	// Optional CLI agent allow-list.
	var cliIDs map[string]bool
	if agentsRaw, ok := data["agents"]; ok {
		var agents []struct {
			Name   string   `json:"name"`
			Models []string `json:"models"`
		}
		if json.Unmarshal(agentsRaw, &agents) == nil {
			for _, a := range agents {
				if a.Name == "cli" && len(a.Models) > 0 {
					cliIDs = map[string]bool{}
					for _, id := range a.Models {
						cliIDs[id] = true
					}
				}
			}
		}
	}
	modelsRaw, ok := data["models"]
	if !ok {
		// Some personal-model endpoints return the array directly as data.
		if strings.HasPrefix(strings.TrimSpace(string(env.Data)), "[") {
			modelsRaw = env.Data
		} else {
			return nil
		}
	}
	var entries []json.RawMessage
	if json.Unmarshal(modelsRaw, &entries) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []store.ModelMapping
	for _, rawEntry := range entries {
		id := ""
		var str string
		if json.Unmarshal(rawEntry, &str) == nil {
			id = strings.TrimSpace(str)
		} else {
			var obj struct {
				ID              string   `json:"id"`
				Name            string   `json:"name"`
				Disabled        bool     `json:"disabled"`
				Tags            []string `json:"tags"`
				MaxOutputTokens int      `json:"maxOutputTokens"`
			}
			if json.Unmarshal(rawEntry, &obj) != nil || obj.Disabled {
				continue
			}
			id = strings.TrimSpace(obj.ID)
			for _, tag := range obj.Tags {
				tl := strings.ToLower(strings.TrimSpace(tag))
				if tl == "text-to-image" || tl == "image-to-image" {
					id = ""
					break
				}
			}
			if isCN && id != "" {
				low := strings.ToLower(id)
				if strings.HasPrefix(low, "nes-") || strings.HasPrefix(low, "completion-") || strings.HasPrefix(low, "codewise-") || (obj.MaxOutputTokens > 0 && obj.MaxOutputTokens <= 256) {
					id = ""
				}
			}
		}
		if id == "" || id == "default" || seen[id] {
			continue
		}
		if cliIDs != nil && !cliIDs[id] && !strings.HasPrefix(id, "custom:") {
			continue
		}
		seen[id] = true
		endpoints := codebuddyEndpointsFor(isCN, id)
		out = append(out, store.ModelMapping{
			PublicID:   id,
			UpstreamID: id,
			Vendor:     codebuddyVendor(id),
			Endpoints:  endpoints,
			Enabled:    true,
		})
	}
	return out
}

func codebuddyEndpointsFor(isCN bool, id string) []string {
	if isCN && strings.HasPrefix(strings.ToLower(id), "claude-") {
		return []string{"messages"}
	}
	return []string{"chat"}
}

func codebuddyVendor(id string) string {
	low := strings.ToLower(id)
	switch {
	case strings.HasPrefix(low, "deepseek"):
		return "DeepSeek"
	case strings.HasPrefix(low, "minimax"):
		return "MiniMax"
	case strings.HasPrefix(low, "glm-"):
		return "Zhipu"
	case strings.HasPrefix(low, "kimi-"):
		return "Moonshot"
	case strings.HasPrefix(low, "hy") || strings.HasPrefix(low, "hunyuan"):
		return "Tencent"
	case strings.HasPrefix(low, "qwen"):
		return "Qwen"
	case strings.HasPrefix(low, "claude-"):
		return "anthropic"
	default:
		return "codebuddy"
	}
}

// ResolveBaseURL normalizes connection.BaseURL to include a single /v2 suffix.
func ResolveBaseURL(conn store.ProviderConnection) string {
	raw := strings.TrimSpace(conn.BaseURL)
	if raw == "" {
		if isWorkBuddyConnection(conn) {
			raw = DefaultWorkBuddyBaseURL
		} else {
			raw = DefaultCNBaseURL
		}
	}
	base := strings.TrimRight(raw, "/")
	if strings.HasSuffix(base, "/v2") || strings.HasSuffix(base, "/v1") {
		return base
	}
	return base + "/v2"
}

// ResolveChatURLs returns primary /v2/chat/completions and fallback /console/chat/completions.
func ResolveChatURLs(conn store.ProviderConnection) []string {
	base := ResolveBaseURL(conn)
	primary := base + "/chat/completions"
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return []string{primary}
	}
	return []string{primary, u.Scheme + "://" + u.Host + "/console/chat/completions"}
}

// IsChannelCheckError returns true ONLY when upstream fails with CodeBuddy channel verification
// (code 11128 / 11-128 + channel-check wording), NOT content moderation blocks.
func IsChannelCheckError(body string) bool {
	lower := strings.ToLower(body)
	hasCode := strings.Contains(lower, "11128") || strings.Contains(lower, "11-128")
	if !hasCode {
		return false
	}
	return strings.Contains(lower, "channel") ||
		strings.Contains(lower, "official client") ||
		strings.Contains(body, "渠道校验")
}

// ExtractJWTSub extracts `sub` from an unverified JWT payload for X-User-Id.
func ExtractJWTSub(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return ""
	}
	return claims.Sub
}

// EnsureFirstSystemMessage prepends a neutral system message if messages[0].role != "system"
// (required by CodeBuddy passthrough backend; otherwise fails with 11128).
func EnsureFirstSystemMessage(rawBody []byte) ([]byte, error) {
	var top map[string]any
	if err := json.Unmarshal(rawBody, &top); err != nil {
		return nil, err
	}
	msgs, ok := top["messages"].([]any)
	if !ok {
		return rawBody, nil
	}
	needSystem := true
	if len(msgs) > 0 {
		if m0, ok := msgs[0].(map[string]any); ok {
			if role, _ := m0["role"].(string); role == "system" {
				needSystem = false
			}
		}
	}
	if needSystem {
		sysMsg := map[string]any{"role": "system", "content": "You are a helpful assistant."}
		top["messages"] = append([]any{sysMsg}, msgs...)
	}
	top["stream"] = true
	return json.Marshal(top)
}

func resolveDomain(conn store.ProviderConnection) string {
	for k, v := range conn.Headers {
		if strings.EqualFold(k, "x-domain") && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if raw := strings.TrimSpace(conn.BaseURL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			host := strings.ToLower(u.Hostname())
			if strings.HasSuffix(host, "workbuddy.cn") || strings.HasSuffix(host, "codebuddy.cn") || strings.Contains(host, "tencent.com") {
				return DefaultCNDomain
			}
		}
	}
	if isWorkBuddyConnection(conn) {
		return DefaultWorkBuddyDomain
	}
	return DefaultCNDomain
}

func deriveConversationID(connID, model string) string {
	sum := sha256.Sum256([]byte(ConversationIDSalt + ":" + connID + ":" + model))
	h := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func buildHeaders(dst http.Header, conn store.ProviderConnection, cred store.ApiCredential, model string) {
	domain := resolveDomain(conn)
	origin := "https://" + domain
	isCN := strings.HasSuffix(strings.ToLower(domain), "codebuddy.cn") || strings.HasSuffix(strings.ToLower(domain), "workbuddy.cn") || strings.Contains(strings.ToLower(domain), "tencent.com")

	dst.Set("Content-Type", "application/json")
	dst.Set("Accept", "application/json")
	dst.Set("Authorization", "Bearer "+cred.Value)
	dst.Set("User-Agent", UserAgent)
	dst.Set("Origin", origin)
	dst.Set("Referer", origin+"/")
	if isCN {
		dst.Set("Accept-Language", "zh-CN")
	} else {
		dst.Set("Accept-Language", "en-US")
	}
	dst.Set("X-Domain", domain)
	dst.Set("X-Product", Product)
	dst.Set("X-IDE-Version", IDEVersion)
	dst.Set("X-Requested-With", "XMLHttpRequest")
	dst.Set("X-Request-Id", httpx.NewUUIDv4())
	dst.Set("X-Conversation-ID", deriveConversationID(conn.ID, model))
	dst.Set("X-Conversation-Request-ID", httpx.NewUUIDv4())
	dst.Set("x-stainless-lang", "js")
	dst.Set("x-stainless-package-version", StainlessPkgVersion)
	dst.Set("x-stainless-os", "MacOS")
	dst.Set("x-stainless-arch", "arm64")
	if sub := ExtractJWTSub(cred.Value); sub != "" {
		dst.Set("X-User-Id", sub)
	}
	for k, v := range conn.Headers {
		dst.Set(k, v)
	}
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	if req.Endpoint == "messages" {
		targetURL := httpx.JoinRawURL(ResolveBaseURL(req.Connection), "/messages")
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
		if err != nil {
			return nil, err
		}
		buildHeaders(httpReq.Header, req.Connection, req.Credential, req.UpstreamModelID)
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		return httpx.DoJSONOrSSE(ctx, "codebuddy", httpReq, req.Connection.ProxyURL, req.Stream)
	}

	wireBody, err := EnsureFirstSystemMessage(req.Body)
	if err != nil {
		return nil, err
	}

	urls := ResolveChatURLs(req.Connection)
	var resp *pluginbus.InvokeResponse
	for idx, targetURL := range urls {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(wireBody))
		if err != nil {
			return nil, err
		}
		buildHeaders(httpReq.Header, req.Connection, req.Credential, req.UpstreamModelID)
		r, err := httpx.DoJSONOrSSE(ctx, "codebuddy", httpReq, req.Connection.ProxyURL, true)
		if err == nil {
			resp = r
			break
		}
		var upErr *pluginbus.UpstreamError
		if idx == 0 && len(urls) > 1 && errors.As(err, &upErr) && IsChannelCheckError(upErr.Body) {
			continue
		}
		return nil, err
	}

	if resp.Stream && resp.StreamBody != nil {
		resp.StreamBody = httpx.WrapSSEStream(resp.StreamBody, newCodebuddySSECleaner())
	}
	if req.Stream || !resp.Stream {
		return resp, nil
	}
	folded, err := httpx.AggregateSSEToJSON(resp.StreamBody, ir.WireChat, req.UpstreamModelID)
	if err != nil {
		return nil, err
	}
	return &pluginbus.InvokeResponse{
		StatusCode:  http.StatusOK,
		ContentType: "application/json",
		Stream:      false,
		Body:        folded,
	}, nil
}

// codebuddySSECleaner strips CodeBuddy's per-chunk empty placeholder fields
// (content: "", reasoning_content: "", tool_calls: [], finish_reason: ""),
// removes repeated tool_calls[*].function.name on subsequent chunks for the
// same index, and backfills missing chunk IDs from the first real id.
type codebuddySSECleaner struct {
	toolCallSeen map[int]bool
	firstID      string
}

func newCodebuddySSECleaner() *codebuddySSECleaner {
	return &codebuddySSECleaner{toolCallSeen: make(map[int]bool)}
}

var codebuddyEmptyStringKeys = []string{
	"content",
	"reasoning_content",
	"reasoning_text",
	"reasoning",
	"thinking",
	"refusal",
}

func (c *codebuddySSECleaner) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return []wire.SSEFrame{frame}, nil
	}
	var chunk map[string]any
	if err := json.Unmarshal(trimmed, &chunk); err != nil {
		return []wire.SSEFrame{frame}, nil
	}
	changed := false

	if id, _ := chunk["id"].(string); id != "" {
		if c.firstID == "" {
			c.firstID = id
		}
	} else if c.firstID != "" {
		chunk["id"] = c.firstID
		changed = true
	}

	if choices, ok := chunk["choices"].([]any); ok {
		for _, rawChoice := range choices {
			choice, ok := rawChoice.(map[string]any)
			if !ok {
				continue
			}
			if fr, ok := choice["finish_reason"].(string); ok && fr == "" {
				choice["finish_reason"] = nil
				changed = true
			}
			delta, ok := choice["delta"].(map[string]any)
			if !ok {
				continue
			}
			for _, k := range codebuddyEmptyStringKeys {
				if v, ok := delta[k].(string); ok && v == "" {
					delete(delta, k)
					changed = true
				}
			}
			for _, k := range []string{"function_call", "extra_fields"} {
				if v, exists := delta[k]; exists && v == nil {
					delete(delta, k)
					changed = true
				}
			}
			if tcs, ok := delta["tool_calls"].([]any); ok {
				if len(tcs) == 0 {
					delete(delta, "tool_calls")
					changed = true
				} else {
					for _, rawTC := range tcs {
						tc, ok := rawTC.(map[string]any)
						if !ok {
							continue
						}
						idx := 0
						if f, ok := tc["index"].(float64); ok {
							idx = int(f)
						}
						fn, _ := tc["function"].(map[string]any)
						if c.toolCallSeen[idx] {
							if fn != nil {
								if _, hasName := fn["name"]; hasName {
									delete(fn, "name")
									changed = true
								}
							}
							continue
						}
						tcID, _ := tc["id"].(string)
						fnName := ""
						if fn != nil {
							fnName, _ = fn["name"].(string)
						}
						if tcID != "" || fnName != "" {
							c.toolCallSeen[idx] = true
						}
					}
				}
			}
		}
	}

	if !changed {
		return []wire.SSEFrame{frame}, nil
	}
	b, err := json.Marshal(chunk)
	if err != nil {
		return []wire.SSEFrame{frame}, err
	}
	return []wire.SSEFrame{{Event: frame.Event, Data: b, ID: frame.ID}}, nil
}

func (c *codebuddySSECleaner) Flush() ([]wire.SSEFrame, error) { return nil, nil }

// RefreshAuth executes CodeBuddy's custom POST /v2/plugin/auth/token/refresh rotation.
func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	rt := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if rt == "" {
		return nil, fmt.Errorf("codebuddy credential missing refreshToken")
	}
	base := ResolveBaseURL(conn)
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	refreshURL := u.Scheme + "://" + u.Host + "/v2/plugin/auth/token/refresh"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, refreshURL, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
	httpReq.Header.Set("X-Refresh-Token", rt)
	httpReq.Header.Set("X-Domain", resolveDomain(conn))
	httpReq.Header.Set("X-Product", Product)
	httpReq.Header.Set("User-Agent", UserAgent)

	resp, err := httpx.DoJSONOrSSE(ctx, "codebuddy-auth", httpReq, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int64  `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return nil, err
	}
	if parsed.Data.AccessToken == "" {
		return nil, fmt.Errorf("codebuddy token refresh failed (code=%d): %s", parsed.Code, parsed.Msg)
	}
	ready := store.StatusReady
	patch := &pluginbus.AuthPatch{
		CredentialValue: &parsed.Data.AccessToken,
		Status:          &ready,
		ContextPatch:    map[string]any{},
	}
	if parsed.Data.RefreshToken != "" {
		patch.ContextPatch["refreshToken"] = parsed.Data.RefreshToken
	}
	if parsed.Data.ExpiresIn > 0 {
		exp := time.Now().Add(time.Duration(parsed.Data.ExpiresIn) * time.Second).UnixMilli()
		patch.ExpiresAtMs = &exp
	}
	return patch, nil
}
