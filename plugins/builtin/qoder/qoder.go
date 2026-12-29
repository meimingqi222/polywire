package qoder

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
)

// Plugin implements Qoder & Qoder CN native COSY-signed transport with custom base64+swap body codec.
type Plugin struct{}

func New() pluginbus.ProviderPlugin {
	return &Plugin{}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{
		ID:          "qoder",
		Version:     "1.0.0",
		DisplayName: "Qoder / Qoder CN",
		Category:    "domestic",
		Track:       pluginbus.TrackBuiltin,
		Protocols:   []string{"qoder-native", "qoder-cn-native"},
		Features:    []string{"native_chat", "model_discovery", "quota", "account"},
		AuthFlows: []pluginbus.AuthFlowSpec{
			{Type: "device_flow", Label: "Qoder 账号授权登录"},
			{Type: "api_key", Label: "Qoder Token + User Context"},
		},
		CredentialSchema: pluginbus.CredentialSchema{
			PrimaryField:        "value",
			ContextKeys:         []string{"uid", "name", "email", "machineId", "site"},
			RequiredContextKeys: []string{"uid", "machineId"},
		},
	}
}

func (p *Plugin) Transport() pluginbus.TransportCapability { return p }
func (p *Plugin) Auth() pluginbus.AuthCapability           { return nil }
func (p *Plugin) Catalog() pluginbus.CatalogCapability     { return p }
func (p *Plugin) Quota() pluginbus.QuotaCapability         { return p }
func (p *Plugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *Plugin) SupportedEndpoints() []string             { return []string{"chat"} }
func (p *Plugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *Plugin) Dialect() dialect.Dialect { return nil }
func (p *Plugin) FallbackModels() []store.ModelMapping {
	return qoderFallbackModels(false)
}

func qoderFallbackModels(cn bool) []store.ModelMapping {
	type entry struct {
		id, name string
		efforts  []string
	}
	all := []entry{
		{"ultimate", "Ultimate", []string{"low", "medium", "high", "xhigh", "max"}},
		{"performance", "Performance", []string{"low", "medium", "high", "xhigh", "max"}},
		{"efficient", "Efficient", nil},
		{"smodel", "Sonus", []string{"low", "medium", "high", "xhigh", "max"}},
		{"cmodel", "Cantus", []string{"low", "medium", "high", "xhigh", "max"}},
		{"qmodel_38max", "Qwen3.8-Max", []string{"low", "medium", "xhigh"}},
		{"qfmodel", "Qwen3.8-Flash", []string{"low", "medium", "xhigh"}},
		{"qmodel_latest", "Qwen3.7-Max", nil},
		{"qmodel", "Qwen3.7-Plus", nil},
		{"kmodel_latest", "Kimi-K3", []string{"low", "high", "max"}},
		{"kmodel", "Kimi-K2.8-Preview", []string{"low", "high", "max"}},
		{"gmodel", "GLM-5.3", []string{"low", "high", "max"}},
		{"gfmodel", "GLM-5.3-Flash", []string{"high", "max"}},
		{"dmodel", "DeepSeek-V4-Pro", []string{"high", "max"}},
		{"dfmodel", "DeepSeek-Flash", []string{"low", "high", "max"}},
		{"mmodel", "MiniMax-M3", nil},
	}
	if cn {
		all = append(all[:3], entry{"lite", "Lite", nil})
	}
	out := make([]store.ModelMapping, 0, len(all))
	for _, e := range all {
		out = append(out, store.ModelMapping{
			PublicID:   e.id,
			UpstreamID: e.id,
			Name:       e.name,
			Vendor:     "qoder",
			Endpoints:  []string{"chat"},
			Efforts:    e.efforts,
			Enabled:    true,
		})
	}
	return out
}

func resolveAPIHost(conn store.ProviderConnection, cred store.ApiCredential) string {
	if u := strings.TrimSpace(conn.BaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	site := strings.ToLower(httpx.MapString(cred.Context, "site"))
	if site == "" {
		site = strings.ToLower(httpx.SettingsString(conn, "provider", "site"))
	}
	if site == "qoder-cn" || site == "cn" || conn.Protocol == "qoder-cn-native" {
		return CNAPIHost
	}
	return GlobalAPIHost
}

func userFromCredential(cred store.ApiCredential) QoderUser {
	machineID := httpx.MapString(cred.Context, "machineId", "machine_id")
	if machineID == "" {
		machineID = "pw-" + cred.ID
	}
	return QoderUser{
		UID:       httpx.MapString(cred.Context, "uid", "userId"),
		Name:      httpx.MapString(cred.Context, "name"),
		Email:     httpx.MapString(cred.Context, "email"),
		Token:     cred.Value,
		MachineID: machineID,
	}
}

func (p *Plugin) DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error) {
	targetURL := resolveAPIHost(conn, cred) + ListModelsPath
	wireBody := EncodeRequestBody([]byte(`{}`))
	headers, err := BuildCosyHeaders(targetURL, userFromCredential(cred), wireBody, 0)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(wireBody))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := httpx.DoJSONOrSSE(ctx, "qoder", httpReq, conn.ProxyURL, false)
	if err != nil {
		return p.FallbackModels(), nil
	}
	var parsed struct {
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	raw := resp.Body
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		raw = DecodeRequestBody(strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return p.FallbackModels(), nil
	}
	items := parsed.Models
	if len(items) == 0 {
		items = parsed.Data
	}
	out := make([]store.ModelMapping, 0, len(items))
	for _, m := range items {
		if m.ID == "" {
			continue
		}
		out = append(out, store.ModelMapping{
			PublicID:   m.ID,
			UpstreamID: m.ID,
			Name:       m.Name,
			Vendor:     "qoder",
			Endpoints:  []string{"chat"},
			Enabled:    true,
		})
	}
	if len(out) == 0 {
		return p.FallbackModels(), nil
	}
	return out, nil
}

func (p *Plugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	targetURL := resolveAPIHost(req.Connection, req.Credential) + ChatPath
	plainBody, err := httpx.ForceStreamTrue(req.Body)
	if err != nil {
		return nil, fmt.Errorf("qoder prepare body: %w", err)
	}
	wireBody := EncodeRequestBody(plainBody)
	headers, err := BuildCosyHeaders(targetURL, userFromCredential(req.Credential), wireBody, 0)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(wireBody))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	for k, v := range req.Connection.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := httpx.DoJSONOrSSE(ctx, "qoder", httpReq, req.Connection.ProxyURL, true)
	if err != nil {
		return nil, err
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
