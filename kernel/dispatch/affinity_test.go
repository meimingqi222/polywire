package dispatch_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/resilience"
	"github.com/meimingqi222/polywire/kernel/routing"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
	"github.com/meimingqi222/polywire/proto/pipeline"
)

type affinityUpstream struct {
	server *httptest.Server
	hits   atomic.Int32
	down   atomic.Bool
}

func newAffinityUpstream(name string) *affinityUpstream {
	u := &affinityUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		if u.down.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": name + " rate limited"}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-" + name,
			"object":  "chat.completion",
			"created": 1700000000,
			"model":   body["model"],
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": name},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
		})
	}))
	return u
}

func newAffinityEngine(t *testing.T, a, b *affinityUpstream) (*dispatch.Engine, *store.ConnectionStore) {
	t.Helper()
	cs := store.NewConnectionStore("")
	for _, item := range []struct {
		id   string
		up   *affinityUpstream
		cred string
	}{
		{"conn-a", a, "cred-a"},
		{"conn-b", b, "cred-b"},
	} {
		cs.Upsert(store.ProviderConnection{
			ID:       item.id,
			Name:     item.id,
			Protocol: "openai-compatible",
			BaseURL:  item.up.server.URL,
			Enabled:  true,
			Priority: 10,
			Weight:   1,
			Models: []store.ModelMapping{{
				PublicID:   "sticky-model",
				UpstreamID: "sticky-model",
				Endpoints:  []string{"chat"},
				Enabled:    true,
			}},
			Credentials: []store.ApiCredential{{
				ID: item.cred, AuthMode: store.AuthModeBearer, Value: "sk-test", Enabled: true, Status: store.StatusReady,
			}},
		})
	}
	bus := pluginbus.NewRegistry()
	if err := compat.RegisterAll(bus); err != nil {
		t.Fatalf("register compat: %v", err)
	}
	return dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil)), cs
}

func dispatchSticky(t *testing.T, engine *dispatch.Engine) {
	t.Helper()
	h := http.Header{}
	h.Set("X-Session-Id", "session-affinity-test")
	res, err := engine.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint:   "chat",
		Model:            "sticky-model",
		RawBody:          []byte(`{"model":"sticky-model","messages":[{"role":"user","content":"hello"}]}`),
		ForwardedHeaders: h,
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	res.Close()
}

func TestAffinityInvalidatesAndRebindsAfterUpstreamFailover(t *testing.T) {
	a := newAffinityUpstream("account-a")
	defer a.server.Close()
	b := newAffinityUpstream("account-b")
	defer b.server.Close()
	engine, cs := newAffinityEngine(t, a, b)

	dispatchSticky(t, engine)
	if a.hits.Load() != 1 || b.hits.Load() != 0 {
		t.Fatalf("first request should use account-a once, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}

	a.down.Store(true)
	dispatchSticky(t, engine)
	if b.hits.Load() != 1 {
		t.Fatalf("429 failover should reach account-b, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}

	// When the original account recovers, the rebound conversation must stay on account-b.
	cs.MarkCredentialReady("conn-a", "cred-a")
	a.down.Store(false)
	dispatchSticky(t, engine)
	if a.hits.Load() != 2 || b.hits.Load() != 2 {
		t.Fatalf("rebound session should stay on account-b, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}
}

func TestResponsesContinuationBindingRenewsWhenLongStreamCompletes(t *testing.T) {
	var aHits, bHits atomic.Int32
	makeUpstream := func(hits *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(": heartbeat\n\n" +
					"event: response.created\n" +
					"data: {\"type\":\"response.created\",\"response\":\n" +
					"data: {\"id\":\"resp-long\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n"))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				time.Sleep(80 * time.Millisecond)
				_, _ = w.Write([]byte("event: response.completed\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-long\",\"object\":\"response\",\"status\":\"completed\",\"output\":[]}}\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "resp-followup", "object": "response", "status": "completed", "output": []any{}})
		}))
	}
	a := makeUpstream(&aHits)
	defer a.Close()
	b := makeUpstream(&bHits)
	defer b.Close()

	cs := store.NewConnectionStore("")
	for _, item := range []struct {
		id  string
		url string
	}{
		{"conn-resp-a", a.URL},
		{"conn-resp-b", b.URL},
	} {
		cs.Upsert(store.ProviderConnection{
			ID:          item.id,
			Protocol:    "openai-responses-compatible",
			BaseURL:     item.url,
			Enabled:     true,
			Priority:    1,
			Weight:      1,
			Models:      []store.ModelMapping{{PublicID: "gpt-5", UpstreamID: "gpt-5", Endpoints: []string{"responses"}, Enabled: true}},
			Credentials: []store.ApiCredential{{ID: item.id + "-cred", Value: "sk-test", Enabled: true, Status: store.StatusReady}},
		})
	}
	bus := pluginbus.NewRegistry()
	if err := compat.RegisterAll(bus); err != nil {
		t.Fatalf("register compat: %v", err)
	}
	engine := dispatch.NewEngine(cs, bus, nil)
	settings := routing.NewSettingsStore("")
	cfg := routing.DefaultSettings()
	cfg.Strategy = routing.StrategyRoundRobin
	cfg.SessionAffinity = false
	cfg.Affinity = routing.AffinityOff
	cfg.SessionAffinityTtlMs = 30
	settings.Update(cfg)
	engine.RoutingSettings = settings

	res, err := engine.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "responses",
		Model:          "gpt-5",
		Stream:         true,
		UserID:         "responses-renewal-test",
		RawBody:        []byte(`{"model":"gpt-5","stream":true,"input":"hello"}`),
	})
	if err != nil {
		t.Fatalf("initial dispatch: %v", err)
	}
	recorder := httptest.NewRecorder()
	if err := res.StreamWrite(recorder, recorder); err != nil {
		t.Fatalf("stream write: %v", err)
	}
	if aHits.Load() != 1 || bHits.Load() != 0 {
		t.Fatalf("initial stream should use first round-robin lane, hits a=%d b=%d", aHits.Load(), bHits.Load())
	}

	followup, err := engine.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "responses",
		Model:          "gpt-5",
		UserID:         "responses-renewal-test",
		RawBody:        []byte(`{"model":"gpt-5","previous_response_id":"resp-long","input":"next"}`),
	})
	if err != nil {
		t.Fatalf("followup dispatch: %v", err)
	}
	followup.Close()
	if aHits.Load() != 2 || bHits.Load() != 0 {
		t.Fatalf("completed long stream should renew exact continuation binding, hits a=%d b=%d", aHits.Load(), bHits.Load())
	}
}

func TestLocalSaturationDivertsWithoutRebindingAffinity(t *testing.T) {
	a := newAffinityUpstream("account-a")
	defer a.server.Close()
	b := newAffinityUpstream("account-b")
	defer b.server.Close()
	engine, _ := newAffinityEngine(t, a, b)
	engine.Queue.UpdateConfig(resilience.QueueConfig{MaxConcurrentPerCred: 1, MaxQueueSize: 1, QueueTimeout: time.Second})

	dispatchSticky(t, engine)
	if a.hits.Load() != 1 {
		t.Fatalf("setup request should use account-a, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}

	_, release, err := engine.Queue.AcquireAny(context.Background(), []string{"conn-a::cred-a"})
	if err != nil {
		t.Fatalf("manually occupy account-a lane: %v", err)
	}
	dispatchSticky(t, engine)
	if b.hits.Load() != 1 {
		t.Fatalf("saturated account-a should divert this request to account-b, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}
	release()

	dispatchSticky(t, engine)
	if a.hits.Load() != 2 || b.hits.Load() != 1 {
		t.Fatalf("temporary saturation must not rebind the session, hits a=%d b=%d", a.hits.Load(), b.hits.Load())
	}
}
