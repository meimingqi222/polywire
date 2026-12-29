package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	DefaultAPIBaseURL  = "https://api.anthropic.com"
	DefaultTokenURL    = "https://console.anthropic.com/v1/oauth/token"
	DefaultClientID    = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	DefaultBetaOAuth   = "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14"
	AnthropicVersion   = "2023-06-01"
	MaxOutputTokensCap = 64000
)

// Plugin implements Anthropic Claude native Messages transport (both OAuth CC fingerprint + API key).
type Plugin struct{}

func New() pluginbus.ProviderPlugin {
	return &Plugin{}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "claude",
		Version:     "1.0.0",
		DisplayName: "Anthropic Claude",
		Category:    "official",
		Icon:        "claude",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"claude-native", "claude"},
		Features:    []string{"native_messages", "oauth_refresh", "prompt_cache", "quota", "cooldown", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "oauth_pkce", Label: "Claude OAuth"},
			{Type: "api_key", Label: "Anthropic API Key"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField: "value",
			ContextKeys:  []string{"refreshToken", "expiresAtMs", "oauthMode"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return p }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"messages"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{
		OwnsPromptCache: true,
	}
}
func (p *Plugin) Dialect() dialect.Dialect { return nil }

func (p *Plugin) FallbackModels() []store.ModelMapping {
	return []store.ModelMapping{
		{PublicID: "claude-opus-4-6", UpstreamID: "claude-opus-4-6", Vendor: "anthropic", Endpoints: []string{"messages"}, Enabled: true},
		{PublicID: "claude-sonnet-4-6", UpstreamID: "claude-sonnet-4-6", Vendor: "anthropic", Endpoints: []string{"messages"}, Enabled: true},
		{PublicID: "claude-haiku-4-5-20251001", UpstreamID: "claude-haiku-4-5-20251001", Vendor: "anthropic", Endpoints: []string{"messages"}, Enabled: true},
	}
}

func (p *Plugin) DiscoverModels(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) ([]store.ModelMapping, error) {
	return p.FallbackModels(), nil
}

func isOAuthCredential(cred store.ApiCredential) bool {
	if cred.AuthMode == store.AuthModeBearer {
		return true
	}
	if strings.HasPrefix(cred.Value, "sk-ant-oat") {
		return true
	}
	return httpx.MapString(cred.Context, "refreshToken", "refresh_token") != ""
}

// Dialect methods handle response-side `_` tool prefix stripping cleanly on both Fast & Slow paths.
func (p *Plugin) Name() string { return "claude" }

func (p *Plugin) TransformRequest(_ dialect.Context, _ ir.Wire, payload []byte) ([]byte, dialect.State, error) {
	// OAuth body preparation (billing header + cch + tool prefix) depends on credential auth mode,
	// so it runs in Invoke() where Credential is available; dialect tracks whether prefix stripping is needed.
	return payload, nil, nil
}

func (p *Plugin) TransformResult(_ dialect.State, _ ir.Wire, payload []byte) ([]byte, error) {
	return stripResponseToolPrefixes(payload)
}

func (p *Plugin) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return &toolPrefixStripStreamTransformer{}
}

// PrepareOAuthBody injects the `x-anthropic-billing-header` into system[0], prefixes non-builtin
// tools with `_`, serializes with `messages` before `system` (matching CC's JSON order), and
// patches `cch=00000` in place with XXHash64(body, CchSeed) & 0xfffff.
func PrepareOAuthBody(raw []byte) ([]byte, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, err
	}

	prefixRequestTools(top)

	firstUserText := extractFirstUserText(top["messages"])
	billingBlock := map[string]any{
		"type": "text",
		"text": CreateClaudeBillingHeader(firstUserText),
	}

	var sysBlocks []any
	sysBlocks = append(sysBlocks, billingBlock)
	switch existing := top["system"].(type) {
	case string:
		if strings.TrimSpace(existing) != "" {
			sysBlocks = append(sysBlocks, map[string]any{"type": "text", "text": existing})
		}
	case []any:
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok {
				if txt, _ := m["text"].(string); strings.HasPrefix(txt, BillingHeaderPrefix) {
					continue
				}
			}
			sysBlocks = append(sysBlocks, item)
		}
	}
	top["system"] = sysBlocks

	// Ordered serialization: emit "model" & "messages" before "system" so user text never precedes the billing anchor.
	encoded, err := marshalWithSystemOrdered(top)
	if err != nil {
		return nil, err
	}
	PatchCch(encoded)
	return encoded, nil
}

func extractFirstUserText(rawMsgs any) string {
	msgs, ok := rawMsgs.([]any)
	if !ok {
		return ""
	}
	for _, item := range msgs {
		m, ok := item.(map[string]any)
		if !ok || m["role"] != "user" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			return c
		case []any:
			for _, blk := range c {
				if bm, ok := blk.(map[string]any); ok && bm["type"] == "text" {
					if t, ok := bm["text"].(string); ok {
						return t
					}
				}
			}
		}
	}
	return ""
}

func marshalWithSystemOrdered(top map[string]any) ([]byte, error) {
	// Build JSON object placing "model", "max_tokens", "messages" first, then "system", then remaining keys.
	// Also guarantees exact `{"type":"text","text":"x-anthropic-billing-header:..."}` key order for system[0].
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	writeKey := func(k string, v []byte) {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(v)
	}
	emitted := make(map[string]bool)
	for _, key := range []string{"model", "max_tokens", "messages"} {
		if val, ok := top[key]; ok {
			b, err := json.Marshal(val)
			if err != nil {
				return nil, err
			}
			writeKey(key, b)
			emitted[key] = true
		}
	}
	if sysVal, ok := top["system"].([]any); ok && len(sysVal) > 0 {
		var sysBuf bytes.Buffer
		sysBuf.WriteByte('[')
		for i, item := range sysVal {
			if i > 0 {
				sysBuf.WriteByte(',')
			}
			if i == 0 {
				if bm, ok := item.(map[string]any); ok {
					// Guarantee exact key order {"type":"text","text":"..."} matching BILLING_SYSTEM_MARKER!
					tb, _ := json.Marshal(bm["text"])
					sysBuf.WriteString(`{"type":"text","text":`)
					sysBuf.Write(tb)
					sysBuf.WriteByte('}')
					continue
				}
			}
			b, err := json.Marshal(item)
			if err != nil {
				return nil, err
			}
			sysBuf.Write(b)
		}
		sysBuf.WriteByte(']')
		writeKey("system", sysBuf.Bytes())
		emitted["system"] = true
	}
	for k, val := range top {
		if emitted[k] {
			continue
		}
		b, err := json.Marshal(val)
		if err != nil {
			return nil, err
		}
		writeKey(k, b)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	base := strings.TrimSpace(req.Connection.BaseURL)
	if base == "" {
		base = DefaultAPIBaseURL
	}
	oauth := isOAuthCredential(req.Credential)

	body := req.Body
	if oauth {
		var err error
		body, err = PrepareOAuthBody(req.Body)
		if err != nil {
			return nil, fmt.Errorf("prepare claude oauth body: %w", err)
		}
	}

	path := "/messages"
	if oauth {
		path = "/messages?beta=true"
	}
	targetURL := httpx.JoinV1URL(base, path)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", AnthropicVersion)

	if oauth {
		httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
		httpReq.Header.Set("anthropic-beta", DefaultBetaOAuth)
		httpReq.Header.Set("anthropic-dangerous-direct-browser-access", "true")
		httpReq.Header.Set("x-app", "cli")
		httpReq.Header.Set("User-Agent", "claude-cli/"+ClaudeCodeVersion+" (external, cli)")
		httpReq.Header.Set("X-Stainless-Lang", "js")
		httpReq.Header.Set("X-Stainless-Package-Version", "0.74.0")
		httpReq.Header.Set("X-Stainless-Runtime", "node")
	} else {
		httpReq.Header.Set("x-api-key", req.Credential.Value)
		if req.ForwardedHeaders != nil {
			if beta := req.ForwardedHeaders.Get("anthropic-beta"); beta != "" {
				httpReq.Header.Set("anthropic-beta", beta)
			}
		}
	}
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := httpx.DoJSONOrSSE(ctx, "claude", httpReq, req.Connection.ProxyURL, req.Stream)
	if err != nil {
		return nil, err
	}
	if oauth {
		if resp.Stream && resp.StreamBody != nil {
			resp.StreamBody = httpx.WrapSSEStream(resp.StreamBody, &toolPrefixStripStreamTransformer{})
		} else if len(resp.Body) > 0 {
			if stripped, serr := stripResponseToolPrefixes(resp.Body); serr == nil {
				resp.Body = stripped
			}
		}
	}
	return resp, nil
}

func (p *Plugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	refreshTok := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
	if refreshTok == "" {
		return nil, fmt.Errorf("claude credential missing refreshToken")
	}
	tokenURL := httpx.SettingsString(conn, "tokenUrl")
	if tokenURL == "" {
		tokenURL = DefaultTokenURL
	}
	payload := map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": refreshTok,
		"client_id":     DefaultClientID,
	}
	tok, err := httpx.PostOAuthJSON(ctx, tokenURL, conn.ProxyURL, payload)
	if err != nil {
		return nil, err
	}
	return httpx.BuildOAuthAuthPatch(tok), nil
}
