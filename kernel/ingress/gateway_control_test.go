package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin"
)

type fakeGatewayControl struct {
	status GatewayAuthStatus
}

func (f *fakeGatewayControl) AuthStatus() GatewayAuthStatus { return f.status }
func (f *fakeGatewayControl) SetAPIKey(key string) (GatewayAuthStatus, error) {
	f.status.APIKey = key
	f.status.HasAPIKey = key != ""
	return f.status, nil
}
func (f *fakeGatewayControl) SetLANEnabled(enabled bool) (GatewayAuthStatus, error) {
	f.status.LANEnabled = enabled
	if enabled && f.status.APIKey == "" {
		f.status.APIKey = "pw_auto_generated_key"
		f.status.HasAPIKey = true
	}
	return f.status, nil
}

func newGatewayControlTestServer(t *testing.T) (*Server, *fakeGatewayControl) {
	t.Helper()
	bus := pluginbus.NewRegistry()
	if err := builtin.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConnectionStore(t.TempDir() + "/conns.json")
	eng := dispatch.NewEngine(cs, bus, nil)
	ctl := &fakeGatewayControl{status: GatewayAuthStatus{Host: "127.0.0.1", Port: 4141}}
	srv := NewServer(eng, ServerConfig{Mode: "desktop", Version: "test", GatewayControl: ctl})
	return srv, ctl
}

func TestGatewayControlEndpoints(t *testing.T) {
	srv, ctl := newGatewayControlTestServer(t)
	// GET status
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/gateway/auth", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"lanEnabled":false`) {
		t.Fatalf("unexpected status: %d %s", rec.Code, rec.Body.String())
	}
	// Enable LAN auto-generates a key
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/gateway/network", strings.NewReader(`{"lanEnabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable lan: %d %s", rec.Code, rec.Body.String())
	}
	var st GatewayAuthStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if !st.LANEnabled || !st.HasAPIKey || st.APIKey == "" {
		t.Fatalf("expected lan+key, got %+v", st)
	}
	// Clearing key while LAN enabled is rejected
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/gateway/api-key", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 clearing key with LAN on, got %d", rec.Code)
	}
	// Disable LAN then clear key
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/gateway/network", strings.NewReader(`{"lanEnabled":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("disable lan: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/gateway/api-key", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear key: %d %s", rec.Code, rec.Body.String())
	}
	if ctl.status.HasAPIKey {
		t.Fatalf("expected key cleared: %+v", ctl.status)
	}
}
