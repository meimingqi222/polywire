package security

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecurityDualModeRBACAndClientGuard(t *testing.T) {
	// Server mode with master key + regular user
	mgr := NewManager(Config{
		Mode:         "server",
		MasterAPIKey: "master-secret",
		AdminKey:     "admin-secret",
		Guard: GuardConfig{
			UABlacklist: []string{"badbot"},
			IPBlacklist: []string{"10.0.0.99"},
		},
	})
	user := mgr.CreateUser("alice", RoleUser)

	// Unauthenticated inference rejected
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if _, ok := mgr.AuthenticateInference(r); ok {
		t.Fatal("expected unauthenticated inference to fail")
	}

	// Regular user key passes inference, fails admin control plane
	r.Header.Set("Authorization", "Bearer "+user.APIKey)
	p, ok := mgr.AuthenticateInference(r)
	if !ok || p.UserID != user.ID || p.Role != RoleUser {
		t.Fatalf("expected user inference auth success, got p=%+v ok=%v", p, ok)
	}
	if _, ok := mgr.AuthenticateAdmin(r); ok {
		t.Fatal("regular user must not access admin control plane")
	}

	// Admin key passes control plane
	rAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/connections", nil)
	rAdmin.Header.Set("Authorization", "Bearer admin-secret")
	if _, ok := mgr.AuthenticateAdmin(rAdmin); !ok {
		t.Fatal("admin key should pass AuthenticateAdmin")
	}

	// Client Guard blocks blacklisted UA & IP
	rBadUA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rBadUA.Header.Set("User-Agent", "Evil-BadBot/1.0")
	if ok, _ := mgr.CheckClientGuard(rBadUA); ok {
		t.Fatal("expected blacklisted UA to be blocked")
	}
	rBadIP := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rBadIP.RemoteAddr = "10.0.0.99:55123"
	if ok, _ := mgr.CheckClientGuard(rBadIP); ok {
		t.Fatal("expected blacklisted IP to be blocked")
	}

	// Desktop mode auto-authorizes loopback control plane calls without key
	desk := NewManager(Config{Mode: "desktop", AdminKey: "some-key"})
	rLocal := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	rLocal.RemoteAddr = "127.0.0.1:54321"
	if p, ok := desk.AuthenticateAdmin(rLocal); !ok || p.Role != RoleAdmin {
		t.Fatalf("desktop loopback should auto-authorize, got p=%+v ok=%v", p, ok)
	}
}

func TestLANExposedRequiresAPIKey(t *testing.T) {
	mgr := NewManager(Config{Mode: "desktop"})
	mgr.SetLANExposed(true)
	lan := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	lan.RemoteAddr = "192.168.1.50:5555"
	if _, ok := mgr.AuthenticateInference(lan); ok {
		t.Fatal("LAN inference without key must be denied")
	}
	if _, ok := mgr.AuthenticateAdmin(lan); ok {
		t.Fatal("LAN admin without key must be denied")
	}
	local := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	local.RemoteAddr = "127.0.0.1:5555"
	if _, ok := mgr.AuthenticateInference(local); !ok {
		t.Fatal("loopback inference without key should stay allowed when no key configured")
	}
	mgr.SetMasterAPIKey("pw_test_key_123456")
	if _, ok := mgr.AuthenticateInference(lan); ok {
		t.Fatal("LAN inference without token must be denied after key configured")
	}
	lanAuth := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	lanAuth.RemoteAddr = "192.168.1.50:5555"
	lanAuth.Header.Set("Authorization", "Bearer pw_test_key_123456")
	if _, ok := mgr.AuthenticateInference(lanAuth); !ok {
		t.Fatal("LAN inference with valid key should be allowed")
	}
	if _, ok := mgr.AuthenticateAdmin(lanAuth); !ok {
		t.Fatal("LAN admin with master key should be allowed")
	}
	localPlaceholder := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	localPlaceholder.RemoteAddr = "127.0.0.1:5555"
	localPlaceholder.Header.Set("Authorization", "Bearer polywire-local")
	if _, ok := mgr.AuthenticateInference(localPlaceholder); !ok {
		t.Fatal("desktop loopback polywire-local should stay allowed")
	}
}

func TestLANInferenceRejectedWhenOnlyAdminKeyConfigured(t *testing.T) {
	mgr := NewManager(Config{
		Mode:     "server",
		AdminKey: "admin-only-secret",
	})
	mgr.SetLANExposed(true)

	lanNoAuth := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	lanNoAuth.RemoteAddr = "192.168.1.99:44321"
	if _, ok := mgr.AuthenticateInference(lanNoAuth); ok {
		t.Fatal("unauthenticated LAN inference MUST be denied when AdminKey is configured and MasterAPIKey is empty")
	}

	localNoAuth := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	localNoAuth.RemoteAddr = "127.0.0.1:44321"
	if _, ok := mgr.AuthenticateInference(localNoAuth); ok {
		t.Fatal("unauthenticated server inference MUST be denied when AdminKey is configured")
	}

	lanWithAdmin := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	lanWithAdmin.RemoteAddr = "192.168.1.99:44321"
	lanWithAdmin.Header.Set("Authorization", "Bearer admin-only-secret")
	if _, ok := mgr.AuthenticateInference(lanWithAdmin); !ok {
		t.Fatal("LAN inference with valid AdminKey should succeed")
	}
}
