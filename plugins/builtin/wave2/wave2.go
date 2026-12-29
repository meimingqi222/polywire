package wave2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

// RegisterAll registers all Wave 2 compact native HTTP/OAuth Go plugins.
func RegisterAll(bus *pluginbus.Registry) error {
	for _, p := range []pluginbus.ProviderPlugin{
		NewCommandCode(),
		NewFactory(),
		NewFireworksNexus(),
		NewDimAgent(),
		NewOpenKodo(),
		NewCodebuff(),
		NewStepFun(),
		NewRaccoon(),
		NewMeoo(),
		NewZed(),
		NewOMPPass(),
		NewAStudio(),
		NewZCode(),
	} {
		if err := bus.Register(p); err != nil {
			return err
		}
	}
	return nil
}

type simplePlugin struct {
	manifest       pluginbus.PluginManifest
	endpoints      []string
	traits         dialect.TranslationTraits
	dialect        dialect.Dialect
	fallbackModels []store.ModelMapping
	invokeFn       func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error)
	discoverFn     func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error)
	refreshFn      func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error)
}

func (p *simplePlugin) Manifest() pluginbus.PluginManifest       { return p.manifest }
func (p *simplePlugin) Transport() pluginbus.TransportCapability { return p }
func (p *simplePlugin) Auth() pluginbus.AuthCapability {
	if p.refreshFn == nil {
		return nil
	}
	return p
}
func (p *simplePlugin) Catalog() pluginbus.CatalogCapability         { return p }
func (p *simplePlugin) Quota() pluginbus.QuotaCapability             { return nil }
func (p *simplePlugin) Hooks() pluginbus.HooksCapability             { return nil }
func (p *simplePlugin) SupportedEndpoints() []string                 { return p.endpoints }
func (p *simplePlugin) TranslationTraits() dialect.TranslationTraits { return p.traits }
func (p *simplePlugin) Dialect() dialect.Dialect                     { return p.dialect }
func (p *simplePlugin) FallbackModels() []store.ModelMapping         { return p.fallbackModels }
func (p *simplePlugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	return p.invokeFn(ctx, req)
}
func (p *simplePlugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	if p.discoverFn != nil {
		return p.discoverFn(ctx, conn, cred)
	}
	return p.fallbackModels, nil
}
func (p *simplePlugin) RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
	if p.refreshFn != nil {
		return p.refreshFn(ctx, conn, cred)
	}
	return nil, nil
}

func endpointPath(endpoint string) string {
	switch endpoint {
	case "messages":
		return "/messages"
	case "responses":
		return "/responses"
	case "embeddings":
		return "/embeddings"
	default:
		return "/chat/completions"
	}
}

func applyAnthropicVersion(dst http.Header, fwd http.Header) {
	ver := "2023-06-01"
	if fwd != nil && fwd.Get("anthropic-version") != "" {
		ver = fwd.Get("anthropic-version")
	}
	dst.Set("anthropic-version", ver)
}

func parseOpenAIModelList(body []byte, vendor string, endpoints []string) []store.ModelMapping {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	items := parsed.Data
	if len(items) == 0 {
		items = parsed.Models
	}
	out := make([]store.ModelMapping, 0, len(items))
	for _, m := range items {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		out = append(out, store.ModelMapping{
			PublicID:   id,
			UpstreamID: id,
			Vendor:     vendor,
			Endpoints:  endpoints,
			Enabled:    true,
		})
	}
	return out
}

// 1. Command Code Plan (`commandcode-native`)
// Sends BOTH Authorization: Bearer <key> and x-api-key: <key> to https://api.commandcode.ai/provider/v1.
func NewCommandCode() pluginbus.ProviderPlugin {
	const defaultBase = "https://api.commandcode.ai/provider/v1"
	eps := []string{"chat", "responses", "messages"}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "commandcode-plan",
			Version:     "1.0.0",
			DisplayName: "Command Code Plan",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"commandcode-native", "commandcode-plan-native"},
			Features:    []string{"native_chat", "native_responses", "native_messages", "model_discovery"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "oauth_pkce", Label: "Command Code 浏览器授权登录"},
				{Type: "api_key", Label: "Command Code Key"},
			},
		},
		endpoints: eps,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			targetURL := httpx.JoinV1URL(base, endpointPath(req.Endpoint))
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			if req.Credential.Value != "" {
				httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
				httpReq.Header.Set("x-api-key", req.Credential.Value)
			}
			if req.Endpoint == "messages" {
				applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)
			}
			return httpx.DoJSONOrSSE(ctx, "commandcode-plan", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			base := strings.TrimSpace(conn.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models"), nil)
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
			httpReq.Header.Set("x-api-key", cred.Value)
			httpReq.Header.Set("Accept", "application/json")
			resp, err := httpx.DoJSONOrSSE(ctx, "commandcode-plan", httpReq, conn.ProxyURL, false)
			if err != nil {
				return nil, err
			}
			return parseOpenAIModelList(resp.Body, "commandcode", []string{"chat"}), nil
		},
	}
}

// 2. Factory / Droid (`factory-native`)
// Routes Anthropic Messages to /api/llm/a/v1 and OpenAI wires to /api/llm/o/v1 with Droid CLI headers.
func NewFactory() pluginbus.ProviderPlugin {
	const (
		usBase     = "https://api.factory.ai"
		euBase     = "https://api.eu.factory.ai"
		cliVersion = "0.24.0"
	)
	eps := []string{"chat", "responses", "messages", "embeddings"}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "factory",
			Version:     "1.0.0",
			DisplayName: "Factory (Droid)",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"factory-native"},
			Features:    []string{"native_chat", "native_responses", "native_messages", "embeddings"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "device_flow", Label: "Factory 设备码授权登录"},
				{Type: "api_key", Label: "Factory WorkOS Token"},
			},
		},
		endpoints: eps,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				region := strings.ToLower(httpx.MapString(req.Credential.Context, "region"))
				if region == "eu" {
					base = euBase
				} else {
					base = usBase
				}
			}
			prefix := "/api/llm/o/v1"
			if req.Endpoint == "messages" {
				prefix = "/api/llm/a/v1"
			}
			targetURL := httpx.JoinRawURL(base, prefix+endpointPath(req.Endpoint))
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			httpReq.Header.Set("X-Factory-Client", "cli")
			httpReq.Header.Set("X-Client-Version", cliVersion)
			httpReq.Header.Set("User-Agent", "factory-cli/"+cliVersion)
			if orgID := httpx.MapString(req.Credential.Context, "organizationId", "organization_id"); orgID != "" {
				httpReq.Header.Set("X-Factory-Org-Id", orgID)
			}
			if req.Endpoint == "messages" {
				applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)
			}
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "factory", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// 3. Fireworks Nexus (`fireworks-nexus-native`)
func NewFireworksNexus() pluginbus.ProviderPlugin {
	const defaultBase = "https://api.fireworks.ai/inference/v1"
	eps := []string{"chat", "responses", "messages"}
	fallback := []store.ModelMapping{
		{PublicID: "auto", UpstreamID: "auto", Name: "Nexus Auto", Vendor: "fireworks-nexus", Endpoints: eps, Enabled: true},
	}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "fireworks-nexus",
			Version:     "1.0.0",
			DisplayName: "Fireworks Nexus",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"fireworks-nexus-native"},
			Features:    []string{"native_chat", "native_responses", "native_messages", "model_discovery"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "Fireworks API Key"}},
		},
		endpoints:      eps,
		fallbackModels: fallback,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			targetURL := httpx.JoinV1URL(base, endpointPath(req.Endpoint))
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			if req.Endpoint == "messages" {
				applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)
			}
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "fireworks-nexus", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			base := strings.TrimSpace(conn.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models"), nil)
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
			resp, err := httpx.DoJSONOrSSE(ctx, "fireworks-nexus", httpReq, conn.ProxyURL, false)
			if err != nil {
				return fallback, nil
			}
			var body struct {
				Data []struct {
					ID           string `json:"id"`
					Kind         string `json:"kind"`
					SupportsChat *bool  `json:"supports_chat"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body, &body); err != nil {
				return fallback, nil
			}
			var out []store.ModelMapping
			for _, m := range body.Data {
				if m.ID == "" || m.Kind == "EMBEDDING_MODEL" || (m.SupportsChat != nil && !*m.SupportsChat) {
					continue
				}
				pub := m.ID
				pub = strings.TrimPrefix(pub, "accounts/fireworks/models/")
				pub = strings.TrimPrefix(pub, "accounts/fireworks/routers/")
				out = append(out, store.ModelMapping{
					PublicID:   pub,
					UpstreamID: m.ID,
					Vendor:     "fireworks-nexus",
					Endpoints:  eps,
					Enabled:    true,
				})
			}
			if len(out) == 0 {
				return fallback, nil
			}
			return out, nil
		},
	}
}

// 4. DimAgent (`dimagent-native`)
func NewDimAgent() pluginbus.ProviderPlugin {
	const (
		defaultBase = "https://dimagent.cn/v1"
		ua          = "DimAgent/0.9.21"
		referer     = "https://dimagent.com/"
	)
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "dimagent",
			Version:     "1.0.0",
			DisplayName: "DimAgent",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"dimagent-native"},
			Features:    []string{"native_chat", "model_discovery"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "oauth_pkce", Label: "DimAgent OAuth"},
				{Type: "api_key", Label: "DimAgent Access Token"},
			},
		},
		endpoints: []string{"chat"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, "/chat/completions"), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			httpReq.Header.Set("User-Agent", ua)
			httpReq.Header.Set("x-title", "DimCode")
			httpReq.Header.Set("HTTP-Referer", referer)
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "dimagent", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			base := strings.TrimSpace(conn.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models?type=dim"), nil)
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
			httpReq.Header.Set("User-Agent", ua)
			httpReq.Header.Set("x-title", "DimCode")
			httpReq.Header.Set("HTTP-Referer", referer)
			resp, err := httpx.DoJSONOrSSE(ctx, "dimagent", httpReq, conn.ProxyURL, false)
			if err != nil {
				return nil, err
			}
			return parseOpenAIModelList(resp.Body, "dimagent", []string{"chat"}), nil
		},
	}
}

// 5. OpenKodo (`openkodo-native`)
func NewOpenKodo() pluginbus.ProviderPlugin {
	const defaultBase = "https://api.openkodo.dev/v1"
	eps := []string{"chat", "responses", "messages"}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "openkodo",
			Version:     "1.0.0",
			DisplayName: "OpenKodo",
			Category:    "community",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"openkodo-native"},
			Features:    []string{"native_chat", "native_responses", "native_messages", "model_discovery"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "OpenKodo API Key"}},
		},
		endpoints: eps,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, endpointPath(req.Endpoint)), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			if req.Endpoint == "messages" {
				applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)
			}
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "openkodo", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			base := strings.TrimSpace(conn.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models"), nil)
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
			resp, err := httpx.DoJSONOrSSE(ctx, "openkodo", httpReq, conn.ProxyURL, false)
			if err != nil {
				return nil, err
			}
			return parseOpenAIModelList(resp.Body, "openkodo", eps), nil
		},
	}
}

// 6. Codebuff (`codebuff-native`)
// Implements full START -> chat/completions (with codebuff_metadata) -> FINISH agent-run lifecycle.
func NewCodebuff() pluginbus.ProviderPlugin {
	const (
		defaultBase = "https://www.codebuff.com"
		cliVer      = "1.0.0"
	)
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "codebuff",
			Version:     "1.0.0",
			DisplayName: "Codebuff",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"codebuff-native"},
			Features:    []string{"native_chat"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "Codebuff Auth Token"}},
		},
		endpoints: []string{"chat"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			agentID := httpx.SettingsString(req.Connection, "agentId")
			if agentID == "" {
				agentID = "base"
			}
			costMode := httpx.SettingsString(req.Connection, "costMode")
			if costMode == "" {
				costMode = "normal"
			}
			ua := "ai-sdk/openai-compatible/" + cliVer + "/codebuff"

			// Step 1: START agent run
			startBody, _ := json.Marshal(map[string]any{
				"action":         "START",
				"agentId":        agentID,
				"ancestorRunIds": []string{},
			})
			startReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinRawURL(base, "/api/v1/agent-runs"), bytes.NewReader(startBody))
			if err != nil {
				return nil, err
			}
			startReq.Header.Set("Content-Type", "application/json")
			startReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			startReq.Header.Set("User-Agent", ua)
			startResp, err := httpx.DoJSONOrSSE(ctx, "codebuff", startReq, req.Connection.ProxyURL, false)
			if err != nil {
				return nil, err
			}
			var runOut struct {
				RunID  string `json:"runId"`
				RunID2 string `json:"run_id"`
			}
			_ = json.Unmarshal(startResp.Body, &runOut)
			runID := runOut.RunID
			if runID == "" {
				runID = runOut.RunID2
			}
			if runID == "" {
				return nil, fmt.Errorf("codebuff agent-runs START missing runId")
			}

			finishRun := func() {
				finBody, _ := json.Marshal(map[string]any{
					"action":        "FINISH",
					"runId":         runID,
					"status":        "completed",
					"totalSteps":    1,
					"directCredits": 0,
					"totalCredits":  0,
				})
				finReq, err := http.NewRequest(http.MethodPost, httpx.JoinRawURL(base, "/api/v1/agent-runs"), bytes.NewReader(finBody))
				if err != nil {
					return
				}
				finReq.Header.Set("Content-Type", "application/json")
				finReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
				finReq.Header.Set("User-Agent", ua)
				_, _ = httpx.DoJSONOrSSE(context.Background(), "codebuff", finReq, req.Connection.ProxyURL, false)
			}

			// Step 2: Inject codebuff_metadata + provider into outbound chat payload
			var payload map[string]any
			if err := json.Unmarshal(req.Body, &payload); err != nil {
				finishRun()
				return nil, err
			}
			payload["codebuff_metadata"] = map[string]any{
				"run_id":    runID,
				"client_id": httpx.NewUUIDv4()[:13],
				"cost_mode": costMode,
			}
			payload["provider"] = map[string]any{"allow_fallbacks": true}
			encoded, err := json.Marshal(payload)
			if err != nil {
				finishRun()
				return nil, err
			}

			chatReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinRawURL(base, "/api/v1/chat/completions"), bytes.NewReader(encoded))
			if err != nil {
				finishRun()
				return nil, err
			}
			chatReq.Header.Set("Content-Type", "application/json")
			chatReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			chatReq.Header.Set("User-Agent", ua)

			resp, err := httpx.DoJSONOrSSE(ctx, "codebuff", chatReq, req.Connection.ProxyURL, req.Stream)
			if err != nil {
				finishRun()
				return nil, err
			}
			if !resp.Stream {
				finishRun()
				return resp, nil
			}
			// Step 3 (streaming): finish agent run cleanly when stream closes
			resp.StreamBody = &onCloseReadCloser{ReadCloser: resp.StreamBody, onClose: finishRun}
			return resp, nil
		},
	}
}

type onCloseReadCloser struct {
	io.ReadCloser
	onClose func()
	closed  bool
}

func (r *onCloseReadCloser) Close() error {
	err := r.ReadCloser.Close()
	if !r.closed {
		r.closed = true
		go r.onClose()
	}
	return err
}

// 7. StepFun Step Plan (`stepfun-native`)
func NewStepFun() pluginbus.ProviderPlugin {
	const (
		cnBase     = "https://api.stepfun.com/step_plan/v1"
		globalBase = "https://api.stepfun.ai/step_plan/v1"
		clientVer  = "1.0.2"
	)
	resolveBase := func(conn store.ProviderConnection, cred store.ApiCredential) string {
		if u := strings.TrimSpace(conn.BaseURL); u != "" {
			return strings.TrimRight(u, "/")
		}
		region := strings.ToLower(httpx.MapString(cred.Context, "region"))
		if region == "" {
			region = strings.ToLower(httpx.SettingsString(conn, "region"))
		}
		if region == "global" || region == "intl" {
			return globalBase
		}
		return cnBase
	}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "stepfun",
			Version:     "1.0.0",
			DisplayName: "StepFun (阶跃星辰)",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"stepfun-native"},
			Features:    []string{"native_chat", "model_discovery"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "device_flow", Label: "StepFun 账号授权登录"},
				{Type: "api_key", Label: "StepFun Step Plan Token"},
			},
		},
		endpoints: []string{"chat"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			targetURL := httpx.JoinV1URL(resolveBase(req.Connection, req.Credential), "/chat/completions")
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			// Desktop billing headers required for campaign/plan credits
			httpReq.Header.Set("x-step-client", "stepcode-desktop")
			httpReq.Header.Set("x-step-client-version", clientVer)
			httpReq.Header.Set("x-session-id", httpx.NewUUIDv4())
			httpReq.Header.Set("x-stepcode-queue-id", httpx.NewUUIDv4())
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "stepfun", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(resolveBase(conn, cred), "/models"), nil)
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred.Value)
			resp, err := httpx.DoJSONOrSSE(ctx, "stepfun", httpReq, conn.ProxyURL, false)
			if err != nil {
				return nil, err
			}
			return parseOpenAIModelList(resp.Body, "stepfun", []string{"chat"}), nil
		},
	}
}

// 8. Raccoon / SenseTime (`raccoon-native`)
func NewRaccoon() pluginbus.ProviderPlugin {
	const defaultBase = "https://xiaohuanxiong.com/v1"
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "raccoon",
			Version:     "1.0.0",
			DisplayName: "Raccoon (小浣熊)",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"raccoon-native"},
			Features:    []string{"native_chat"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "oauth_pkce", Label: "Raccoon 浏览器授权登录"},
				{Type: "api_key", Label: "Raccoon Access Token"},
			},
		},
		endpoints: []string{"chat"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, "/chat/completions"), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			httpReq.Header.Set("Accept", "*/*")
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "raccoon", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// 9. Meoo (`meoo-native`)
func NewMeoo() pluginbus.ProviderPlugin {
	const defaultBase = "https://api.meoo.host/meoo-ai/compatible-mode/v1"
	fallback := []store.ModelMapping{
		{PublicID: "qwen3.8-max", UpstreamID: "qwen3.8-max", Vendor: "meoo", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "qwen3.8-flash", UpstreamID: "qwen3.8-flash", Vendor: "meoo", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "deepseek-v4-pro-0813", UpstreamID: "deepseek-v4-pro-0813", Vendor: "meoo", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "glm-5.2", UpstreamID: "glm-5.2", Vendor: "meoo", Endpoints: []string{"chat"}, Enabled: true},
	}
	resolveAK := func(cred store.ApiCredential) string {
		if ak := httpx.MapString(cred.Context, "serviceAk"); ak != "" {
			return strings.TrimPrefix(ak, "Bearer ")
		}
		return strings.TrimPrefix(strings.TrimSpace(cred.Value), "Bearer ")
	}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "meoo",
			Version:     "1.0.0",
			DisplayName: "Meoo",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"meoo-native"},
			Features:    []string{"native_chat", "model_discovery"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "oauth_pkce", Label: "Meoo 浏览器授权登录"},
				{Type: "api_key", Label: "Meoo Service Key"},
			},
		},
		endpoints:      []string{"chat"},
		fallbackModels: fallback,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, "/chat/completions"), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+resolveAK(req.Credential))
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "meoo", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		discoverFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
			base := strings.TrimSpace(conn.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpx.JoinV1URL(base, "/models"), nil)
			if err != nil {
				return fallback, nil
			}
			httpReq.Header.Set("Authorization", "Bearer "+resolveAK(cred))
			resp, err := httpx.DoJSONOrSSE(ctx, "meoo", httpReq, conn.ProxyURL, false)
			if err != nil {
				return fallback, nil
			}
			models := parseOpenAIModelList(resp.Body, "meoo", []string{"chat"})
			if len(models) == 0 {
				return fallback, nil
			}
			return models, nil
		},
	}
}

// 10. Zed Cloud (`zed-native`)
// Wraps Anthropic Messages request in `{provider:"anthropic", model, provider_request}`,
// converts NDJSON `{event}` stream to standard Anthropic SSE (or aggregates to JSON when !stream).
func NewZed() pluginbus.ProviderPlugin {
	const (
		defaultCloud = "https://cloud.zed.dev"
		zedVersion   = "1.23.0"
	)
	zedUA := func() string {
		osName := runtime.GOOS
		if osName == "darwin" {
			osName = "macos"
		}
		arch := runtime.GOARCH
		if arch == "arm64" {
			arch = "aarch64"
		} else if arch == "amd64" {
			arch = "x86_64"
		}
		return fmt.Sprintf("Zed/%s (%s; %s)", zedVersion, osName, arch)
	}
	fetchLLMToken := func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (string, error) {
		if tok := httpx.MapString(cred.Context, "llmToken"); tok != "" {
			return tok, nil
		}
		uid := httpx.MapString(cred.Context, "zedUserId", "userId")
		if uid == "" {
			// Direct LLM token pasted as cred.Value
			return cred.Value, nil
		}
		base := strings.TrimSpace(conn.BaseURL)
		if base == "" {
			base = defaultCloud
		}
		orgID := httpx.MapString(cred.Context, "organizationId")
		payload, _ := json.Marshal(map[string]any{"organization_id": orgID})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinRawURL(base, "/client/llm_tokens"), bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", uid+" "+cred.Value)
		req.Header.Set("User-Agent", zedUA())
		if sysID := httpx.MapString(cred.Context, "systemId"); sysID != "" {
			req.Header.Set("x-zed-system-id", sysID)
		}
		resp, err := httpx.DoJSONOrSSE(ctx, "zed-auth", req, conn.ProxyURL, false)
		if err != nil {
			return "", err
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil || out.Token == "" {
			return "", fmt.Errorf("zed llm_tokens response missing token")
		}
		return out.Token, nil
	}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "zed",
			Version:     "1.0.0",
			DisplayName: "Zed Cloud",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"zed-native"},
			Features:    []string{"native_messages"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "oauth_pkce", Label: "Zed 浏览器授权登录"},
				{Type: "api_key", Label: "Zed Account / LLM Token"},
			},
		},
		endpoints: []string{"messages"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			llmTok, err := fetchLLMToken(ctx, req.Connection, req.Credential)
			if err != nil {
				return nil, err
			}
			var providerReq map[string]any
			if err := json.Unmarshal(req.Body, &providerReq); err != nil {
				return nil, err
			}
			delete(providerReq, "stream")

			envelope, err := json.Marshal(map[string]any{
				"provider":         "anthropic",
				"model":            req.UpstreamModelID,
				"provider_request": providerReq,
			})
			if err != nil {
				return nil, err
			}
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultCloud
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinRawURL(base, "/completions"), bytes.NewReader(envelope))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+llmTok)
			httpReq.Header.Set("x-zed-version", zedVersion)
			httpReq.Header.Set("x-zed-client-supports-status-messages", "true")
			httpReq.Header.Set("x-zed-client-supports-stream-ended-request-completion-status", "true")
			httpReq.Header.Set("User-Agent", zedUA())

			client, err := httpx.ClientForProxy(req.Connection.ProxyURL)
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(httpReq)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				defer resp.Body.Close()
				b, _ := readLimited(resp.Body, 64*1024)
				return nil, &pluginbus.UpstreamError{
					StatusCode: resp.StatusCode,
					Body:       string(b),
					Provider:   "zed",
				}
			}

			sseReader := &zedNDJSONToSSEReader{src: resp.Body, tmp: make([]byte, 8192)}
			if req.Stream {
				return &pluginbus.InvokeResponse{
					StatusCode:  http.StatusOK,
					ContentType: "text/event-stream",
					Stream:      true,
					StreamBody:  sseReader,
				}, nil
			}
			body, err := httpx.AggregateSSEToJSON(sseReader, ir.WireMessages, req.UpstreamModelID)
			if err != nil {
				return nil, err
			}
			return &pluginbus.InvokeResponse{
				StatusCode:  http.StatusOK,
				ContentType: "application/json",
				Stream:      false,
				Body:        body,
			}, nil
		},
	}
}

func readLimited(r io.ReadCloser, max int) ([]byte, error) {
	var out []byte
	buf := make([]byte, 4096)
	for len(out) < max {
		n, err := r.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	return out, nil
}

// zedNDJSONToSSEReader synchronously converts Zed's NDJSON `{"event": {...}}` lines into standard
// Anthropic SSE `event: <type>\ndata: {...}\n\n` frames with zero goroutines.
type zedNDJSONToSSEReader struct {
	src     io.ReadCloser
	lineBuf bytes.Buffer
	outBuf  bytes.Buffer
	tmp     []byte
	eof     bool
}

func (r *zedNDJSONToSSEReader) Read(p []byte) (int, error) {
	for r.outBuf.Len() == 0 {
		if r.eof {
			if r.lineBuf.Len() > 0 {
				r.processLine(r.lineBuf.Bytes())
				r.lineBuf.Reset()
				if r.outBuf.Len() > 0 {
					break
				}
			}
			return 0, io.EOF
		}
		n, err := r.src.Read(r.tmp)
		if n > 0 {
			chunk := r.tmp[:n]
			for len(chunk) > 0 {
				nl := bytes.IndexByte(chunk, '\n')
				if nl == -1 {
					r.lineBuf.Write(chunk)
					break
				}
				r.lineBuf.Write(chunk[:nl])
				r.processLine(r.lineBuf.Bytes())
				r.lineBuf.Reset()
				chunk = chunk[nl+1:]
			}
		}
		if err != nil {
			r.eof = true
			if r.lineBuf.Len() > 0 {
				r.processLine(r.lineBuf.Bytes())
				r.lineBuf.Reset()
			}
			if r.outBuf.Len() == 0 {
				return 0, err
			}
			break
		}
	}
	return r.outBuf.Read(p)
}

func (r *zedNDJSONToSSEReader) processLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var env struct {
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil || len(bytes.TrimSpace(env.Event)) == 0 {
		return
	}
	var evType struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(env.Event, &evType)
	if evType.Type != "" {
		r.outBuf.WriteString("event: ")
		r.outBuf.WriteString(evType.Type)
		r.outBuf.WriteByte('\n')
	}
	r.outBuf.WriteString("data: ")
	r.outBuf.Write(bytes.TrimSpace(env.Event))
	r.outBuf.WriteString("\n\n")
}

func (r *zedNDJSONToSSEReader) Close() error { return r.src.Close() }

// 11. OMP Pass / Stencil Cloud (`omp-pass-native`)
func NewOMPPass() pluginbus.ProviderPlugin {
	const (
		defaultBase = "https://cloud.stencil.so/v1"
		defaultTok  = "https://auth.stencil.so/oauth/token"
		clientID    = "omp"
		clientVer   = "19.8.2"
	)
	eps := []string{"chat", "messages", "responses"}
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "omp-pass",
			Version:     "1.0.0",
			DisplayName: "OMP Pass (Stencil Cloud)",
			Category:    "official",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"omp-pass-native"},
			Features:    []string{"native_chat", "native_messages", "native_responses", "oauth_refresh"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "oauth_pkce", Label: "Stencil OAuth"}},
		},
		endpoints: eps,
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultBase
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, endpointPath(req.Endpoint)), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			httpReq.Header.Set("X-Stencil-Client", fmt.Sprintf("omp/%s (%s-%s)", clientVer, runtime.GOOS, runtime.GOARCH))
			session := "omp-" + req.Connection.ID
			if req.ForwardedHeaders != nil {
				for _, h := range []string{"X-Session-ID", "X-Claude-Code-Session-Id", "session-id"} {
					if v := strings.TrimSpace(req.ForwardedHeaders.Get(h)); v != "" {
						session = v
						break
					}
				}
			}
			httpReq.Header.Set("X-Session-ID", session)
			if req.Endpoint == "messages" {
				httpReq.Header.Set("X-Claude-Code-Session-Id", session)
				applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)
			}
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "omp-pass", httpReq, req.Connection.ProxyURL, req.Stream)
		},
		refreshFn: func(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*pluginbus.AuthPatch, error) {
			rt := httpx.MapString(cred.Context, "refreshToken", "refresh_token")
			if rt == "" {
				return nil, fmt.Errorf("omp-pass credential missing refreshToken")
			}
			tokURL := httpx.MapString(cred.Context, "tokenEndpoint")
			if tokURL == "" {
				tokURL = defaultTok
			}
			form := url.Values{
				"grant_type":    {"refresh_token"},
				"refresh_token": {rt},
				"client_id":     {clientID},
			}
			tok, err := httpx.PostOAuthForm(ctx, tokURL, conn.ProxyURL, form)
			if err != nil {
				return nil, err
			}
			return httpx.BuildOAuthAuthPatch(tok), nil
		},
	}
}

// 12. Astron Studio (`astudio-native`)
func NewAStudio() pluginbus.ProviderPlugin {
	const defaultOrigin = "https://astronstudio-api-volces-prod.xf-yun.com"
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "astudio",
			Version:     "1.0.0",
			DisplayName: "Astron Studio (星辰)",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"astudio-native"},
			Features:    []string{"native_responses"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "Astron Studio Bearer"}},
		},
		endpoints: []string{"responses"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			base := strings.TrimSpace(req.Connection.BaseURL)
			if base == "" {
				base = defaultOrigin
			}
			targetURL := httpx.JoinRawURL(base, "/model-gateway/v1/responses")
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
			if req.Stream {
				httpReq.Header.Set("Accept", "text/event-stream")
			} else {
				httpReq.Header.Set("Accept", "application/json")
			}
			for k, v := range req.Connection.Headers {
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "astudio", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// 13. ZCode (`zcode-native`)
// Supports GLM Coding Plan (api.z.ai / open.bigmodel.cn with dual Bearer + x-api-key)
// and Start Plan (zcode.z.ai with session JWT Bearer).
func NewZCode() pluginbus.ProviderPlugin {
	const (
		defaultCodingBase = "https://api.z.ai/api/anthropic"
		startPlanBase     = "https://zcode.z.ai/api/v1/zcode-plan/anthropic"
	)
	return &simplePlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "zcode",
			Version:     "1.0.0",
			DisplayName: "ZCode (GLM Coding / Start Plan)",
			Category:    "domestic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"zcode-native"},
			Features:    []string{"native_messages"},
			AuthFlows: []pluginbus.AuthFlowSpec{
				{Type: "device_flow", Label: "ZCode 账号授权登录"},
				{Type: "api_key", Label: "ZCode / Z.ai Key"},
			},
		},
		endpoints: []string{"messages"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			planMode := strings.ToLower(httpx.SettingsString(req.Connection, "zcodeRoute"))
			if planMode == "" {
				planMode = strings.ToLower(httpx.MapString(req.Credential.Context, "zcodeRoute"))
			}
			isStart := planMode == "start"

			base := strings.TrimSpace(req.Connection.BaseURL)
			if isStart {
				base = startPlanBase
			} else if base == "" {
				if ctxBase := httpx.MapString(req.Credential.Context, "base"); ctxBase != "" {
					base = ctxBase
				} else {
					base = defaultCodingBase
				}
			}

			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(base, "/messages"), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			applyAnthropicVersion(httpReq.Header, req.ForwardedHeaders)

			if isStart {
				jwt := httpx.MapString(req.Credential.Context, "sessionJwt", "jwt")
				if jwt == "" {
					jwt = req.Credential.Value
				}
				httpReq.Header.Set("Authorization", "Bearer "+jwt)
			} else {
				httpReq.Header.Set("Authorization", "Bearer "+req.Credential.Value)
				httpReq.Header.Set("x-api-key", req.Credential.Value)
			}
			for k, v := range req.Connection.Headers {
				if isStart && (strings.EqualFold(k, "x-api-key") || strings.EqualFold(k, "anthropic-beta")) {
					continue
				}
				httpReq.Header.Set(k, v)
			}
			return httpx.DoJSONOrSSE(ctx, "zcode", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// Unused import check
var _ wire.SSEFrame
