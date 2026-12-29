package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDeriveAccountInfo(t *testing.T) {
	cred := ApiCredential{Context: map[string]any{
		"uid":         "u-1",
		"email":       "a@example.com",
		"nickname":    "Alice",
		"plan":        "Pro",
		"site":        "qoder-cn",
		"expiresAtMs": float64(1700000000000),
	}}
	acct := DeriveAccountInfo(cred)
	if acct == nil {
		t.Fatal("expected account info")
	}
	if acct.AccountID != "u-1" || acct.Email != "a@example.com" || acct.DisplayName != "Alice" || acct.Plan != "Pro" || acct.Site != "qoder-cn" || acct.ExpiresAtMs != 1700000000000 {
		t.Fatalf("unexpected account info: %+v", acct)
	}
	if DeriveAccountInfo(ApiCredential{}) != nil {
		t.Fatal("expected nil for empty credential")
	}
}

func TestConcurrentConnectionStoreSaveIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider-connections.json")
	cs := NewConnectionStore(path)
	cs.Upsert(ProviderConnection{
		ID:       "c1",
		Name:     "Primary",
		Protocol: "openai-compatible",
		Enabled:  true,
		Credentials: []ApiCredential{{
			ID:      "cred1",
			Value:   "sk-1",
			Enabled: true,
			Status:  StatusReady,
		}},
	})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cs.Save(); err != nil {
				t.Errorf("concurrent Save failed: %v", err)
			}
		}()
	}
	wg.Wait()

	reloaded := NewConnectionStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reloaded JSON corrupted: %v", err)
	}
	if len(reloaded.List()) != 1 {
		t.Fatalf("expected 1 connection after concurrent saves, got %d", len(reloaded.List()))
	}
	// Ensure no leftover temp files remain
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("expected only final JSON file, found %d entries", len(entries))
	}
}

func TestAuthErrorBackoffRecoveryAndRoundRobinRoutingGroups(t *testing.T) {
	cs := NewConnectionStore("")
	cs.Upsert(ProviderConnection{
		ID:       "c1",
		Enabled:  true,
		Protocol: "openai-compatible",
		Credentials: []ApiCredential{{
			ID:      "k1",
			Enabled: true,
			Status:  StatusReady,
		}},
	})
	cs.MarkCredentialAuthError("c1", "k1", 401, "http_401")
	conn, _ := cs.Get("c1")
	cred := conn.Credentials[0]
	now := time.Now().UnixMilli()
	if cred.IsAvailable(now) {
		t.Fatal("auth_error credential should be in backoff immediately")
	}
	if !cred.IsAvailable(cred.CooldownUntil + 1) {
		t.Fatal("auth_error credential should become eligible for re-probe after cooldown expires")
	}
	cs.MarkCredentialReady("c1", "k1")
	conn2, _ := cs.Get("c1")
	if conn2.Credentials[0].Status != StatusReady || conn2.Credentials[0].CooldownUntil != 0 {
		t.Fatalf("MarkCredentialReady should clear auth_error, got %+v", conn2.Credentials[0])
	}

	// RoutingGroup round-robin rotation
	gs := NewRoutingGroupStore("")
	gs.Upsert(RoutingGroup{
		ID:       "g1",
		Alias:    "balanced",
		Strategy: "round-robin",
		Models:   []string{"m1", "m2", "m3"},
		Enabled:  true,
	})
	r1 := gs.ResolveAlias("balanced")
	r2 := gs.ResolveAlias("balanced")
	r3 := gs.ResolveAlias("balanced")
	r4 := gs.ResolveAlias("balanced")
	if r1[0] != "m1" || r2[0] != "m2" || r3[0] != "m3" || r4[0] != "m1" || len(r2) != 3 {
		t.Fatalf("round-robin rotation failed: r1=%v r2=%v r3=%v r4=%v", r1, r2, r3, r4)
	}
}
