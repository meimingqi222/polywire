package dispatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/resilience"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/pipeline"
)

func TestEndToEndFastPathSlowPathAndSemanticFailover(t *testing.T) {
	// 1. Mock Anthropic upstream (serves Messages SSE & JSON)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			events := []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello from Anthropic\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for _, ev := range events {
				_, _ = w.Write([]byte(ev))
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":            "msg_2",
			"type":          "message",
			"role":          "assistant",
			"model":         "claude-sonnet-4",
			"content":       []any{map[string]any{"type": "text", "text": "Sync reply"}},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 5, "output_tokens": 2},
		})
	}))
	defer anthropicUpstream.Close()

	// 2. Mock OpenAI Chat upstream (serves Fast Path and Semantic Failover target)
	var receivedExtra string
	openaiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["vendor_passthrough_field"].(string); ok {
			receivedExtra = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl_fallback",
			"object":  "chat.completion",
			"created": 1700000000,
			"model":   body["model"],
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": `{"ok":true}`},
				"finish_reason": "stop",
				"logprobs":      nil,
			}},
		})
	}))
	defer openaiUpstream.Close()

	// Wire up Polywire Kernel + Builtin Plugins + HTTP Server
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "conn_anthropic",
		Name:     "Anthropic Primary",
		Protocol: "anthropic-compatible",
		BaseURL:  anthropicUpstream.URL,
		Enabled:  true,
		Priority: 1, // Higher priority than OpenAI fallback
		Models: []store.ModelMapping{{
			PublicID:   "smart-model",
			UpstreamID: "claude-sonnet-4",
			Endpoints:  []string{"messages"},
			Enabled:    true,
		}},
		Credentials: []store.ApiCredential{{
			ID: "cred_a", AuthMode: store.AuthModeHeader, Value: "sk-ant", Enabled: true, Status: store.StatusReady,
		}},
	})
	cs.Upsert(store.ProviderConnection{
		ID:       "conn_openai",
		Name:     "OpenAI Secondary",
		Protocol: "openai-compatible",
		BaseURL:  openaiUpstream.URL,
		Enabled:  true,
		Priority: 2,
		Models: []store.ModelMapping{
			{PublicID: "smart-model", UpstreamID: "gpt-5", Endpoints: []string{"chat"}, Enabled: true},
			{PublicID: "fast-chat", UpstreamID: "gpt-5-mini", Endpoints: []string{"chat"}, Enabled: true},
		},
		Credentials: []store.ApiCredential{{
			ID: "cred_o", AuthMode: store.AuthModeBearer, Value: "sk-oai", Enabled: true, Status: store.StatusReady,
		}},
	})

	bus := pluginbus.NewRegistry()
	if err := compat.RegisterAll(bus); err != nil {
		t.Fatalf("register compat: %v", err)
	}
	engine := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))
	gateway := httptest.NewServer(ingress.NewServer(engine, ingress.ServerConfig{Mode: "server"}))
	defer gateway.Close()

	// Case A: Fast Path preserves unknown vendor fields untouched
	respA, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model": "fast-chat",
		"vendor_passthrough_field": "untouched_value",
		"messages": [{"role": "user", "content": "hi"}]
	}`))
	if err != nil || respA.StatusCode != 200 {
		t.Fatalf("fast path failed: err=%v status=%d", err, respA.StatusCode)
	}
	respA.Body.Close()
	if receivedExtra != "untouched_value" {
		t.Fatalf("fast path dropped unknown field, got %q", receivedExtra)
	}

	// Case B: Slow Path streaming Chat -> Anthropic Messages (higher priority connection wins!)
	respB, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model": "smart-model",
		"stream": true,
		"messages": [{"role": "user", "content": "say hello"}]
	}`))
	if err != nil || respB.StatusCode != 200 {
		t.Fatalf("slow path stream failed: err=%v status=%d", err, respB.StatusCode)
	}
	rawSSE, _ := io.ReadAll(respB.Body)
	respB.Body.Close()
	if !strings.Contains(string(rawSSE), "Hello from Anthropic") || !strings.Contains(string(rawSSE), "data: [DONE]") {
		t.Fatalf("unexpected translated SSE output: %s", string(rawSSE))
	}

	// Case C: Semantic Failover! Chat requests json_object on smart-model ->
	// Priority 1 Anthropic rejects json_object WITHOUT cooling down cred_a ->
	// automatically fails over to Priority 2 OpenAI Chat and succeeds!
	respC, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model": "smart-model",
		"response_format": {"type": "json_object"},
		"messages": [{"role": "user", "content": "return json"}]
	}`))
	if err != nil || respC.StatusCode != 200 {
		t.Fatalf("semantic failover failed: err=%v status=%d", err, respC.StatusCode)
	}
	bodyC, _ := io.ReadAll(respC.Body)
	respC.Body.Close()
	if !strings.Contains(string(bodyC), `\"ok\":true`) {
		t.Fatalf("expected failover response from OpenAI, got %s", string(bodyC))
	}
	// Verify Anthropic credential was NOT cooled down by semantic rejection
	connA, _ := cs.Get("conn_anthropic")
	if connA.Credentials[0].Status != store.StatusReady {
		t.Fatalf("semantic rejection must NOT cool down healthy credential, got status %s", connA.Credentials[0].Status)
	}
}

func TestTrack2ExternalUDSPluginIntegration(t *testing.T) {
	// Spin up a real out-of-process-style Track 2 plugin listening on a Unix Domain Socket.
	// Use a short /tmp path so macOS's 104-byte sun_path limit is never exceeded.
	sockDir, err := os.MkdirTemp("/tmp", "pw-uds-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "p.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /v1/manifest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Polywire-Plugin-Token") != "secret-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"id":          "mock-external-cli",
				"version":     "0.1.0",
				"displayName": "Mock External UDS Plugin",
				"category":    "external",
				"protocols":   []string{"mock-uds-native"},
			},
			"endpoints": []string{"chat"},
		})
	})
	mux.HandleFunc("POST /v1/invoke", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "uds_1",
			"object":  "chat.completion",
			"created": 1700000000,
			"model":   r.Header.Get("X-Polywire-Model"),
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "Hello via UDS Track 2!"},
				"finish_reason": "stop",
				"logprobs":      nil,
			}},
		})
	})
	mux.HandleFunc("POST /v1/actions/ping", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"pong":true}`))
	})

	udsSrv := &http.Server{Handler: mux}
	go func() { _ = udsSrv.Serve(ln) }()
	defer udsSrv.Close()

	ctx := context.Background()
	extPlugin, err := pluginbus.ConnectExternalUDS(ctx, sockPath, "secret-tok")
	if err != nil {
		t.Fatalf("connect external UDS plugin: %v", err)
	}
	if err := extPlugin.Health(ctx); err != nil {
		t.Fatalf("uds health failed: %v", err)
	}

	bus := pluginbus.NewRegistry()
	if err := bus.Register(extPlugin); err != nil {
		t.Fatalf("register external plugin: %v", err)
	}

	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:          "conn_uds",
		Name:        "UDS Worker",
		Protocol:    "mock-uds-native",
		Enabled:     true,
		Priority:    1,
		Models:      []store.ModelMapping{{PublicID: "uds-model", UpstreamID: "uds-v1", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "c1", Enabled: true, Status: store.StatusReady}},
	})

	// Send an Anthropic Messages request -> translated via Slow Path -> executed over Track 2 UDS Chat plugin!
	engine := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))
	res, err := engine.Dispatch(ctx, &dispatch.Request{
		SourceEndpoint: "messages",
		Model:          "uds-model",
		Stream:         false,
		RawBody:        []byte(`{"model":"uds-model","max_tokens":100,"messages":[{"role":"user","content":"ping"}]}`),
	})
	if err != nil {
		t.Fatalf("dispatch through UDS plugin failed: %v", err)
	}
	if !bytes.Contains(res.Body, []byte("Hello via UDS Track 2!")) {
		t.Fatalf("unexpected translated response from UDS plugin: %s", string(res.Body))
	}

	// Verify plugin-specific action execution
	actRes, err := extPlugin.Hooks().ExecuteAction(ctx, store.ProviderConnection{ID: "conn_uds"}, "ping", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(actRes), `"pong":true`) {
		t.Fatalf("uds action failed: err=%v res=%s", err, string(actRes))
	}
	_ = fmt.Sprint()
}

func TestResponsesUsageDoesNotDoubleCountCachedTokensAndResultCloseReleasesSlot(t *testing.T) {
	// 1. Verify Responses usage input_tokens (inclusive) is NOT double-counted with input_tokens_details.cached_tokens
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_u1","object":"response","model":"gpt-5","status":"completed","output":[{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":8891,"input_tokens_details":{"cached_tokens":8192},"output_tokens":179,"total_tokens":9070}}`))
	}))
	defer upstream.Close()

	bus := pluginbus.NewRegistry()
	_ = compat.RegisterAll(bus)
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:          "c1",
		Protocol:    "openai-responses-compatible",
		BaseURL:     upstream.URL,
		Enabled:     true,
		Priority:    1,
		Models:      []store.ModelMapping{{PublicID: "gpt-5", UpstreamID: "gpt-5", Endpoints: []string{"responses"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "k1", Value: "sk-1", Enabled: true, Status: store.StatusReady}},
	})
	eng := dispatch.NewEngine(cs, bus, nil)
	eng.Queue.UpdateConfig(resilience.QueueConfig{MaxConcurrentPerCred: 1})
	var gotMetric dispatch.DispatchMetric
	eng.OnComplete = func(m dispatch.DispatchMetric) { gotMetric = m }
	res, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "responses",
		Model:          "gpt-5",
		Stream:         false,
		RawBody:        []byte(`{"model":"gpt-5","input":"hi"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	res.Close()
	if gotMetric.InputTokens != 8891 || gotMetric.CacheReadTokens != 8192 || gotMetric.OutputTokens != 179 {
		t.Fatalf("Responses usage double-counted or wrong: %+v", gotMetric)
	}

	// 2. Verify Result.Close() releases concurrency slot even if StreamWrite is never called
	sseUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer sseUpstream.Close()
	cs.Upsert(store.ProviderConnection{
		ID:          "c2",
		Protocol:    "openai-compatible",
		BaseURL:     sseUpstream.URL,
		Enabled:     true,
		Priority:    1,
		Models:      []store.ModelMapping{{PublicID: "stream-m", UpstreamID: "stream-m", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "k2", Value: "sk-2", Enabled: true, Status: store.StatusReady}},
	})
	sRes, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "chat",
		Model:          "stream-m",
		Stream:         true,
		RawBody:        []byte(`{"model":"stream-m","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.Queue.Stats().ActiveTotal != 1 {
		t.Fatalf("expected 1 active slot before Close, got %d", eng.Queue.Stats().ActiveTotal)
	}
	// Abandon stream without calling StreamWrite; Close() must release slot & close body.
	sRes.Close()
	sRes.Close() // idempotent
	if eng.Queue.Stats().ActiveTotal != 0 {
		t.Fatalf("expected 0 active slots after Close, got %d", eng.Queue.Stats().ActiveTotal)
	}
}

type statusReturnPlugin struct {
	id         string
	protocol   string
	endpoints  []string
	invokeFunc func(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error)
}

func (p *statusReturnPlugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{ID: p.id, Protocols: []string{p.protocol}}
}
func (p *statusReturnPlugin) Transport() pluginbus.TransportCapability { return p }
func (p *statusReturnPlugin) Auth() pluginbus.AuthCapability           { return nil }
func (p *statusReturnPlugin) Catalog() pluginbus.CatalogCapability     { return nil }
func (p *statusReturnPlugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *statusReturnPlugin) Hooks() pluginbus.HooksCapability         { return nil }
func (p *statusReturnPlugin) SupportedEndpoints() []string             { return p.endpoints }
func (p *statusReturnPlugin) TranslationTraits() dialect.TranslationTraits {
	return dialect.TranslationTraits{}
}
func (p *statusReturnPlugin) Dialect() dialect.Dialect { return nil }
func (p *statusReturnPlugin) Invoke(ctx context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
	return p.invokeFunc(ctx, req)
}

type trackingCloser struct {
	io.Reader
	closed bool
}

func (tc *trackingCloser) Close() error {
	tc.closed = true
	return nil
}

func TestNon2xxInvokeResponseConvertedToUpstreamErrorAndEmbeddingsFastPath(t *testing.T) {
	// 1. Custom transport returning in-band non-2xx on Slow Path (non-streaming & streaming)
	var streamClosed *trackingCloser
	plug := &statusReturnPlugin{
		id:        "inband-err",
		protocol:  "inband-err-native",
		endpoints: []string{"chat"},
		invokeFunc: func(_ context.Context, req *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			if req.Stream {
				streamClosed = &trackingCloser{Reader: strings.NewReader(`{"error":{"message":"upstream stream 502"}}`)}
				return &pluginbus.InvokeResponse{
					StatusCode: http.StatusBadGateway,
					Stream:     true,
					StreamBody: streamClosed,
				}, nil
			}
			return &pluginbus.InvokeResponse{
				StatusCode: http.StatusBadRequest,
				Body:       []byte(`{"error":{"message":"bad upstream param"}}`),
			}, nil
		},
	}

	bus := pluginbus.NewRegistry()
	_ = bus.Register(plug)
	_ = compat.RegisterAll(bus)

	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:          "c-inband",
		Protocol:    "inband-err-native",
		Enabled:     true,
		Priority:    1,
		Models:      []store.ModelMapping{{PublicID: "err-m", UpstreamID: "err-m", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "k1", Value: "sk-1", Enabled: true, Status: store.StatusReady}},
	})
	eng := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))

	// Slow path (messages -> chat) non-streaming 400 must return UpstreamError(400), NOT 200 OK
	_, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "messages",
		Model:          "err-m",
		Stream:         false,
		RawBody:        []byte(`{"model":"err-m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
	})
	var upErr *pluginbus.UpstreamError
	if !errors.As(err, &upErr) || upErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected UpstreamError 400 on Slow Path non-stream, got err=%v", err)
	}

	// Slow path (messages -> chat) streaming 502 must return UpstreamError(502) and close StreamBody
	_, err = eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "messages",
		Model:          "err-m",
		Stream:         true,
		RawBody:        []byte(`{"model":"err-m","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	})
	upErr = nil
	if !errors.As(err, &upErr) || upErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected UpstreamError 502 on Slow Path stream, got err=%v", err)
	}
	if streamClosed == nil || !streamClosed.closed {
		t.Fatal("expected non-2xx StreamBody to be closed")
	}

	// 2. Embeddings Fast Path works end-to-end AND RoutingGroup target deduplication avoids duplicate invokes
	embSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":3,"total_tokens":3}}`))
	}))
	defer embSrv.Close()

	cs.Upsert(store.ProviderConnection{
		ID:       "c-emb",
		Protocol: "openai-compatible",
		BaseURL:  embSrv.URL,
		Enabled:  true,
		Priority: 1,
		Models: []store.ModelMapping{{
			PublicID:   "text-embedding-3-small",
			UpstreamID: "text-embedding-3-small",
			Aliases:    []string{"emb-alias"},
			Endpoints:  []string{"embeddings"},
			Enabled:    true,
		}},
		Credentials: []store.ApiCredential{{ID: "k-emb", Value: "sk-emb", Enabled: true, Status: store.StatusReady}},
	})
	res, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "embeddings",
		Model:          "text-embedding-3-small",
		Stream:         false,
		RawBody:        []byte(`{"model":"text-embedding-3-small","input":"hello"}`),
	})
	if err != nil {
		t.Fatalf("embeddings Fast Path failed: %v", err)
	}
	res.Close()
	if res.StatusCode != http.StatusOK || !bytes.Contains(res.Body, []byte(`"object":"embedding"`)) {
		t.Fatalf("unexpected embeddings response: status=%d body=%s", res.StatusCode, string(res.Body))
	}

	// Routing group with two overlapping aliases resolving to the same target must invoke only once on 500
	failCalls := 0
	failPlug := &statusReturnPlugin{
		id:        "dedup-plug",
		protocol:  "dedup-native",
		endpoints: []string{"chat"},
		invokeFunc: func(_ context.Context, _ *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			failCalls++
			return nil, &pluginbus.UpstreamError{StatusCode: http.StatusInternalServerError, Body: `{"error":"boom"}`, Provider: "dedup-native"}
		},
	}
	_ = bus.Register(failPlug)
	cs.Upsert(store.ProviderConnection{
		ID:       "c-dedup",
		Protocol: "dedup-native",
		Enabled:  true,
		Priority: 1,
		Models: []store.ModelMapping{{
			PublicID:   "dup-model",
			UpstreamID: "dup-model",
			Aliases:    []string{"dup-alias"},
			Endpoints:  []string{"chat"},
			Enabled:    true,
		}},
		Credentials: []store.ApiCredential{{ID: "k-dedup", Value: "sk-d", Enabled: true, Status: store.StatusReady}},
	})
	gs := store.NewRoutingGroupStore("")
	gs.Upsert(store.RoutingGroup{
		ID:      "g-dup",
		Alias:   "group-dup",
		Models:  []string{"dup-model", "dup-alias"},
		Enabled: true,
	})
	eng.RoutingGroups = gs
	_, _ = eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "chat",
		Model:          "group-dup",
		Stream:         false,
		RawBody:        []byte(`{"model":"group-dup","messages":[{"role":"user","content":"hi"}]}`),
	})
	if failCalls != 1 {
		t.Fatalf("expected deduplicated routing group target to be invoked once, got %d calls", failCalls)
	}
}
