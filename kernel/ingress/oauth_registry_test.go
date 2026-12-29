package ingress

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every manifest flow type the frontend can start must have a backend strategy.
func TestOAuthStrategyCoverage(t *testing.T) {
	srv := newOAuthTestServer(t)
	for _, m := range srv.engine.Bus.Manifests() {
		for _, f := range m.AuthFlows {
			switch f.Type {
			case "oauth_pkce", "device_flow":
				if !oauthStrategySupports(m.ID, f.Type) {
					t.Fatalf("plugin %s declares %s but no OAuth strategy supports it", m.ID, f.Type)
				}
			}
		}
	}
	for _, id := range []string{"qoder", "stepfun", "zcode", "factory", "commandcode-plan", "dimagent", "meoo", "zed", "raccoon"} {
		if _, ok := oauthStrategyFor(id); !ok {
			t.Fatalf("missing OAuth strategy for %s", id)
		}
	}
}

func waitFlowDone(t *testing.T, srv *Server, id string) *AuthFlowSession {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		live := srv.authFlows.getLive(id)
		live.mu.Lock()
		st, errMsg := live.Status, live.Error
		live.mu.Unlock()
		if st == "completed" {
			return live
		}
		if st == "failed" {
			t.Fatalf("flow failed: %s", errMsg)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("flow did not complete in time")
	return nil
}

func TestQoderDeviceFlowEndToEnd(t *testing.T) {
	var sawPoll, sawJob bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/deviceToken/poll":
			sawPoll = true
			if r.URL.Query().Get("verifier") == "" || r.URL.Query().Get("challenge_method") != "S256" {
				t.Errorf("qoder poll missing PKCE params: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"token":"dt-1","refresh_token":"dr-1","user_id":"u-1","expires_in":3600000}`))
		case "/api/v1/userinfo":
			if r.Header.Get("Authorization") != "Bearer dt-1" {
				t.Errorf("userinfo auth wrong: %s", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"id":"u-1","name":"Qoder User","email":"q@example.com"}`))
		case "/api/v1/me/jobToken":
			sawJob = true
			if r.Header.Get("Authorization") != "Bearer dt-1" {
				t.Errorf("jobToken auth wrong: %s", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"token":"jt-1","refresh_token":"jr-1","expires_in":3600000}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	old := qoderSites["qoder"]
	defer func() { qoderSites["qoder"] = old }()
	qoderSites["qoder"] = qoderSite{id: "qoder", clientID: "cid", deviceFlowHost: s.URL, openapiHost: s.URL, apiHost: s.URL}

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"qoder","flowType":"device_flow","region":"global"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start qoder: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if !strings.Contains(sess.VerificationURL, "/device/selectAccounts?") || !strings.Contains(sess.VerificationURL, "challenge=") || !strings.Contains(sess.VerificationURL, "machine_id=") {
		t.Fatalf("qoder auth url malformed: %s", sess.VerificationURL)
	}
	waitFlowDone(t, srv, sess.ID)
	if !sawPoll || !sawJob {
		t.Fatalf("expected poll+jobToken calls, got poll=%v job=%v", sawPoll, sawJob)
	}
	conns := srv.engine.Store.List()
	if len(conns) != 1 || conns[0].Credentials[0].Value != "jt-1" {
		t.Fatalf("qoder connection wrong: %+v", conns)
	}
	ctx := conns[0].Credentials[0].Context
	if ctx["uid"] != "u-1" || ctx["machineId"] == "" || ctx["site"] != "qoder" || ctx["refreshToken"] != "jr-1" || conns[0].BaseURL != s.URL {
		t.Fatalf("qoder context wrong: %+v base=%s", ctx, conns[0].BaseURL)
	}
}

func TestFactoryDeviceFlowEndToEnd(t *testing.T) {
	oldW, oldAPI := factoryWorkOSBase, factoryAPIBase
	defer func() { factoryWorkOSBase, factoryAPIBase = oldW, oldAPI }()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/authorize/device":
			_, _ = w.Write([]byte(`{"device_code":"fd-1","user_code":"FACT-1","verification_uri":"https://factory.example/device","interval":1,"expires_in":600}`))
		case "/authenticate":
			_, _ = w.Write([]byte(`{"access_token":"fat-1","refresh_token":"frt-1","organization_id":"org_w","user":{"id":"fu-1","email":"f@example.com"}}`))
		case "/api/cli/whoami":
			if r.Header.Get("x-factory-whoami-extended") != "true" {
				t.Errorf("missing whoami header")
			}
			_, _ = w.Write([]byte(`{"orgId":"org_factory","userId":"fu-1","email":"f@example.com","region":"eu"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	factoryWorkOSBase = s.URL
	factoryAPIBase = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"factory","flowType":"device_flow"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start factory: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.UserCode != "FACT-1" {
		t.Fatalf("factory user code wrong: code=%q url=%q hint=%q", sess.UserCode, sess.VerificationURL, sess.CallbackHint)
	}
	waitFlowDone(t, srv, sess.ID)
	conns := srv.engine.Store.List()
	if len(conns) != 1 || conns[0].Credentials[0].Value != "fat-1" {
		t.Fatalf("factory connection wrong: %+v", conns)
	}
	ctx := conns[0].Credentials[0].Context
	if ctx["organizationId"] != "org_factory" || ctx["region"] != "eu" || ctx["refreshToken"] != "frt-1" {
		t.Fatalf("factory context wrong: %+v", ctx)
	}
}

func TestCommandCodeLoopbackPostFlow(t *testing.T) {
	oldAPI := commandCodeAPIBase
	defer func() { commandCodeAPIBase = oldAPI }()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/alpha/whoami" {
			if r.Header.Get("x-api-key") != "cc-key-1" {
				t.Errorf("whoami key wrong: %s", r.Header.Get("x-api-key"))
			}
			_, _ = w.Write([]byte(`{"user":{"id":"cu-1","userName":"ccuser","email":"cc@example.com"}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer s.Close()
	commandCodeAPIBase = s.URL

	srv := newOAuthTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/start",
		strings.NewReader(`{"pluginId":"commandcode-plan","flowType":"oauth_pkce"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start commandcode: %d %s", rec.Code, rec.Body.String())
	}
	var sess AuthFlowSession
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if sess.CallbackHint != "loopback_post" || !strings.Contains(sess.AuthorizeURL, "commandcode.ai/studio/auth/cli") {
		t.Fatalf("unexpected commandcode session: hint=%q url=%q", sess.CallbackHint, sess.AuthorizeURL)
	}
	state := sess.Meta
	_ = state
	// Submit the same JSON payload the Studio page POSTs to the loopback callback.
	body := `{"code":"{\"apiKey\":\"cc-key-1\",\"state\":\""+`
	_ = body
	live := srv.authFlows.getLive(sess.ID)
	payload, _ := json.Marshal(map[string]string{
		"code": `{"apiKey":"cc-key-1","state":"` + live.state + `","userId":"cu-1","userName":"ccuser"}`,
	})
	post := httptest.NewRecorder()
	srv.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/api/v1/auth-flows/"+sess.ID+"/submit", strings.NewReader(string(payload))))
	if post.Code != http.StatusOK {
		t.Fatalf("submit commandcode: %d %s", post.Code, post.Body.String())
	}
	conns := srv.engine.Store.List()
	if len(conns) != 1 || conns[0].Credentials[0].Value != "cc-key-1" {
		t.Fatalf("commandcode connection wrong: %+v", conns)
	}
}

func TestZedDecryptToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	ct, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &key.PublicKey, []byte("zed-access-token"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decryptZedToken(pemStr, base64.RawURLEncoding.EncodeToString(ct))
	if err != nil || got != "zed-access-token" {
		t.Fatalf("zed decrypt failed: %q %v", got, err)
	}
}
