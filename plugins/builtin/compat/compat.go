package compat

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
)

// RegisterAll registers the four standard Track 1 compatible protocol plugins:
// openai-compatible, openai-responses-compatible, anthropic-compatible, gemini-compatible.
func RegisterAll(bus *pluginbus.Registry) error {
	for _, p := range []pluginbus.ProviderPlugin{
		NewOpenAICompatible(),
		NewOpenAIResponsesCompatible(),
		NewAnthropicCompatible(),
		NewGeminiCompatible(),
	} {
		if err := bus.Register(p); err != nil {
			return err
		}
	}
	return nil
}

type baseCompatPlugin struct {
	manifest  pluginbus.PluginManifest
	endpoints []string
	invokeFn  func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error)
}

func (p *baseCompatPlugin) Manifest() pluginbus.PluginManifest       { return p.manifest }
func (p *baseCompatPlugin) Transport() pluginbus.TransportCapability { return p }
func (p *baseCompatPlugin) Auth() pluginbus.AuthCapability           { return nil }
func (p *baseCompatPlugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *baseCompatPlugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *baseCompatPlugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *baseCompatPlugin) SupportedEndpoints() []string             { return p.endpoints }
func (p *baseCompatPlugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *baseCompatPlugin) Dialect() dialect.Dialect             { return nil }
func (p *baseCompatPlugin) FallbackModels() []store.ModelMapping { return nil }

func (p *baseCompatPlugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	return p.invokeFn(ctx, req)
}

func (p *baseCompatPlugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	targetURL := httpx.JoinV1URL(conn.BaseURL, "/models")
	if conn.ModelDiscovery != nil && conn.ModelDiscovery.Endpoint != "" {
		if strings.HasPrefix(conn.ModelDiscovery.Endpoint, "http") {
			targetURL = conn.ModelDiscovery.Endpoint
		} else {
			targetURL = httpx.JoinV1URL(conn.BaseURL, conn.ModelDiscovery.Endpoint)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	httpx.ApplyBaseHeaders(req.Header, conn, cred)
	resp, err := httpx.DoJSONOrSSE(ctx, p.manifest.ID, req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var body struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by,omitempty"`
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
		out = append(out, store.ModelMapping{
			PublicID:   m.ID,
			UpstreamID: m.ID,
			Vendor:     m.OwnedBy,
			Endpoints:  p.endpoints,
			Enabled:    true,
		})
	}
	return out, nil
}

// NewOpenAICompatible returns the built-in Track 1 plugin for OpenAI-compatible Chat/Embeddings upstreams.
func NewOpenAICompatible() pluginbus.ProviderPlugin {
	return &baseCompatPlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "openai-compatible",
			Version:     "1.0.0",
			DisplayName: "OpenAI Compatible",
			Category:    "compatible",
			Icon:        "openai",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"openai-compatible"},
			Features:    []string{"native_chat", "embeddings", "model_discovery", "cooldown"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "API Key"}},
		},
		endpoints: []string{"chat", "embeddings"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			path := "/chat/completions"
			if req.Endpoint == "embeddings" {
				path = "/embeddings"
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(req.Connection.BaseURL, path), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpx.ApplyBaseHeaders(httpReq.Header, req.Connection, req.Credential)
			return httpx.DoJSONOrSSE(ctx, "openai-compatible", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// NewOpenAIResponsesCompatible returns the built-in Track 1 plugin for OpenAI Responses-compatible upstreams.
func NewOpenAIResponsesCompatible() pluginbus.ProviderPlugin {
	return &baseCompatPlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "openai-responses-compatible",
			Version:     "1.0.0",
			DisplayName: "OpenAI Responses Compatible",
			Category:    "compatible",
			Icon:        "openai",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"openai-responses-compatible"},
			Features:    []string{"native_responses", "native_chat", "embeddings", "compact", "model_discovery", "cooldown"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "API Key"}},
		},
		endpoints: []string{"responses", "chat", "embeddings"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			path := "/responses"
			switch req.Endpoint {
			case "chat":
				path = "/chat/completions"
			case "embeddings":
				path = "/embeddings"
			}
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(req.Connection.BaseURL, path), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpx.ApplyBaseHeaders(httpReq.Header, req.Connection, req.Credential)
			return httpx.DoJSONOrSSE(ctx, "openai-responses-compatible", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// NewAnthropicCompatible returns the built-in Track 1 plugin for Anthropic /v1/messages upstreams.
func NewAnthropicCompatible() pluginbus.ProviderPlugin {
	return &baseCompatPlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "anthropic-compatible",
			Version:     "1.0.0",
			DisplayName: "Anthropic Compatible",
			Category:    "compatible",
			Icon:        "anthropic",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"anthropic-compatible"},
			Features:    []string{"native_messages", "model_discovery", "cooldown"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "API Key"}},
		},
		endpoints: []string{"messages"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, httpx.JoinV1URL(req.Connection.BaseURL, "/messages"), bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpx.ApplyBaseHeaders(httpReq.Header, req.Connection, req.Credential)
			if req.Credential.AuthMode != store.AuthModeBearer {
				httpReq.Header.Del("Authorization")
				hdr := req.Credential.HeaderName
				if hdr == "" {
					hdr = "x-api-key"
				}
				httpReq.Header.Set(hdr, req.Credential.Value)
			}
			ver := "2023-06-01"
			if req.ForwardedHeaders != nil {
				if v := req.ForwardedHeaders.Get("anthropic-version"); v != "" {
					ver = v
				}
				if beta := req.ForwardedHeaders.Get("anthropic-beta"); beta != "" {
					httpReq.Header.Set("anthropic-beta", beta)
				}
			}
			httpReq.Header.Set("anthropic-version", ver)
			return httpx.DoJSONOrSSE(ctx, "anthropic-compatible", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}

// NewGeminiCompatible returns the built-in Track 1 plugin for Gemini generateContent upstreams.
func NewGeminiCompatible() pluginbus.ProviderPlugin {
	return &baseCompatPlugin{
		manifest: pluginbus.PluginManifest{
			ID:          "gemini-compatible",
			Version:     "1.0.0",
			DisplayName: "Gemini Compatible",
			Category:    "compatible",
			Icon:        "gemini",
			Track:       pluginbus.TrackBuiltin,
			Protocols:   []string{"gemini-compatible"},
			Features:    []string{"native_gemini", "model_discovery", "cooldown"},
			AuthFlows:   []pluginbus.AuthFlowSpec{{Type: "api_key", Label: "API Key"}},
		},
		endpoints: []string{"gemini"},
		invokeFn: func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			method := "generateContent"
			query := ""
			if req.Stream {
				method = "streamGenerateContent"
				query = "?alt=sse"
			}
			base := strings.TrimRight(req.Connection.BaseURL, "/")
			if !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") {
				base += "/v1beta"
			}
			targetURL := fmt.Sprintf("%s/models/%s:%s%s", base, url.PathEscape(req.UpstreamModelID), method, query)
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(req.Body))
			if err != nil {
				return nil, err
			}
			httpx.ApplyBaseHeaders(httpReq.Header, req.Connection, req.Credential)
			if req.Credential.AuthMode != store.AuthModeBearer {
				httpReq.Header.Del("Authorization")
				hdr := req.Credential.HeaderName
				if hdr == "" {
					hdr = "x-goog-api-key"
				}
				httpReq.Header.Set(hdr, req.Credential.Value)
			}
			return httpx.DoJSONOrSSE(ctx, "gemini-compatible", httpReq, req.Connection.ProxyURL, req.Stream)
		},
	}
}
