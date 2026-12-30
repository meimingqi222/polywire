package codebuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/proto/wire"
)

func TestDiscoverModelsParsesV3Config(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/config" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer jwt-token" {
			t.Errorf("missing auth header: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{
			"agents":[{"name":"cli","models":["fast-model","deepseek-v4.1-flash","claude-sonnet-4-5"]}],
			"models":[
				{"id":"fast-model"},
				{"id":"deepseek-v4.1-flash"},
				{"id":"claude-sonnet-4-5"},
				{"id":"hidden-model"},
				{"id":"disabled-model","disabled":true},
				{"id":"default"},
				{"id":"img-model","tags":["text-to-image"]}
			]
		}}`))
	}))
	defer s.Close()

	p := New()
	conn := store.ProviderConnection{ID: "c1", BaseURL: s.URL}
	cred := store.ApiCredential{Value: "jwt-token"}
	models, err := p.Catalog().DiscoverModels(context.Background(), conn, cred)
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("expected 3 CLI models, got %d: %+v", len(models), models)
	}
	got := map[string]string{}
	for _, m := range models {
		got[m.PublicID] = m.Endpoints[0]
	}
	if got["fast-model"] != "chat" || got["deepseek-v4.1-flash"] != "chat" {
		t.Fatalf("unexpected endpoints: %+v", got)
	}
	// Non-CN realms route all models through chat; CN claude models use Anthropic Messages.
	if got["claude-sonnet-4-5"] != "chat" {
		t.Fatalf("non-CN claude model should use chat endpoint: %+v", got)
	}
	if ep := codebuddyEndpointsFor(true, "claude-sonnet-4-5"); ep[0] != "messages" {
		t.Fatalf("CN claude model should use messages endpoint: %v", ep)
	}
}

func TestDiscoverModelsFallsBackWhenConfigFails(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer s.Close()
	p := New()
	models, err := p.Catalog().DiscoverModels(context.Background(), store.ProviderConnection{ID: "c1", BaseURL: s.URL}, store.ApiCredential{Value: "jwt-token"})
	if err != nil || len(models) == 0 {
		t.Fatalf("expected fallback models, got %d err=%v", len(models), err)
	}
}

func TestWorkBuddyConnectionDefaults(t *testing.T) {
	if got := ResolveBaseURL(store.ProviderConnection{Protocol: "workbuddy-native"}); got != DefaultWorkBuddyBaseURL {
		t.Fatalf("WorkBuddy default base URL = %q, want %q", got, DefaultWorkBuddyBaseURL)
	}
	if got := resolveDomain(store.ProviderConnection{Protocol: "workbuddy-native"}); got != DefaultWorkBuddyDomain {
		t.Fatalf("WorkBuddy default domain = %q, want %q", got, DefaultWorkBuddyDomain)
	}
	if got := ResolveBaseURL(store.ProviderConnection{}); got != DefaultCNBaseURL {
		t.Fatalf("CodeBuddy default base URL = %q, want %q", got, DefaultCNBaseURL)
	}
	if got := resolveDomain(store.ProviderConnection{}); got != DefaultCNDomain {
		t.Fatalf("CodeBuddy default domain = %q, want %q", got, DefaultCNDomain)
	}
	if got := ResolveBaseURL(store.ProviderConnection{Protocol: "workbuddy-native", BaseURL: "https://www.workbuddy.cn"}); got != "https://www.workbuddy.cn/v2" {
		t.Fatalf("WorkBuddy CN base URL = %q, want https://www.workbuddy.cn/v2", got)
	}
	if got := resolveDomain(store.ProviderConnection{Protocol: "workbuddy-native", BaseURL: "https://www.workbuddy.cn/v2"}); got != DefaultCNDomain {
		t.Fatalf("WorkBuddy CN domain = %q, want %q", got, DefaultCNDomain)
	}
}

func TestCodebuddySSECleanerStripsPlaceholdersAndRepeatedToolNames(t *testing.T) {
	cleaner := newCodebuddySSECleaner()

	in := []wire.SSEFrame{
		{Data: []byte(`{"id":"chatcmpl-cb1","choices":[{"index":0,"delta":{"content":"","reasoning_content":"think","refusal":"","tool_calls":[],"function_call":null,"extra_fields":null},"finish_reason":""}]}`)},
		{Data: []byte(`{"id":"","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"exec","arguments":"{\"input\":"}}]},"finish_reason":""}]}`)},
		{Data: []byte(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"exec","arguments":"\"ok\"}"}}]},"finish_reason":""}]}`)},
		{Data: []byte(`[DONE]`)},
	}

	var out []wire.SSEFrame
	for _, f := range in {
		res, err := cleaner.Transform(f)
		if err != nil {
			t.Fatalf("Transform error: %v", err)
		}
		out = append(out, res...)
	}
	if len(out) != 4 {
		t.Fatalf("expected 4 frames, got %d", len(out))
	}

	var c0, c1, c2 map[string]any
	_ = json.Unmarshal(out[0].Data, &c0)
	_ = json.Unmarshal(out[1].Data, &c1)
	_ = json.Unmarshal(out[2].Data, &c2)

	// Frame 0: empty placeholders stripped, finish_reason "" -> null
	ch0 := c0["choices"].([]any)[0].(map[string]any)
	d0 := ch0["delta"].(map[string]any)
	if ch0["finish_reason"] != nil {
		t.Fatalf("expected finish_reason nil, got %v", ch0["finish_reason"])
	}
	for _, k := range []string{"content", "refusal", "tool_calls", "function_call", "extra_fields"} {
		if _, exists := d0[k]; exists {
			t.Fatalf("expected empty placeholder %q deleted from delta, got %+v", k, d0)
		}
	}
	if d0["reasoning_content"] != "think" {
		t.Fatalf("expected reasoning_content preserved, got %+v", d0)
	}

	// Frame 1: id backfilled from first chunk, first tool_call keeps function.name
	if c1["id"] != "chatcmpl-cb1" {
		t.Fatalf("expected backfilled id chatcmpl-cb1, got %v", c1["id"])
	}
	fn1 := c1["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn1["name"] != "exec" {
		t.Fatalf("first tool_call chunk must keep function.name, got %+v", fn1)
	}

	// Frame 2: missing id backfilled, repeated function.name stripped
	if c2["id"] != "chatcmpl-cb1" {
		t.Fatalf("expected backfilled id on frame 2, got %v", c2["id"])
	}
	fn2 := c2["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if _, hasName := fn2["name"]; hasName {
		t.Fatalf("subsequent tool_call chunk must strip repeated function.name, got %+v", fn2)
	}
}
