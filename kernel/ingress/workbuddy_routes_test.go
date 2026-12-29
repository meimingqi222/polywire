package ingress_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin"
)

func TestV2ChatCompletionsRouteForWorkBuddyCLI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-wb","object":"chat.completion","model":"wb-model","choices":[{"index":0,"message":{"role":"assistant","content":"hello via v2"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	if _, ok := bus.ByProtocol("workbuddy-native"); !ok {
		t.Fatal("workbuddy-native protocol is not registered")
	}
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "conn-wb",
		Protocol: "openai-compatible",
		BaseURL:  upstream.URL,
		Enabled:  true,
		Models:   []store.ModelMapping{{PublicID: "wb-model", UpstreamID: "wb-model", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{
			ID: "k1", Value: "sk-1", Enabled: true, Status: store.StatusReady,
		}},
	})
	eng := dispatch.NewEngine(cs, bus, nil)
	gateway := httptest.NewServer(ingress.NewServer(eng, ingress.ServerConfig{Mode: "server"}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v2/chat/completions", "application/json", strings.NewReader(`{"model":"wb-model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "hello via v2") {
		t.Fatalf("POST /v2/chat/completions failed: %d %s", resp.StatusCode, string(body))
	}

	modelsResp, err := http.Get(gateway.URL + "/v2/models")
	if err != nil {
		t.Fatal(err)
	}
	defer modelsResp.Body.Close()
	if modelsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v2/models failed: %d", modelsResp.StatusCode)
	}
}
