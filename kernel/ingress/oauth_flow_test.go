package ingress

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin"
)

func newOAuthTestServer(t *testing.T) *Server {
	t.Helper()
	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConnectionStore("")
	eng := dispatch.NewEngine(cs, bus, nil)
	srv := NewServer(eng, ServerConfig{Mode: "desktop", Version: "test"})
	return srv
}

func TestOAuthPKCESessionLifecycle(t *testing.T) {
	srv := newOAuthTestServer(t)

	// Unsupported plugin oauth should fail cleanly instead of returning empty authorize URL
	bad := httptest.NewRecorder()
	srv.ServeHTTP(bad, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start", strings.NewReader(`{"pluginId":"minimax","flowType":"oauth_pkce"}`)))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported oauth, got %d", bad.Code)
	}

	// Start Codex PKCE
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start", strings.NewReader(`{"pluginId":"codex","flowType":"oauth_pkce"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start codex: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.AuthorizeURL == "" || !strings.Contains(sess.AuthorizeURL, "code_challenge=") {
		t.Fatalf("missing PKCE challenge in authorize url: %s", sess.AuthorizeURL)
	}
	if sess.CallbackHint != "auto_loopback" {
		t.Fatalf("expected auto_loopback hint, got %q", sess.CallbackHint)
	}

	// Wrong state must not exchange or create a connection
	post := httptest.NewRecorder()
	srv.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/"+sess.ID+"/submit", strings.NewReader(`{"code":"abc#mismatched_state"}`)))
	if post.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 state mismatch, got %d", post.Code)
	}
	if len(srv.engine.Store.List()) != 0 {
		t.Fatal("must not create connection on state mismatch")
	}

	// Cancel cancels pending flow
	cancel := httptest.NewRecorder()
	srv.ServeHTTP(cancel, httptest.NewRequest(http.MethodDelete, "/api/v1/auth-flows/"+sess.ID, nil))
	if cancel.Code != http.StatusNoContent {
		t.Fatalf("cancel code %d", cancel.Code)
	}
	live := srv.authFlows.getLive(sess.ID)
	if live == nil || live.Status != "failed" {
		t.Fatalf("expected cancelled session marked failed")
	}
}

func TestClaudeAPIKeyUsesXAPIKeyHeaderMode(t *testing.T) {
	srv := newOAuthTestServer(t)
	conn := srv.createConnectionFromToken("claude", "claude-native", "Claude Key", "", "", "test-api-key", nil, map[string]any{"authKind": "api_key"})
	if conn.Credentials[0].AuthMode != store.AuthModeHeader || conn.Credentials[0].HeaderName != "x-api-key" {
		t.Fatalf("Claude API key must use x-api-key header auth, got %+v", conn.Credentials[0])
	}
}

func TestOAuthStateStrictValidationAndLoopbackExpiry(t *testing.T) {
	srv := newOAuthTestServer(t)

	// 1. Missing state on manual callback URL submission must be rejected when session has state
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start", strings.NewReader(`{"pluginId":"codex","flowType":"oauth_pkce"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start codex: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	defer func() {
		if live := srv.authFlows.getLive(sess.ID); live != nil {
			live.finish("failed", "", "cleanup")
		}
	}()

	missingState := httptest.NewRecorder()
	srv.ServeHTTP(missingState, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/"+sess.ID+"/submit",
		strings.NewReader(`{"code":"http://localhost:1455/auth/callback?code=forged-no-state"}`)))
	if missingState.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on missing state, got %d: %s", missingState.Code, missingState.Body.String())
	}

	// 2. Loopback listener must reject missing or mismatched state AND release port on expiry
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	loopSess := &AuthFlowSession{
		ID:          "flow_loop_test",
		PluginID:    "codex",
		Protocol:    "codex-native",
		FlowType:    "oauth_pkce",
		Status:      "pending",
		state:       "expected-state-123",
		redirectURI: redirectURI,
		ExpiresAtMs: time.Now().Add(250 * time.Millisecond).UnixMilli(),
	}
	stop, ok := srv.startLoopbackCallbackListener(loopSess, redirectURI)
	if !ok {
		t.Fatal("failed to start loopback callback listener")
	}
	loopSess.cancelLoop = stop
	srv.authFlows.put(loopSess)

	// Missing state -> 400 and session stays pending
	respNoState, err := http.Get(redirectURI + "?code=attacker")
	if err != nil {
		t.Fatalf("loopback get without state: %v", err)
	}
	respNoState.Body.Close()
	if respNoState.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for loopback callback without state, got %d", respNoState.StatusCode)
	}
	if snap, _ := srv.authFlows.get(loopSess.ID); snap.Status != "pending" {
		t.Fatalf("forged callback should not terminate pending flow, got %s", snap.Status)
	}

	// Wrong state -> 400
	respBadState, err := http.Get(redirectURI + "?code=attacker&state=wrong")
	if err != nil {
		t.Fatalf("loopback get wrong state: %v", err)
	}
	respBadState.Body.Close()
	if respBadState.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for loopback callback with wrong state, got %d", respBadState.StatusCode)
	}

	// Wait for expiry deadline -> listener must shut down and release the port
	deadline := time.Now().Add(2 * time.Second)
	var rebound net.Listener
	for time.Now().Before(deadline) {
		if l, lerr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); lerr == nil {
			rebound = l
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if rebound == nil {
		t.Fatalf("loopback listener on port %d was not released after expiry", port)
	}
	_ = rebound.Close()
	statusDeadline := time.Now().Add(500 * time.Millisecond)
	for {
		snap, _ := srv.authFlows.get(loopSess.ID)
		if snap.Status == "failed" {
			break
		}
		if time.Now().After(statusDeadline) {
			t.Fatalf("expected expired loopback session marked failed, got %s", snap.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. Command Code loopback_post rejects payload missing state
	ccRec := httptest.NewRecorder()
	srv.ServeHTTP(ccRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"commandcode-plan","flowType":"oauth_pkce"}`)))
	if ccRec.Code != http.StatusOK {
		t.Fatalf("start commandcode: %d", ccRec.Code)
	}
	var ccSess AuthFlowSession
	_ = json.Unmarshal(ccRec.Body.Bytes(), &ccSess)
	defer func() {
		if live := srv.authFlows.getLive(ccSess.ID); live != nil {
			live.finish("failed", "", "cleanup")
		}
	}()
	ccSubmit := httptest.NewRecorder()
	srv.ServeHTTP(ccSubmit, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/"+ccSess.ID+"/submit",
		strings.NewReader(`{"code":"{\"apiKey\":\"cc-forged\"}"}`)))
	if ccSubmit.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for commandcode payload without state, got %d: %s", ccSubmit.Code, ccSubmit.Body.String())
	}
}
