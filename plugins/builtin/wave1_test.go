package builtin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin"
	"github.com/meimingqi222/polywire/plugins/builtin/claude"
	"github.com/meimingqi222/polywire/plugins/builtin/codex"
	"github.com/meimingqi222/polywire/plugins/builtin/copilot"
	"github.com/meimingqi222/polywire/plugins/builtin/gemini"
	"github.com/meimingqi222/polywire/plugins/builtin/kimi"
	"github.com/meimingqi222/polywire/plugins/builtin/minimax"
	"github.com/meimingqi222/polywire/plugins/builtin/xai"
)

func TestRegisterAllRegisters28BuiltinPlugins(t *testing.T) {
	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatalf("RegisterAll failed: %v", err)
	}
	manifests := bus.Manifests()
	if len(manifests) != 28 {
		t.Fatalf("expected 28 builtin plugins (4 compat + 7 wave1 + 16 wave2/3 + workbuddy), got %d", len(manifests))
	}
	for _, proto := range []string{
		"openai-compatible", "openai-responses-compatible", "anthropic-compatible", "gemini-compatible",
		"opencode-zen-free",
		"copilot-native", "copilot", "codex-native", "codex", "claude-native", "claude",
		"xai-native", "xai", "gemini-native", "kimi-native", "minimax-native",
		"commandcode-native", "factory-native", "fireworks-nexus-native", "dimagent-native",
		"openkodo-native", "codebuff-native", "stepfun-native", "raccoon-native", "meoo-native",
		"zed-native", "omp-pass-native", "astudio-native", "zcode-native",
		"codebuddy-native", "codebuddy-cn-native", "workbuddy-native", "qoder-native", "qoder-cn-native",
	} {
		if _, ok := bus.ByProtocol(proto); !ok {
			t.Errorf("protocol %q not registered", proto)
		}
	}
	// Verify explicitly dropped providers (obsolete / ban risk) are NOT registered
	for _, dropped := range []string{"mimo-native", "mimo", "antigravity-native", "antigravity", "lobsterai-native", "lobsterai"} {
		if _, ok := bus.ByProtocol(dropped); ok {
			t.Errorf("dropped protocol %q MUST NOT be registered", dropped)
		}
	}
}

func TestClaudeXXHash64AndCchMatchesBunBitForBit(t *testing.T) {
	// Ground-truth vectors generated directly from copilot-api/src/services/claude/cch.ts under Bun.
	vectors := []struct {
		in   string
		want uint64
	}{
		{"", 0xb8b30e7de65b46c5},
		{"abc", 0xdfc4f4d6913699b6},
		{"Hello, world! This is a longer message for testing XXHash64 beyond 32 bytes.", 0x5fda28356ad78caf},
	}
	for _, tc := range vectors {
		got := claude.XXHash64([]byte(tc.in), claude.CchSeed)
		if got != tc.want {
			t.Fatalf("XXHash64(%q) = %016x, want %016x", tc.in, got, tc.want)
		}
	}

	msg := "Hello, world! This is a longer message for testing."
	gotHdr := claude.CreateClaudeBillingHeader(msg)
	wantHdr := "x-anthropic-billing-header: cc_version=2.1.220.c03; cc_entrypoint=claude-desktop; cch=00000;"
	if gotHdr != wantHdr {
		t.Fatalf("billing header mismatch:\ngot:  %s\nwant: %s", gotHdr, wantHdr)
	}

	payload := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"messages":[{"role":"user","content":"Hello, world! This is a longer message for testing."}],"system":[{"type":"text","text":"` + gotHdr + `"}]}`)
	res := claude.PatchCch(payload)
	if res != claude.PatchCchPatched {
		t.Fatalf("PatchCch returned %q, want patched", res)
	}
	if !strings.Contains(string(payload), "cch=e9f2e;") {
		t.Fatalf("patched payload does not match Bun ground truth cch=e9f2e;: %s", string(payload))
	}
}

func TestClaudeOAuthToolPrefixAndStripJSONAndSSE(t *testing.T) {
	var seenBody string
	var seenAuth string
	var seenBeta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		seenAuth = r.Header.Get("Authorization")
		seenBeta = r.Header.Get("anthropic-beta")

		if strings.Contains(seenBody, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"_get_weather\",\"input\":{}}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"_get_weather","input":{"city":"Tokyo"}}],"stop_reason":"tool_use"}`)
	}))
	defer srv.Close()

	plug := claude.New()
	conn := store.ProviderConnection{ID: "c-claude", Protocol: "claude-native", BaseURL: srv.URL}
	cred := store.ApiCredential{ID: "cred1", AuthMode: store.AuthModeBearer, Value: "test-api-key"}

	// Non-streaming check: custom tool gets `_` prefix outbound, builtin web_search stays unprefixed, response strips `_`
	reqBody := []byte(`{"model":"claude-sonnet-4-6","max_tokens":512,"messages":[{"role":"user","content":"weather in Tokyo please"}],"tools":[{"name":"get_weather","input_schema":{"type":"object"}},{"name":"web_search","type":"web_search_20250305"}]}`)
	resp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "messages",
		UpstreamModelID: "claude-sonnet-4-6",
		Body:            reqBody,
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil {
		t.Fatalf("claude invoke failed: %v", err)
	}
	if seenAuth != "Bearer test-api-key" || !strings.Contains(seenBeta, "oauth-2025-04-20") {
		t.Fatalf("unexpected oauth headers: auth=%q beta=%q", seenAuth, seenBeta)
	}
	if !strings.Contains(seenBody, `"name":"_get_weather"`) || !strings.Contains(seenBody, `"name":"web_search"`) {
		t.Fatalf("tool prefixing incorrect: %s", seenBody)
	}
	if strings.Contains(seenBody, "cch=00000") || !strings.Contains(seenBody, "x-anthropic-billing-header:") {
		t.Fatalf("cch billing header missing or unpatched: %s", seenBody)
	}
	if !strings.Contains(string(resp.Body), `"name":"get_weather"`) {
		t.Fatalf("response did not strip _ prefix: %s", string(resp.Body))
	}

	// Streaming check: SSE content_block_start tool_use name stripped synchronously
	streamReq := []byte(`{"model":"claude-sonnet-4-6","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"weather"}],"tools":[{"name":"get_weather","input_schema":{"type":"object"}}]}`)
	sResp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "messages",
		UpstreamModelID: "claude-sonnet-4-6",
		Stream:          true,
		Body:            streamReq,
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil {
		t.Fatalf("claude stream invoke failed: %v", err)
	}
	defer sResp.StreamBody.Close()
	streamOut, _ := io.ReadAll(sResp.StreamBody)
	if !strings.Contains(string(streamOut), `"name":"get_weather"`) || strings.Contains(string(streamOut), `"name":"_get_weather"`) {
		t.Fatalf("stream response did not strip _ prefix: %s", string(streamOut))
	}
}

func TestMinimaxRepairsStrayInputJsonDeltaAfterToolUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mm-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Reproduce MiniMax bug: tool_use block 0 closes early, then thinking block 1 starts and carries the tail of tool_use input_json_delta!
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"calc\",\"input\":{}}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"x\\\":\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"42}\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
	}))
	defer srv.Close()

	plug := minimax.New()
	resp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "messages",
		UpstreamModelID: "MiniMax-M2.5",
		Stream:          true,
		Body:            []byte(`{"model":"MiniMax-M2.5","stream":true,"messages":[{"role":"user","content":"calc"}]}`),
		Connection:      store.ProviderConnection{ID: "c-mm", Protocol: "minimax-native", BaseURL: srv.URL},
		Credential:      store.ApiCredential{ID: "k1", Value: "mm-secret"},
	})
	if err != nil {
		t.Fatalf("minimax invoke failed: %v", err)
	}
	defer resp.StreamBody.Close()
	outBytes, _ := io.ReadAll(resp.StreamBody)
	out := string(outBytes)

	// Verify stray partial_json "42}" was re-indexed to index:0 AND emitted BEFORE content_block_stop for index:0!
	posDelta := strings.Index(out, `"partial_json":"42}"`)
	posStop0 := strings.Index(out, `{"type":"content_block_stop","index":0}`)
	if posDelta < 0 || posStop0 < 0 || posDelta > posStop0 {
		t.Fatalf("minimax repair failed (delta pos=%d, stop0 pos=%d):\n%s", posDelta, posStop0, out)
	}
	if !strings.Contains(out, `"index":0`) {
		t.Fatalf("stray delta not re-indexed to 0:\n%s", out)
	}
}

func TestGeminiCodeAssistEnvelopeWrapAndUnwrap(t *testing.T) {
	var seenPath string
	var seenReq map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.RequestURI()
		_ = json.NewDecoder(r.Body).Decode(&seenReq)
		if strings.Contains(seenPath, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello gem\"}]}}]}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hello json"}]}}]}}`)
	}))
	defer srv.Close()

	plug := gemini.New()
	conn := store.ProviderConnection{ID: "c-gem", Protocol: "gemini-native", BaseURL: srv.URL}
	cred := store.ApiCredential{ID: "g1", Value: "ya29.test", Context: map[string]any{"projectId": "my-gcp-proj"}}

	// Non-streaming JSON wrap/unwrap
	resp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "gemini",
		UpstreamModelID: "gemini-2.5-pro",
		Body:            []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil {
		t.Fatalf("gemini invoke failed: %v", err)
	}
	if seenPath != "/v1internal:generateContent" || seenReq["project"] != "my-gcp-proj" || seenReq["model"] != "gemini-2.5-pro" {
		t.Fatalf("unexpected wrapped request: path=%q req=%+v", seenPath, seenReq)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(resp.Body)), `{"candidates"`) {
		t.Fatalf("expected unwrapped response body, got %s", string(resp.Body))
	}

	// Streaming SSE unwrap
	sResp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "gemini",
		UpstreamModelID: "gemini-2.5-pro",
		Stream:          true,
		Body:            []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil {
		t.Fatalf("gemini stream failed: %v", err)
	}
	defer sResp.StreamBody.Close()
	sOut, _ := io.ReadAll(sResp.StreamBody)
	if !strings.Contains(string(sOut), `data: {"candidates"`) {
		t.Fatalf("expected unwrapped SSE frame, got:\n%s", string(sOut))
	}
}

func TestCopilotCodexXAIKimiHeadersAndOAuthRefresh(t *testing.T) {
	// 1. Copilot token exchange + vision/initiator headers
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/copilot_internal/v2/token" {
			if r.Header.Get("Authorization") != "token gho_test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "cp_jwt_123", "refresh_in": 1800})
			return
		}
		if r.Header.Get("copilot-vision-request") != "true" || r.Header.Get("X-Initiator") != "user" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cp1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer ghSrv.Close()

	cp := copilot.New()
	cpConn := store.ProviderConnection{
		ID:       "c-cp",
		Protocol: "copilot-native",
		BaseURL:  ghSrv.URL,
		Metadata: map[string]any{"settings": map[string]any{"githubApiBaseUrl": ghSrv.URL}},
	}
	cpCred := store.ApiCredential{ID: "k1", Context: map[string]any{"githubToken": "gho_test"}}
	patch, err := cp.Auth().RefreshAuth(context.Background(), cpConn, cpCred)
	if err != nil || patch.CredentialValue == nil || *patch.CredentialValue != "cp_jwt_123" {
		t.Fatalf("copilot RefreshAuth failed: patch=%+v err=%v", patch, err)
	}
	cpCred.Value = *patch.CredentialValue
	if _, err := cp.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "gpt-4o",
		Body:            []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}}]}]}`),
		Connection:      cpConn,
		Credential:      cpCred,
	}); err != nil {
		t.Fatalf("copilot invoke failed: %v", err)
	}

	// 2. Codex OAuth refresh + headers
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "fresh-tok",
				"refresh_token": "fresh-ref",
				"expires_in":    3600,
			})
			return
		}
		if r.URL.Path == "/responses" {
			if r.Header.Get("Chatgpt-Account-Id") != "acct-99" || r.Header.Get("Originator") != codex.DefaultOriginator {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_1","status":"completed","output":[]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"ok"}`)
	}))
	defer oauthSrv.Close()

	cx := codex.New()
	cxConn := store.ProviderConnection{
		ID:       "c-cx",
		Protocol: "codex-native",
		BaseURL:  oauthSrv.URL,
		Metadata: map[string]any{"settings": map[string]any{"tokenUrl": oauthSrv.URL + "/oauth/token"}},
	}
	cxCred := store.ApiCredential{ID: "k1", Value: "old", Context: map[string]any{"refreshToken": "rt-1", "accountId": "acct-99"}}
	cxPatch, err := cx.Auth().RefreshAuth(context.Background(), cxConn, cxCred)
	if err != nil || *cxPatch.CredentialValue != "fresh-tok" {
		t.Fatalf("codex RefreshAuth failed: %+v %v", cxPatch, err)
	}
	cxCred.Value = *cxPatch.CredentialValue
	if _, err := cx.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "responses",
		UpstreamModelID: "gpt-5.4",
		Body:            []byte(`{"model":"gpt-5.4","input":[]}`),
		Connection:      cxConn,
		Credential:      cxCred,
	}); err != nil {
		t.Fatalf("codex invoke failed: %v", err)
	}

	// 3. xAI dual endpoint resolution (default cli-chat-proxy vs useApi=true -> api.x.ai)
	if got := xai.ResolveBaseURL(store.ProviderConnection{}); got != xai.CLIChatProxyBaseURL {
		t.Fatalf("xAI default endpoint = %q, want %q", got, xai.CLIChatProxyBaseURL)
	}
	if got := xai.ResolveBaseURL(store.ProviderConnection{Metadata: map[string]any{"settings": map[string]any{"useApi": true}}}); got != xai.OfficialAPIBaseURL {
		t.Fatalf("xAI useApi endpoint = %q, want %q", got, xai.OfficialAPIBaseURL)
	}

	// 4. Kimi invoke + OAuth refresh
	km := kimi.New()
	kmConn := store.ProviderConnection{
		ID:       "c-km",
		Protocol: "kimi-native",
		BaseURL:  oauthSrv.URL,
		Metadata: map[string]any{"settings": map[string]any{"tokenUrl": oauthSrv.URL + "/oauth/token"}},
	}
	kmCred := store.ApiCredential{ID: "k1", Value: "km-tok", Context: map[string]any{"refreshToken": "km-rt"}}
	if kmPatch, err := km.Auth().RefreshAuth(context.Background(), kmConn, kmCred); err != nil || *kmPatch.CredentialValue != "fresh-tok" {
		t.Fatalf("kimi RefreshAuth failed: %+v %v", kmPatch, err)
	}
	if _, err := km.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "kimi-for-coding",
		Body:            []byte(`{"model":"kimi-for-coding","messages":[{"role":"user","content":"hi"}]}`),
		Connection:      kmConn,
		Credential:      kmCred,
	}); err != nil {
		t.Fatalf("kimi invoke failed: %v", err)
	}
}
