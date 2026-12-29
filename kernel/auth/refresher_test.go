package auth

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

type stubAuthPlugin struct {
	calls atomic.Int32
	delay time.Duration
}

func (p *stubAuthPlugin) Manifest() pluginbus.PluginManifest {
	return pluginbus.PluginManifest{ID: "stub-auth", Protocols: []string{"stub-auth"}}
}
func (p *stubAuthPlugin) Transport() pluginbus.TransportCapability { return nil }
func (p *stubAuthPlugin) Auth() pluginbus.AuthCapability           { return p }
func (p *stubAuthPlugin) Catalog() pluginbus.CatalogCapability     { return nil }
func (p *stubAuthPlugin) Quota() pluginbus.QuotaCapability         { return nil }
func (p *stubAuthPlugin) Hooks() pluginbus.HooksCapability         { return nil }

func (p *stubAuthPlugin) RefreshAuth(_ context.Context, _ store.ProviderConnection, _ store.ApiCredential) (*pluginbus.AuthPatch, error) {
	p.calls.Add(1)
	time.Sleep(p.delay)
	newTok := "refreshed-access-token"
	exp := time.Now().Add(time.Hour).UnixMilli()
	ready := store.StatusReady
	return &pluginbus.AuthPatch{
		CredentialValue: &newTok,
		ExpiresAtMs:     &exp,
		Status:          &ready,
		ContextPatch:    map[string]any{"refreshCount": 1},
	}, nil
}

func TestRefresherCoalescesConcurrentCallsAndPreservesConcurrentEdits(t *testing.T) {
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "conn-1",
		Protocol: "stub-auth",
		Enabled:  true,
		Models: []store.ModelMapping{
			{PublicID: "m1", UpstreamID: "m1", Endpoints: []string{"chat"}, Enabled: true},
		},
		Credentials: []store.ApiCredential{
			{
				ID:      "cred-1",
				Value:   "stale-token",
				Enabled: true,
				Status:  store.StatusReady,
				Context: map[string]any{
					"expiresAtMs":  time.Now().Add(-time.Minute).UnixMilli(),
					"refreshToken": "keep-me",
				},
			},
		},
	})

	ref := NewRefresher(cs)
	plug := &stubAuthPlugin{delay: 30 * time.Millisecond}
	conn, _ := cs.Get("conn-1")

	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got, err := ref.EnsureFresh(context.Background(), *conn, conn.Credentials[0], plug, false)
			if err != nil {
				t.Errorf("goroutine %d failed: %v", idx, err)
				return
			}
			results[idx] = got.Value
		}(i)
	}

	// Simulate concurrent model update while refresh is in flight
	time.Sleep(10 * time.Millisecond)
	cs.UpdateConnectionModels("conn-1", []store.ModelMapping{
		{PublicID: "m1", UpstreamID: "m1", Endpoints: []string{"chat"}, Enabled: true},
		{PublicID: "m2", UpstreamID: "m2", Endpoints: []string{"chat"}, Enabled: true},
	}, "")

	wg.Wait()

	if plug.calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced RefreshAuth call, got %d", plug.calls.Load())
	}
	for i, v := range results {
		if v != "refreshed-access-token" {
			t.Fatalf("caller %d got token %q", i, v)
		}
	}

	finalConn, _ := cs.Get("conn-1")
	if len(finalConn.Models) != 2 {
		t.Fatalf("concurrent model update was clobbered! models=%d", len(finalConn.Models))
	}
	if finalConn.Credentials[0].Context["refreshToken"] != "keep-me" {
		t.Fatalf("existing credential context key lost: %+v", finalConn.Credentials[0].Context)
	}
}
