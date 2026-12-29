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
