package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin"
)

func TestCodeBuddyMultiDoorPollingCompletes(t *testing.T) {
	var tokenCalls atomic.Int32
	// First base always returns pending; we also test direct base list
	pendingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":11217,"msg":"login ing..."}`))
	}))
	defer pendingSrv.Close()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Post-login model discovery also targets this base; ignore those paths here.
		if r.URL.Path == "/v3/config" || strings.HasPrefix(r.URL.Path, "/console/") || strings.HasPrefix(r.URL.Path, "/v2/enterprises/") || strings.HasPrefix(r.URL.Path, "/billing/") || strings.HasPrefix(r.URL.Path, "/v2/billing/") || r.URL.Path == "/v2/plugin/login/account" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := tokenCalls.Add(1)
		if r.Header.Get("X-No-Authorization") != "true" {
			t.Errorf("expected X-No-Authorization header, got %+v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		if n < 2 {
			_, _ = w.Write([]byte(`{"code":11217,"msg":"login ing..."}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"OK","data":{"accessToken":"cb-at-123","refreshToken":"cb-rt-456","expiresIn":7200}}`))
	}))
	defer okSrv.Close()

	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConnectionStore(t.TempDir() + "/conns.json")
	eng := dispatch.NewEngine(cs, bus, nil)
	srv := NewServer(eng, ServerConfig{Mode: "desktop", DataDir: t.TempDir(), Version: "test"})

	sess := &AuthFlowSession{
		ID:          "flow_cb_test",
		PluginID:    "codebuddy",
		Protocol:    "codebuddy-native",
		FlowType:    "device_flow",
		Status:      "pending",
		deviceCode:  "state-uuid-1",
		deviceKind:  "codebuddy",
		region:      "cn",
		baseURL:     okSrv.URL,
		ExpiresAtMs: time.Now().Add(time.Minute).UnixMilli(),
	}
	srv.authFlows.put(sess)
	srv.startBackgroundDevicePoller(sess.ID)

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth-flows/"+sess.ID, nil))
		var st AuthFlowSession
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st.Status == "completed" {
			if st.ConnectionID == "" {
				t.Fatal("expected connectionId")
			}
			conn, ok := srv.engine.Store.Get(st.ConnectionID)
			if !ok {
				t.Fatal("connection not found in store")
			}
			for k := range conn.Headers {
				if strings.EqualFold(k, "origin") || strings.EqualFold(k, "content-type") {
					t.Fatalf("login header %s leaked into inference headers", k)
				}
			}
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("background poller did not complete within deadline")
}
