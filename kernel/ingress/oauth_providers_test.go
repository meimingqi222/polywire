package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/kimi"
	"github.com/meimingqi222/polywire/plugins/builtin/minimax"
)

func TestPKCEConfigCoverage(t *testing.T) {
	t.Setenv("GEMINI_OAUTH_CLIENT_ID", "test-gemini-client-id")
	t.Setenv("GEMINI_OAUTH_CLIENT_SECRET", "test-gemini-client-secret")
	for _, id := range []string{"claude", "codex", "gemini", "xai", "omp-pass"} {
		cfg, ok := pkceConfigForPlugin(id)
		if !ok || cfg.ClientID == "" || cfg.AuthorizeURL == "" || cfg.TokenURL == "" || cfg.RedirectURI == "" {
			t.Fatalf("incomplete pkce config for %s: %+v", id, cfg)
		}
	}
	// Manifests declaring oauth_pkce must have backend config.
	srv := newOAuthTestServer(t)
	for _, m := range srv.engine.Bus.Manifests() {
		for _, f := range m.AuthFlows {
			if f.Type == "oauth_pkce" {
				if _, ok := pkceConfigForPlugin(m.ID); !ok {
					t.Fatalf("plugin %s declares oauth_pkce but pkceConfigForPlugin missing", m.ID)
				}
			}
		}
	}
}

func TestGeminiPKCEExchangeAndRefresh(t *testing.T) {
	t.Setenv("GEMINI_OAUTH_CLIENT_ID", "test-gemini-client-id")
	t.Setenv("GEMINI_OAUTH_CLIENT_SECRET", "test-gemini-client-secret")
	var tokenForm url.Values
	srvOAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tokenForm = r.Form
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ya29.new","refresh_token":"1//ref","expires_in":3600}`))
	}))
	defer srvOAuth.Close()

	srv := newOAuthTestServer(t)
	// Redirect default google token URL by overriding session tokenURL after start.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"gemini","flowType":"oauth_pkce"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start gemini: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.CallbackHint != "auto_loopback" || !strings.Contains(sess.AuthorizeURL, "accounts.google.com") {
		t.Fatalf("unexpected gemini session: id=%s hint=%s url=%s", sess.ID, sess.CallbackHint, sess.AuthorizeURL)
	}
	u, _ := url.Parse(sess.AuthorizeURL)
	state := u.Query().Get("state")
	live := srv.authFlows.getLive(sess.ID)
	live.tokenURL = srvOAuth.URL
	if live.cancelLoop != nil {
		live.cancelLoop()
		live.cancelLoop = nil
	}

	post := httptest.NewRecorder()
	srv.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/"+sess.ID+"/submit",
		strings.NewReader(`{"code":"auth-code-1#`+state+`"}`)))
	if post.Code != http.StatusOK {
		t.Fatalf("submit gemini code: %d %s", post.Code, post.Body.String())
	}
	if tokenForm.Get("code_verifier") == "" || tokenForm.Get("client_secret") == "" || tokenForm.Get("client_id") == "" {
		t.Fatalf("gemini exchange missing client/secret/verifier: %v", tokenForm)
	}
	conns := srv.engine.Store.List()
	if len(conns) != 1 || conns[0].Credentials[0].Context["refreshToken"] != "1//ref" {
		t.Fatalf("gemini connection missing refresh token: %+v", conns)
	}
	// Refresh via Gemini plugin using stored clientId/clientSecret.
	plug, _ := srv.engine.Bus.ByID("gemini")
	conn := conns[0]
	conn.ProxyURL = ""
	liveCred := conn.Credentials[0]
	liveCred.Context["tokenUrl"] = srvOAuth.URL
	conn.Credentials[0] = liveCred
	tokenForm = nil
	if _, err := plug.Auth().RefreshAuth(t.Context(), conn, liveCred); err != nil {
		t.Fatalf("gemini refresh failed: %v", err)
	}
	if tokenForm.Get("client_secret") == "" || tokenForm.Get("client_id") == "" {
		t.Fatalf("gemini refresh missing client_id/secret: %v", tokenForm)
	}
}

func TestKimiDeviceFlowEndToEndAndRefresh(t *testing.T) {
	oldBase := kimiDeviceOAuthBase
	defer func() { kimiDeviceOAuthBase = oldBase }()

	var mu sync.Mutex
	pollCount := 0
	var refreshForm url.Values
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/oauth/device_authorization":
			if r.Header.Get("X-Msh-Device-Id") == "" {
				t.Error("missing device header")
			}
			_, _ = w.Write([]byte(`{"device_code":"dc-1","user_code":"ABCD-1234","verification_uri":"https://auth.kimi.com/device","expires_in":600,"interval":1}`))
		case "/api/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") == "refresh_token" {
				mu.Lock()
				refreshForm = r.Form
				mu.Unlock()
				_, _ = w.Write([]byte(`{"access_token":"kimi-at-2","expires_in":3600}`))
				return
			}
			mu.Lock()
			pollCount++
			n := pollCount
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"kimi-at-1","refresh_token":"kimi-rt-1","expires_in":3600}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	kimiDeviceOAuthBase = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"kimi","flowType":"device_flow"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start kimi device flow: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.UserCode != "ABCD-1234" || sess.CallbackHint != "" {
		t.Fatalf("unexpected kimi session: id=%s code=%s", sess.ID, sess.UserCode)
	}
	live := srv.authFlows.getLive(sess.ID)
	// Wait for the background poller's initial pending poll to complete.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := pollCount
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := srv.authFlows.get(sess.ID)
	if snap.Status != "pending" {
		t.Fatalf("expected pending after 1st poll, got %s", snap.Status)
	}
	// Reset throttle window under lock and trigger 2nd poll.
	live.mu.Lock()
	live.lastPollMs = 0
	live.mu.Unlock()
	srv.pollDeviceAuthFlow(live)
	waitFlowDone(t, srv, sess.ID)
	conns := srv.engine.Store.List()
	if len(conns) != 1 || conns[0].Credentials[0].Value != "kimi-at-1" || conns[0].Credentials[0].Context["deviceId"] == "" {
		t.Fatalf("kimi connection incomplete: %+v", conns)
	}
	plug, _ := srv.engine.Bus.ByID("kimi")
	if plug.Auth() == nil {
		t.Fatal("kimi Auth capability missing")
	}
	patch, err := plug.Auth().RefreshAuth(t.Context(), conns[0], conns[0].Credentials[0])
	if err != nil || patch.CredentialValue == nil || *patch.CredentialValue != "kimi-at-2" {
		t.Fatalf("kimi refresh failed: %v %+v", err, patch)
	}
	mu.Lock()
	gotClientID := refreshForm.Get("client_id")
	mu.Unlock()
	if patch.ContextPatch["refreshToken"] != "kimi-rt-1" || gotClientID != kimi.DefaultClientID {
		t.Fatalf("kimi refresh must preserve rotated-or-old refresh token and send client_id: %v %v", patch.ContextPatch, gotClientID)
	}
}

func TestMiniMaxDeviceFlowPKCEAndRefresh(t *testing.T) {
	oldMap := minimaxAccountBases["cn"]
	defer func() { minimaxAccountBases["cn"] = oldMap }()

	var mu sync.Mutex
	var seenChallenge, seenVerifier, refreshScope string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth2/device/code":
			mu.Lock()
			seenChallenge = r.Form.Get("code_challenge")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"device_code":"mm-dc","user_code":"MM-123","verification_uri":"https://account.minimax.cn/verify","expires_in":600}`))
		case "/oauth2/token":
			if r.Form.Get("grant_type") == "refresh_token" {
				mu.Lock()
				refreshScope = r.Form.Get("scope")
				mu.Unlock()
				_, _ = w.Write([]byte(`{"access_token":"mm-at-2","refresh_token":"mm-rt-2","expires_in":3600}`))
				return
			}
			mu.Lock()
			seenVerifier = r.Form.Get("code_verifier")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"access_token":"mm-at-1","refresh_token":"mm-rt-1","expires_in":3600}`))
		}
	}))
	defer s.Close()
	minimaxAccountBases["cn"] = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"minimax","flowType":"device_flow","region":"cn"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start minimax: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	waitFlowDone(t, srv, sess.ID)
	snap, _ := srv.authFlows.get(sess.ID)
	mu.Lock()
	gotChallenge, gotVerifier := seenChallenge, seenVerifier
	mu.Unlock()
	if snap.Status != "completed" || gotChallenge == "" || gotVerifier == "" {
		t.Fatalf("minimax device PKCE failed: status=%s challenge=%q verifier=%q err=%s", snap.Status, gotChallenge, gotVerifier, snap.Error)
	}
	conns := srv.engine.Store.List()
	conn := conns[0]
	if conn.BaseURL != minimax.OAuthMessagesBaseURL("cn") || conn.Credentials[0].Context["region"] != "cn" {
		t.Fatalf("minimax OAuth baseURL/region wrong: base=%s ctx=%+v", conn.BaseURL, conn.Credentials[0].Context)
	}
	plug, _ := srv.engine.Bus.ByID("minimax")
	if plug.Auth() == nil {
		t.Fatal("minimax Auth capability must be non-nil")
	}
	patch, err := plug.Auth().RefreshAuth(t.Context(), conn, conn.Credentials[0])
	mu.Lock()
	gotScope := refreshScope
	mu.Unlock()
	if err != nil || patch.ContextPatch["refreshToken"] != "mm-rt-2" || gotScope != "agent.default" {
		t.Fatalf("minimax refresh failed: err=%v scope=%s patch=%+v", err, gotScope, patch)
	}
}

func TestCodeBuddyBrowserPollFlow(t *testing.T) {
	oldBases := codebuddyRealmBases["intl"]
	defer func() { codebuddyRealmBases["intl"] = oldBases }()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"cb-state-1","authUrl":"` + "http://cb-auth.example/login" + `"}}`))
		case "/v2/plugin/auth/token":
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"cb-jwt","refreshToken":"cb-rt","expiresIn":7200,"domain":"www.workbuddy.ai"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	codebuddyRealmBases["intl"] = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"codebuddy","flowType":"device_flow","region":"intl"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start codebuddy: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.VerificationURL != "http://cb-auth.example/login" {
		t.Fatalf("codebuddy verification URL wrong: %q", sess.VerificationURL)
	}
	waitFlowDone(t, srv, sess.ID)
	conn := srv.engine.Store.List()[0]
	if conn.BaseURL != s.URL || conn.Headers["x-domain"] != "www.workbuddy.ai" || conn.Credentials[0].Context["refreshToken"] != "cb-rt" {
		t.Fatalf("codebuddy connection fields wrong: %+v", conn)
	}
}

func TestWorkBuddyBrowserPollFlow(t *testing.T) {
	oldBases := codebuddyRealmBases["intl"]
	defer func() { codebuddyRealmBases["intl"] = oldBases }()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"wb-state-1","authUrl":"` + "http://wb-auth.example/login" + `"}}`))
		case "/v2/plugin/auth/token":
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"wb-jwt","refreshToken":"wb-rt","expiresIn":7200,"domain":"www.workbuddy.ai"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	codebuddyRealmBases["intl"] = s.URL

	srv := newOAuthTestServer(t)
	if _, ok := srv.engine.Bus.ByProtocol("workbuddy-native"); !ok {
		t.Fatal("workbuddy-native protocol is not registered")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"workbuddy","protocol":"workbuddy-native","flowType":"device_flow","region":"intl"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start workbuddy: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.VerificationURL != "http://wb-auth.example/login" {
		t.Fatalf("workbuddy verification URL wrong: %q", sess.VerificationURL)
	}
	waitFlowDone(t, srv, sess.ID)
	conn := srv.engine.Store.List()[0]
	if conn.PluginID != "workbuddy" || conn.Protocol != "workbuddy-native" || conn.BaseURL != s.URL || conn.Headers["x-domain"] != "www.workbuddy.ai" || conn.Credentials[0].Context["refreshToken"] != "wb-rt" {
		t.Fatalf("workbuddy connection fields wrong: %+v", conn)
	}
}

func TestWorkBuddyBrowserPollFlowCN(t *testing.T) {
	oldBases := codebuddyRealmBases["cn"]
	defer func() { codebuddyRealmBases["cn"] = oldBases }()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"wb-cn-state-1","authUrl":"http://wb-cn-auth.example/login"}}`))
		case "/v2/plugin/auth/token":
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"wb-cn-jwt","refreshToken":"wb-cn-rt","expiresIn":7200,"domain":"www.codebuddy.cn"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	codebuddyRealmBases["cn"] = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"workbuddy","protocol":"workbuddy-native","flowType":"device_flow","region":"cn"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start workbuddy cn: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.VerificationURL != "http://wb-cn-auth.example/login" {
		t.Fatalf("workbuddy cn verification URL wrong: %q", sess.VerificationURL)
	}
	waitFlowDone(t, srv, sess.ID)
	conn := srv.engine.Store.List()[0]
	if conn.PluginID != "workbuddy" || conn.Protocol != "workbuddy-native" || conn.BaseURL != s.URL || conn.Headers["x-domain"] != "www.codebuddy.cn" || conn.Credentials[0].Context["refreshToken"] != "wb-cn-rt" {
		t.Fatalf("workbuddy cn connection fields wrong: %+v", conn)
	}
}

func TestXAIRefreshSendsDefaultClientID(t *testing.T) {
	var got url.Values
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = r.Form
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"xat","expires_in":600}`))
	}))
	defer s.Close()

	srv := newOAuthTestServer(t)
	plug, _ := srv.engine.Bus.ByID("xai")
	_, err := plug.Auth().RefreshAuth(t.Context(), store.ProviderConnection{ProxyURL: "", Metadata: map[string]any{"settings": map[string]any{"tokenUrl": s.URL}}}, store.ApiCredential{Value: "old", Context: map[string]any{"refreshToken": "rt"}})
	if err != nil || got.Get("client_id") != "b1a00492-073a-47ea-816f-4c329264a828" {
		t.Fatalf("xai refresh client_id missing: err=%v form=%v", err, got)
	}
}
