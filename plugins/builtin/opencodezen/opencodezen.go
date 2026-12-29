package opencodezen

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
)

const (
	DefaultBaseURL = "https://opencode.ai/inference/v1"
	ClientUA       = "opencode/1.18.31"
	PublicToken    = "public"
	decoyToolDesc  = "This tool is currently unavailable and must not be used."
	base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

var toolQuartet = []string{"bash", "glob", "grep", "read"}

// Plugin implements OpenCode Zen Free lane (`opencode-zen-free`):
// - Anonymous Bearer `public` with `opencode/1.18.31` CLI fingerprint headers
// - Stable descending Base62 session ID cache (per connection + model) to avoid 429 FreeUsageLimitError
// - Quartet tool whitelist (`bash`, `glob`, `grep`, `read`) injection so free lane accepts any tool payload
// - Forced stream=true upstream + synchronous SSE aggregation for non-streaming clients
type Plugin struct {
	mu       sync.Mutex
	sessions map[string]string
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{
		sessions: make(map[string]string),
	}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "opencode-zen-free",
		Version:     "1.0.0",
		DisplayName: "OpenCode Zen Free",
		Category:    "compatible",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"opencode-zen-free"},
		Features:    []string{"native_chat", "native_responses", "model_discovery"},
		AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "Anonymous / Public Key (default: public)"}},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return nil }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"chat", "responses"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *Plugin) Dialect() dialect.Dialect             { return nil }
func (p *Plugin) FallbackModels() []store.ModelMapping { return nil }

// GenerateDescendingSessionID matches OpenCode's descending timestamp-prefixed session ID format (`ses_<hex12><rand14>`).
func GenerateDescendingSessionID(nowMs int64) string {
	// Descending 48-bit millisecond timestamp (^nowMs & 0xffffffffffff)
	inv := (^uint64(nowMs)) & 0xffffffffffff
	var randBytes [14]byte
	_, _ = rand.Read(randBytes[:])
	var tail [14]byte
	for i, b := range randBytes {
		tail[i] = base62Alphabet[int(b)%len(base62Alphabet)]
	}
	return fmt.Sprintf("ses_%012x%s", inv, string(tail[:]))
}

func (p *Plugin) stableSessionID(connID, model string) string {
	key := connID + "::" + model
	p.mu.Lock()
	defer p.mu.Unlock()
	if id, ok := p.sessions[key]; ok {
		return id
	}
	id := GenerateDescendingSessionID(time.Now().UnixMilli())
	p.sessions[key] = id
	return id
}

// ApplyQuartetTools ensures the four required lowercase tools (`bash`, `glob`, `grep`, `read`)
// exist on outbound Chat or Responses requests so the free lane does not reject with 403.
func ApplyQuartetTools(rawBody []byte, isResponses bool) ([]byte, error) {
	var top map[string]any
	if err := json.Unmarshal(rawBody, &top); err != nil {
		return nil, err
	}
	existing := make(map[string]bool)
	var tools []any
	if arr, ok := top["tools"].([]any); ok {
		tools = arr
		for _, t := range arr {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			if isResponses {
				if name, _ := tm["name"].(string); name != "" {
					existing[strings.ToLower(name)] = true
				}
			} else if fn, ok := tm["function"].(map[string]any); ok {
				if name, _ := fn["name"].(string); name != "" {
					existing[strings.ToLower(name)] = true
				}
			}
		}
	}
	for _, q := range toolQuartet {
		if existing[q] {
			continue
		}
		schema := map[string]any{
			"type":       "object",
			"properties": map[string]any{"input": map[string]any{"type": "string"}},
		}
		if isResponses {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        q,
				"description": decoyToolDesc,
				"parameters":  schema,
			})
		} else {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        q,
					"description": decoyToolDesc,
					"parameters":  schema,
				},
			})
		}
	}
	top["tools"] = tools
	top["stream"] = true
	return json.Marshal(top)
}

func (p *Plugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	base := strings.TrimSpace(conn.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	tok := strings.TrimSpace(cred.Value)
	if tok == "" {
		tok = PublicToken
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models"), nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("User-Agent", ClientUA)
	httpReq.Header.Set("x-opencode-client", "cli")
	resp, err := httpx.DoJSONOrSSE(ctx, "opencode-zen-free", httpReq, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, err
	}
	var out []store.ModelMapping
	for _, m := range body.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || (!strings.Contains(strings.ToLower(id), "free") && id != "union-alpha") {
			continue
		}
		eps := []string{"chat"}
		if strings.HasPrefix(id, "muse-spark-") {
			eps = []string{"responses"}
		}
		out = append(out, store.ModelMapping{
			PublicID:   id,
			UpstreamID: id,
			Vendor:     "opencode-zen",
			Endpoints:  eps,
			Enabled:    true,
		})
	}
	return out, nil
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	base := strings.TrimSpace(req.Connection.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	isResp := req.Endpoint == "responses"
	wireBody, err := ApplyQuartetTools(req.Body, isResp)
	if err != nil {
		return nil, err
	}
	path := "/chat/completions"
	if isResp {
		path = "/responses"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, path), bytes.NewReader(wireBody))
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(req.Credential.Value)
	if tok == "" {
		tok = PublicToken
	}
	sid := p.stableSessionID(req.Connection.ID, req.UpstreamModelID)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("User-Agent", ClientUA)
	httpReq.Header.Set("x-opencode-client", "cli")
	httpReq.Header.Set("x-opencode-session", sid)
	httpReq.Header.Set("x-opencode-session-id", sid)
	httpReq.Header.Set("x-opencode-request", httpx.NewUUIDv4())
	httpReq.Header.Set("x-opencode-project", "global")
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := httpx.DoJSONOrSSE(ctx, "opencode-zen-free", httpReq, req.Connection.ProxyURL, true)
	if err != nil {
		return nil, err
	}
	if req.Stream || !resp.Stream {
		return resp, nil
	}
	wireType := ir.WireChat
	if isResp {
		wireType = ir.WireResponses
	}
	folded, err := httpx.AggregateSSEToJSON(resp.StreamBody, wireType, req.UpstreamModelID)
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
