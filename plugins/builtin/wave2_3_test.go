package builtin_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/codebuddy"
	"github.com/meimingqi222/polywire/plugins/builtin/opencodezen"
	"github.com/meimingqi222/polywire/plugins/builtin/qoder"
	"github.com/meimingqi222/polywire/plugins/builtin/wave2"
)

func TestQoderCodecAndCosySignatureMatchBunBitForBit(t *testing.T) {
	// Ground-truth vectors generated directly by copilot-api/src/services/qoder/{codec,cosy}.ts under Bun.
	raw := []byte(`{"model":"qoder-coder","messages":[{"role":"user","content":"hello"}]}`)
	wantWire := "B*f*#(WhJHFhJoByBOiLuH%bBE.Jep$$uSF^N(gEDxV*lLtXBEKbuHa*l*K.N(FYmYKtu(CLuoByBEgbDHFYGSjbDHFYB*f*"

	gotWire := qoder.EncodeRequestBody(raw)
	if gotWire != wantWire {
		t.Fatalf("Qoder EncodeRequestBody mismatch:\ngot:  %s\nwant: %s", gotWire, wantWire)
	}
	if dec := string(qoder.DecodeRequestBody(gotWire)); dec != string(raw) {
		t.Fatalf("Qoder DecodeRequestBody roundtrip mismatch: %s", dec)
	}

	gotPath := qoder.SignPath("https://api3.qoder.sh/algo/api/v2/service/pro/sse/agent_chat_generation?Encode=1")
	wantPath := "/api/v2/service/pro/sse/agent_chat_generation"
	if gotPath != wantPath {
		t.Fatalf("Qoder SignPath = %q, want %q", gotPath, wantPath)
	}

	gotSig := qoder.CosySignature("PAYLOAD", "KEYB64", 1700000000, gotWire, gotPath)
	wantSig := "d29faee2c47e0fe36632a39896c96ce7"
	if gotSig != wantSig {
		t.Fatalf("Qoder CosySignature = %q, want %q", gotSig, wantSig)
	}

	// Verify full RSA+AES COSY header generation succeeds cleanly
	hdrs, err := qoder.BuildCosyHeaders("https://api3.qoder.sh"+qoder.ChatPath, qoder.QoderUser{
		UID:       "u-100",
		Token:     "jt-secret",
		MachineID: "mach-01",
	}, gotWire, 1700000000)
	if err != nil {
		t.Fatalf("BuildCosyHeaders failed: %v", err)
	}
	if !strings.HasPrefix(hdrs["Authorization"], "Bearer COSY.") || hdrs["Cosy-User"] != "u-100" || hdrs["Cosy-Key"] == "" {
		t.Fatalf("unexpected COSY headers: %+v", hdrs)
	}
}

func TestCodeBuddyChannelCheckFallbackJWTSubSystemPrependAndRefresh(t *testing.T) {
	var v2Hits, consoleHits atomic.Int32
	var seenUserID, seenConvID, seenBody string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/chat/completions":
			v2Hits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":11128,"message":"渠道校验失败，请使用 official client"}`)
		case "/console/chat/completions":
			consoleHits.Add(1)
			seenUserID = r.Header.Get("X-User-Id")
			seenConvID = r.Header.Get("X-Conversation-ID")
			b, _ := io.ReadAll(r.Body)
			seenBody = string(b)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"cb1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-v3\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello from console\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"cb1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-v3\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		case "/v2/plugin/auth/token/refresh":
			if r.Header.Get("X-Refresh-Token") != "rt-old" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"accessToken":  "new-jwt",
					"refreshToken": "rt-new",
					"expiresIn":    3600,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Build an unsigned JWT carrying {"sub":"uid_9527"}
	jwtPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"uid_9527"}`))
	fakeJWT := "eyJhbGciOiJub25lIn0." + jwtPayload + ".sig"

	plug := codebuddy.New()
	conn := store.ProviderConnection{ID: "c-cb", Protocol: "codebuddy-native", BaseURL: srv.URL}
	cred := store.ApiCredential{ID: "k1", Value: fakeJWT, Context: map[string]any{"refreshToken": "rt-old"}}

	// Non-streaming caller: must fallback /v2 -> /console, inject system message, extract X-User-Id, and fold SSE to JSON
	resp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "deepseek-v3",
		Stream:          false,
		Body:            []byte(`{"model":"deepseek-v3","messages":[{"role":"user","content":"hi"}]}`),
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil {
		t.Fatalf("codebuddy invoke failed: %v", err)
	}
	if v2Hits.Load() != 1 || consoleHits.Load() != 1 {
		t.Fatalf("expected 1 v2 + 1 console hit, got v2=%d console=%d", v2Hits.Load(), consoleHits.Load())
	}
	if seenUserID != "uid_9527" || seenConvID == "" {
		t.Fatalf("unexpected CodeBuddy headers: X-User-Id=%q X-Conversation-ID=%q", seenUserID, seenConvID)
	}
	if !strings.Contains(seenBody, `"role":"system"`) {
		t.Fatalf("expected prepended system message, got: %s", seenBody)
	}
	if resp.Stream || !strings.Contains(string(resp.Body), "hello from console") {
		t.Fatalf("expected folded JSON response, got stream=%v body=%s", resp.Stream, string(resp.Body))
	}

	// Custom token refresh endpoint
	patch, err := plug.Auth().RefreshAuth(context.Background(), conn, cred)
	if err != nil || patch.CredentialValue == nil || *patch.CredentialValue != "new-jwt" || patch.ContextPatch["refreshToken"] != "rt-new" {
		t.Fatalf("codebuddy RefreshAuth failed: patch=%+v err=%v", patch, err)
	}
}

func TestOpenCodeZenQuartetToolsAndStableSession(t *testing.T) {
	var seenSession1, seenSession2, seenBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seenSession1 == "" {
			seenSession1 = r.Header.Get("x-opencode-session")
		} else {
			seenSession2 = r.Header.Get("x-opencode-session")
		}
		if r.Header.Get("x-opencode-session") != r.Header.Get("x-opencode-session-id") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"zen1\",\"object\":\"chat.completion.chunk\",\"model\":\"big-pickle-free\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"zen ok\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	plug := opencodezen.New()
	conn := store.ProviderConnection{ID: "c-zen", Protocol: "opencode-zen-free", BaseURL: srv.URL}
	cred := store.ApiCredential{ID: "k1", Value: ""}

	for i := 0; i < 2; i++ {
		resp, err := plug.Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
			Endpoint:        "chat",
			UpstreamModelID: "big-pickle-free",
			Stream:          false,
			Body:            []byte(`{"model":"big-pickle-free","messages":[{"role":"user","content":"hi"}]}`),
			Connection:      conn,
			Credential:      cred,
		})
		if err != nil || !strings.Contains(string(resp.Body), "zen ok") {
			t.Fatalf("opencode-zen call %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	if !strings.HasPrefix(seenSession1, "ses_") || seenSession1 != seenSession2 {
		t.Fatalf("expected stable descending session ID across calls: s1=%q s2=%q", seenSession1, seenSession2)
	}
	for _, tool := range []string{`"bash"`, `"glob"`, `"grep"`, `"read"`} {
		if !strings.Contains(seenBody, tool) {
			t.Fatalf("missing quartet tool %s in body: %s", tool, seenBody)
		}
	}
}

func TestWave2ZedCodebuffCommandCodeFactory(t *testing.T) {
	// 1. Zed NDJSON -> Anthropic JSON folding
	zedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"event":{"type":"message_start","message":{"id":"msg_z1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}}`)
		fmt.Fprintln(w, `{"event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}`)
		fmt.Fprintln(w, `{"event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"zed ok"}}}`)
		fmt.Fprintln(w, `{"event":{"type":"content_block_stop","index":0}}`)
		fmt.Fprintln(w, `{"event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}}`)
		fmt.Fprintln(w, `{"status":"stream_ended"}`)
	}))
	defer zedSrv.Close()

	zedResp, err := wave2.NewZed().Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "messages",
		UpstreamModelID: "claude-sonnet-4-6",
		Stream:          false,
		Body:            []byte(`{"model":"claude-sonnet-4-6","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`),
		Connection:      store.ProviderConnection{ID: "c-zed", Protocol: "zed-native", BaseURL: zedSrv.URL},
		Credential:      store.ApiCredential{ID: "k1", Value: "llm-jwt"},
	})
	if err != nil || !strings.Contains(string(zedResp.Body), "zed ok") {
		t.Fatalf("zed invoke failed: resp=%+v err=%v", zedResp, err)
	}

	// 2. Codebuff START -> chat -> FINISH lifecycle
	var cbStart, cbFinish atomic.Int32
	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/v1/agent-runs" {
			if strings.Contains(string(b), `"START"`) {
				cbStart.Add(1)
				fmt.Fprint(w, `{"runId":"run_42"}`)
				return
			}
			if strings.Contains(string(b), `"FINISH"`) {
				cbFinish.Add(1)
				fmt.Fprint(w, `{"ok":true}`)
				return
			}
		}
		if !strings.Contains(string(b), `"run_id":"run_42"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","choices":[{"message":{"role":"assistant","content":"cb ok"}}]}`)
	}))
	defer cbSrv.Close()

	cbResp, err := wave2.NewCodebuff().Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "claude-sonnet",
		Body:            []byte(`{"model":"claude-sonnet","messages":[{"role":"user","content":"hi"}]}`),
		Connection:      store.ProviderConnection{ID: "c-cb", Protocol: "codebuff-native", BaseURL: cbSrv.URL},
		Credential:      store.ApiCredential{ID: "k1", Value: "cb-tok"},
	})
	if err != nil || cbStart.Load() != 1 || cbFinish.Load() != 1 || !strings.Contains(string(cbResp.Body), "cb ok") {
		t.Fatalf("codebuff lifecycle failed: start=%d finish=%d err=%v", cbStart.Load(), cbFinish.Load(), err)
	}

	// 3. CommandCode dual auth headers + Factory wire-prefix routing
	var seenPath, seenAuth, seenXKey string
	multiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		seenXKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer multiSrv.Close()

	_, err = wave2.NewCommandCode().Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:   "messages",
		Body:       []byte(`{"model":"m","messages":[]}`),
		Connection: store.ProviderConnection{ID: "c-cc", Protocol: "commandcode-native", BaseURL: multiSrv.URL},
		Credential: store.ApiCredential{ID: "k1", Value: "cc-key"},
	})
	if err != nil || seenAuth != "Bearer cc-key" || seenXKey != "cc-key" {
		t.Fatalf("commandcode dual auth failed: auth=%q x-api-key=%q err=%v", seenAuth, seenXKey, err)
	}

	_, err = wave2.NewFactory().Transport().Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:   "messages",
		Body:       []byte(`{"model":"m","messages":[]}`),
		Connection: store.ProviderConnection{ID: "c-fac", Protocol: "factory-native", BaseURL: multiSrv.URL},
		Credential: store.ApiCredential{ID: "k1", Value: "fac-key"},
	})
	if err != nil || seenPath != "/api/llm/a/v1/messages" {
		t.Fatalf("factory messages path = %q, want /api/llm/a/v1/messages (err=%v)", seenPath, err)
	}
}
