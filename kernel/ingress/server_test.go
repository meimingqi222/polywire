package ingress_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/observability"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/security"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/kernel/update"
	"github.com/meimingqi222/polywire/plugins/builtin"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/pipeline"
)

func TestUpdateCheckSignalsDesktopTrigger(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"version":"0.2.0",
			"notes":"test release",
			"assets":[
				{"name":"polywire-desktop-0.2.0-linux-amd64.tar.gz","url":"https://example.invalid/linux","size":10,"sha256":"abc"},
				{"name":"polywire-desktop-0.2.0-windows-amd64.zip","url":"https://example.invalid/windows","size":10,"sha256":"abc"},
				{"name":"Polywire-0.2.0-macos-universal2.zip","url":"https://example.invalid/mac","size":10,"sha256":"abc"}
			]
		}`)
	}))
	defer feed.Close()

	trigger := make(chan struct{}, 1)
	srv := ingress.NewServer(nil, ingress.ServerConfig{
		Version: "0.1.0",
		Mode:    "desktop",
		DataDir: t.TempDir(),
		Security: security.NewManager(security.Config{
			Mode:     "desktop",
			AdminKey: "sk-admin",
		}),
		UpdateChecker:          &update.Checker{FeedURL: feed.URL, Client: feed.Client()},
		UpdateAvailableTrigger: trigger,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/update/check", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sk-admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var st update.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if !st.UpdateAvailable {
		t.Fatalf("expected updateAvailable, got %+v", st)
	}
	select {
	case <-trigger:
	case <-time.After(time.Second):
		t.Fatal("expected desktop update trigger")
	}
}

func TestUpdateCheckDoesNotSignalServerMode(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"version":"0.2.0","assets":[{"name":"polywire-0.2.0-linux-amd64.tar.gz","url":"https://example.invalid/linux","size":10,"sha256":"abc"},{"name":"polywire-0.2.0-windows-amd64.tar.gz","url":"https://example.invalid/windows","size":10,"sha256":"abc"},{"name":"polywire-0.2.0-darwin-arm64.tar.gz","url":"https://example.invalid/mac","size":10,"sha256":"abc"},{"name":"polywire-0.2.0-darwin-amd64.tar.gz","url":"https://example.invalid/mac","size":10,"sha256":"abc"}]}`)
	}))
	defer feed.Close()

	trigger := make(chan struct{}, 1)
	srv := ingress.NewServer(nil, ingress.ServerConfig{
		Version: "0.1.0",
		Mode:    "server",
		DataDir: t.TempDir(),
		Security: security.NewManager(security.Config{
			Mode:     "server",
			AdminKey: "sk-admin",
		}),
		UpdateChecker:          &update.Checker{FeedURL: feed.URL, Client: feed.Client()},
		UpdateAvailableTrigger: trigger,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/update/check", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sk-admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	select {
	case <-trigger:
		t.Fatal("server-mode update check must not signal desktop trigger")
	default:
	}
}

func TestControlPlaneAndDataPlaneEndToEnd(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-4o-mini","owned_by":"openai"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hello from polywire"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":10}}`)
	}))
	defer upstream.Close()

	tmp := t.TempDir()
	cs := store.NewConnectionStore(filepath.Join(tmp, "connections.json"))
	gs := store.NewRoutingGroupStore(filepath.Join(tmp, "groups.json"))
	st, err := store.OpenStatsStore(filepath.Join(tmp, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hub := observability.NewLogHub(50)
	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	sec := security.NewManager(security.Config{
		Mode:         "server",
		MasterAPIKey: "sk-master",
		AdminKey:     "sk-admin",
		UsersPath:    filepath.Join(tmp, "users.json"),
	})

	engine := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))
	engine.RoutingGroups = gs
	engine.OnComplete = func(m dispatch.DispatchMetric) {
		e := store.RequestLogEntry{
			TimestampMs:    m.TimestampMs,
			UserID:         m.UserID,
			Model:          m.Model,
			UpstreamModel:  m.UpstreamModel,
			SourceEndpoint: m.SourceEndpoint,
			TargetEndpoint: m.TargetEndpoint,
			ConnectionID:   m.ConnectionID,
			Protocol:       m.Protocol,
			StatusCode:     m.StatusCode,
			InputTokens:    m.InputTokens,
			OutputTokens:   m.OutputTokens,
			DurationMs:     m.DurationMs,
		}
		st.Record(e)
		hub.Publish(e)
	}

	srv := ingress.NewServer(engine, ingress.ServerConfig{
		Version:       "0.2.0-test",
		Mode:          "server",
		Stats:         st,
		LogHub:        hub,
		Security:      sec,
		RoutingGroups: gs,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	doReq := func(method, path, auth string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Admin auth enforcement
	rUnauth := doReq(http.MethodGet, "/api/v1/meta", "", nil)
	rUnauth.Body.Close()
	if rUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin key, got %d", rUnauth.StatusCode)
	}

	// 2. Meta & 28 builtin plugins
	rMeta := doReq(http.MethodGet, "/api/v1/meta", "sk-admin", nil)
	var meta map[string]any
	_ = json.NewDecoder(rMeta.Body).Decode(&meta)
	rMeta.Body.Close()
	if int(meta["pluginCount"].(float64)) != 28 {
		t.Fatalf("expected 28 plugins in meta, got %+v", meta)
	}

	// 3. Create connection via unified auth-flows api_key
	rFlow := doReq(http.MethodPost, "/api/v1/auth-flows/start", "sk-admin", map[string]any{
		"pluginId": "openai-compatible",
		"protocol": "openai-compatible",
		"flowType": "api_key",
		"name":     "Mock OpenAI",
		"baseUrl":  upstream.URL,
		"apiKey":   "sk-up-1",
	})
	var flowResp struct {
		Status       string `json:"status"`
		ConnectionID string `json:"connectionId"`
	}
	_ = json.NewDecoder(rFlow.Body).Decode(&flowResp)
	rFlow.Body.Close()
	if flowResp.Status != "completed" || flowResp.ConnectionID == "" {
		t.Fatalf("auth flow failed: %+v", flowResp)
	}

	// 4. Discover models on new connection
	rDisc := doReq(http.MethodPost, "/api/v1/connections/"+flowResp.ConnectionID+"/discover-models", "sk-admin", nil)
	var discResp struct {
		Count int `json:"count"`
	}
	_ = json.NewDecoder(rDisc.Body).Decode(&discResp)
	rDisc.Body.Close()
	if discResp.Count != 1 {
		t.Fatalf("expected 1 discovered model, got %d", discResp.Count)
	}

	// 5. Create RoutingGroup alias "fast-tier" -> ["gpt-4o-mini"]
	rGrp := doReq(http.MethodPost, "/api/v1/routing-groups", "sk-admin", map[string]any{
		"name":    "Fast Tier",
		"alias":   "fast-tier",
		"models":  []string{"gpt-4o-mini"},
		"enabled": true,
	})
	rGrp.Body.Close()
	if rGrp.StatusCode != http.StatusOK {
		t.Fatalf("routing group creation failed: %d", rGrp.StatusCode)
	}

	// 6. Create non-admin user & run inference using virtual routing group alias "fast-tier"
	rUsr := doReq(http.MethodPost, "/api/v1/users", "sk-admin", map[string]any{"name": "bob", "role": "user"})
	var bob security.User
	_ = json.NewDecoder(rUsr.Body).Decode(&bob)
	rUsr.Body.Close()
	if bob.APIKey == "" {
		t.Fatal("expected generated API key for bob")
	}

	rChat := doReq(http.MethodPost, "/v1/chat/completions", bob.APIKey, map[string]any{
		"model":    "fast-tier",
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
	})
	var chatOut map[string]any
	_ = json.NewDecoder(rChat.Body).Decode(&chatOut)
	rChat.Body.Close()
	if rChat.StatusCode != http.StatusOK || !strings.Contains(fmt.Sprint(chatOut), "hello from polywire") {
		t.Fatalf("inference via routing group failed: status=%d body=%+v", rChat.StatusCode, chatOut)
	}

	// 7. Flush SQLite stats and verify /api/v1/stats/overview + /api/v1/logs/requests
	if err := st.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rOv := doReq(http.MethodGet, "/api/v1/stats/overview", "sk-admin", nil)
	var ov store.StatsOverview
	_ = json.NewDecoder(rOv.Body).Decode(&ov)
	rOv.Body.Close()
	if ov.TotalRequests != 1 || ov.InputTokens != 40 || ov.OutputTokens != 10 {
		t.Fatalf("unexpected stats overview: %+v", ov)
	}

	// 8. Hot-configure concurrency queue via PATCH /api/v1/config/concurrency
	rConc := doReq(http.MethodPatch, "/api/v1/config/concurrency", "sk-admin", map[string]any{
		"maxConcurrentPerCred": 4,
		"maxQueueSize":         50,
		"queueTimeoutMs":       15000,
	})
	var concOut map[string]any
	_ = json.NewDecoder(rConc.Body).Decode(&concOut)
	rConc.Body.Close()
	if int(concOut["maxConcurrentPerCred"].(float64)) != 4 {
		t.Fatalf("concurrency hot-config failed: %+v", concOut)
	}

	// 8b. Hot-configure cache affinity / multi-account routing and credential scheduling.
	rRouting := doReq(http.MethodPatch, "/api/v1/config/routing", "sk-admin", map[string]any{
		"strategy":             "round-robin",
		"affinity":             "turn",
		"sessionAffinity":      true,
		"sessionAffinityTtlMs": 60000,
	})
	var routingOut map[string]any
	_ = json.NewDecoder(rRouting.Body).Decode(&routingOut)
	rRouting.Body.Close()
	if routingOut["strategy"] != "round-robin" || routingOut["affinity"] != "turn" {
		t.Fatalf("routing hot-config failed: %+v", routingOut)
	}

	conn, ok := cs.Get(flowResp.ConnectionID)
	if !ok || len(conn.Credentials) == 0 {
		t.Fatalf("created connection missing credentials: %+v", conn)
	}
	credID := conn.Credentials[0].ID
	rCred := doReq(http.MethodPatch, "/api/v1/connections/"+flowResp.ConnectionID+"/credentials/"+credID, "sk-admin", map[string]any{
		"priority": 2,
		"weight":   3,
	})
	var credOut map[string]any
	_ = json.NewDecoder(rCred.Body).Decode(&credOut)
	rCred.Body.Close()
	if int(credOut["priority"].(float64)) != 2 || int(credOut["weight"].(float64)) != 3 {
		t.Fatalf("credential scheduling patch failed: %+v", credOut)
	}
	rConnPatch := doReq(http.MethodPatch, "/api/v1/connections/"+flowResp.ConnectionID, "sk-admin", map[string]any{
		"priority": 1,
		"weight":   2,
		"metadata": map[string]any{"routingStrategy": "round-robin", "affinity": "session"},
	})
	rConnPatch.Body.Close()
	if rConnPatch.StatusCode != http.StatusOK {
		t.Fatalf("connection scheduling patch failed: %d", rConnPatch.StatusCode)
	}
	conn, _ = cs.Get(flowResp.ConnectionID)
	if conn.Priority != 1 || conn.Weight != 2 || conn.Metadata["routingStrategy"] != "round-robin" || conn.Metadata["affinity"] != "session" {
		t.Fatalf("connection scheduling/metadata not persisted in memory: %+v", conn)
	}

	// 9. copilot-api v2 migration dry-run preview
	rMig := doReq(http.MethodPost, "/api/v1/migrate/copilot-api", "sk-admin", map[string]any{
		"apply": false,
		"payload": map[string]any{
			"version": 2,
			"connections": []map[string]any{
				{"id": "c-cp", "name": "Copilot", "protocol": "copilot-native", "enabled": true, "credentials": []any{}},
				{"id": "c-unk", "name": "Legacy", "protocol": "windsurf-native", "enabled": true, "credentials": []any{}},
			},
		},
	})
	var migOut struct {
		TotalConnections     int      `json:"totalConnections"`
		SupportedConnections int      `json:"supportedConnections"`
		UnsupportedProtocols []string `json:"unsupportedProtocols"`
	}
	_ = json.NewDecoder(rMig.Body).Decode(&migOut)
	rMig.Body.Close()
	if migOut.TotalConnections != 2 || migOut.SupportedConnections != 1 || len(migOut.UnsupportedProtocols) != 1 {
		t.Fatalf("unexpected migration preview: %+v", migOut)
	}

	// 10. Verify SSE live request log stream emits snapshot frame promptly
	sseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/logs/requests?stream=true", nil)
	sseReq.Header.Set("Authorization", "Bearer sk-admin")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE log stream connect failed: %v", err)
	}
	defer sseResp.Body.Close()
	buf := make([]byte, 2048)
	n, _ := sseResp.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "event: snapshot") || !strings.Contains(string(buf[:n]), "fast-tier") {
		t.Fatalf("expected SSE snapshot with fast-tier log, got: %s", string(buf[:n]))
	}

	// 11. Verify Gemini endpoint rejects unsupported actions (e.g. :countTokens or :foo) with 400
	rBadGem := doReq(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", bob.APIKey, map[string]any{"contents": []any{}})
	rBadGem.Body.Close()
	if rBadGem.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported Gemini action, got %d", rBadGem.StatusCode)
	}
}

type headerCapturePlugin struct {
	gotHeaders http.Header
}

func (p *headerCapturePlugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{ID: "hdr-cap", Protocols: []string{"hdr-cap-native"}}
}
func (p *headerCapturePlugin) Transport() pluginbus.TransportCapability { return p }
func (p *headerCapturePlugin) Auth() pluginbus.AuthCapability           { return nil }
func (p *headerCapturePlugin) Catalog() pluginbus.CatalogCapability     { return nil }
func (p *headerCapturePlugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *headerCapturePlugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *headerCapturePlugin) SupportedEndpoints() []string             { return []string{"chat", "embeddings"} }
func (p *headerCapturePlugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *headerCapturePlugin) Dialect() dialect.Dialect { return nil }
func (p *headerCapturePlugin) Invoke(_ context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	if req.ForwardedHeaders != nil {
		p.gotHeaders = req.ForwardedHeaders.Clone()
	}
	if req.Endpoint == "embeddings" {
		return &pluginbus.InvokeResponse{
			StatusCode:  http.StatusOK,
			ContentType: "application/json",
			Body:        []byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5]}]}`),
		}, nil
	}
	return &pluginbus.InvokeResponse{
		StatusCode:  http.StatusOK,
		ContentType: "application/json",
		Body:        []byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`),
	}, nil
}

func TestBodyLimitHeaderSanitizationEmbeddingsAndHostInjectionDefense(t *testing.T) {
	bus := pluginbus.NewRegistry()
	capPlug := &headerCapturePlugin{}
	_ = bus.Register(capPlug)

	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "c-hdr",
		Protocol: "hdr-cap-native",
		Enabled:  true,
		Priority: 1,
		Models: []store.ModelMapping{
			{PublicID: "cap-chat", UpstreamID: "cap-chat", Endpoints: []string{"chat"}, Enabled: true},
			{PublicID: "cap-emb", UpstreamID: "cap-emb", Endpoints: []string{"embeddings"}, Enabled: true},
		},
		Credentials: []store.ApiCredential{{ID: "k1", Value: "sk-up", Enabled: true, Status: store.StatusReady}},
	})
	sec := security.NewManager(security.Config{Mode: "server", MasterAPIKey: "gw-secret", AdminKey: "gw-admin"})
	eng := dispatch.NewEngine(cs, bus, nil)
	srv := ingress.NewServer(eng, ingress.ServerConfig{Mode: "server", Security: sec})

	// 1. Sensitive caller headers stripped before reaching plugin; safe headers preserved
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"cap-chat","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer gw-secret")
	req.Header.Set("X-Api-Key", "caller-secret")
	req.Header.Set("Cookie", "sid=secret")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat request failed: %d %s", rec.Code, rec.Body.String())
	}
	if capPlug.gotHeaders.Get("Authorization") != "" || capPlug.gotHeaders.Get("X-Api-Key") != "" || capPlug.gotHeaders.Get("Cookie") != "" || capPlug.gotHeaders.Get("X-Forwarded-For") != "" {
		t.Fatalf("sensitive headers leaked into ForwardedHeaders: %+v", capPlug.gotHeaders)
	}
	if capPlug.gotHeaders.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("expected safe header Anthropic-Version preserved, got %+v", capPlug.gotHeaders)
	}

	// 2. /v1/embeddings works end-to-end
	embReq := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"cap-emb","input":"hello"}`))
	embReq.Header.Set("Authorization", "Bearer gw-secret")
	embRec := httptest.NewRecorder()
	srv.ServeHTTP(embRec, embReq)
	if embRec.Code != http.StatusOK || !strings.Contains(embRec.Body.String(), `"embedding"`) {
		t.Fatalf("embeddings route failed: %d %s", embRec.Code, embRec.Body.String())
	}

	// 3. Oversized request body (>8MB on count_tokens) returns 413 instead of silent truncation
	oversized := bytes.Repeat([]byte("a"), 8*1024*1024+128)
	ctReq := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(oversized))
	ctReq.Header.Set("Authorization", "Bearer gw-secret")
	ctRec := httptest.NewRecorder()
	srv.ServeHTTP(ctRec, ctReq)
	if ctRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized count_tokens body, got %d: %s", ctRec.Code, ctRec.Body.String())
	}

	// 4. Spoofed Host / X-Forwarded-Proto headers cannot poison /api/v1/client-snippets
	snipReq := httptest.NewRequest(http.MethodGet, "/api/v1/client-snippets", nil)
	snipReq.Host = "evil.attacker.example:9999"
	snipReq.Header.Set("X-Forwarded-Proto", "javascript")
	snipReq.Header.Set("Authorization", "Bearer gw-admin")
	snipRec := httptest.NewRecorder()
	srv.ServeHTTP(snipRec, snipReq)
	if snipRec.Code != http.StatusOK {
		t.Fatalf("client snippets failed: %d %s", snipRec.Code, snipRec.Body.String())
	}
	if strings.Contains(snipRec.Body.String(), "evil.attacker.example") || strings.Contains(snipRec.Body.String(), "javascript://") {
		t.Fatalf("Host / X-Forwarded-Proto injection leaked into client snippets: %s", snipRec.Body.String())
	}
}

func TestCredentialSchedulingPatchReportsStorageFailure(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConnectionStore(filepath.Join(blocker, "connections.json"))
	cs.Upsert(store.ProviderConnection{
		ID:       "conn-storage",
		Protocol: "openai-compatible",
		Enabled:  true,
		Credentials: []store.ApiCredential{{
			ID:      "cred-storage",
			Enabled: true,
		}},
	})
	eng := dispatch.NewEngine(cs, pluginbus.NewRegistry(), nil)
	sec := security.NewManager(security.Config{Mode: "server", MasterAPIKey: "sk-master", AdminKey: "sk-admin"})
	srv := httptest.NewServer(ingress.NewServer(eng, ingress.ServerConfig{Mode: "server", Security: sec}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodPatch, srv.URL+"/api/v1/connections/conn-storage/credentials/cred-storage", strings.NewReader(`{"priority":2}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected storage failure status 500, got %d", resp.StatusCode)
	}
	conn, ok := cs.Get("conn-storage")
	if !ok || len(conn.Credentials) != 1 {
		t.Fatalf("connection missing after failed save rollback: %+v", conn)
	}
	if conn.Credentials[0].Priority != 0 {
		t.Fatalf("failed save left credential patch active in memory: priority=%d", conn.Credentials[0].Priority)
	}
}
