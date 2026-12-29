package pluginbus

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
)

// TestHelperUDSPluginProcess acts as a real external Track 2 child process spawned by ProcessSupervisor.
// Activated only when GO_WANT_HELPER_UDS_PLUGIN=1 is set in the child environment.
func TestHelperUDSPluginProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_UDS_PLUGIN") != "1" {
		return
	}
	sockPath := os.Getenv("POLYWIRE_PLUGIN_SOCKET")
	token := os.Getenv("POLYWIRE_PLUGIN_TOKEN")
	if sockPath == "" {
		os.Exit(2)
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		os.Exit(3)
	}
	mux := http.NewServeMux()
	checkTok := func(w http.ResponseWriter, r *http.Request) bool {
		if token != "" && r.Header.Get("X-Polywire-Plugin-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		if !checkTok(w, r) {
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	mux.HandleFunc("GET /v1/manifest", func(w http.ResponseWriter, r *http.Request) {
		if !checkTok(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"id":          "helper-ondemand",
				"version":     "1.0.0",
				"displayName": "Helper On-Demand",
				"category":    "external",
				"protocols":   []string{"helper-ondemand"},
			},
			"endpoints": []string{"chat"},
		})
	})
	mux.HandleFunc("POST /v1/invoke", func(w http.ResponseWriter, r *http.Request) {
		if !checkTok(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-sup","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"supervised ok"},"finish_reason":"stop"}]}`))
	})
	_ = http.Serve(ln, mux)
	os.Exit(0)
}

func TestProcessSupervisorOnDemandSpawnAndIdleReap(t *testing.T) {
	bus := NewRegistry()
	sup, err := NewProcessSupervisor(bus, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sup.StopAll()

	spec := ExternalPluginSpec{
		Manifest: PluginManifest{
			ID:          "helper-ondemand",
			Version:     "1.0.0",
			DisplayName: "Helper On-Demand",
			Category:    "external",
			Protocols:   []string{"helper-ondemand"},
		},
		Endpoints:           []string{"chat"},
		Exec:                []string{os.Args[0], "-test.run=^TestHelperUDSPluginProcess$"},
		Lifecycle:           LifecycleOnDemand,
		IdleTTLSeconds:      1,
		StartTimeoutSeconds: 5,
		Env: map[string]string{
			"GO_WANT_HELPER_UDS_PLUGIN": "1",
		},
	}

	sp, err := sup.RegisterSpec(context.Background(), spec, "")
	if err != nil {
		t.Fatalf("RegisterSpec failed: %v", err)
	}

	// Before any call: MUST be stopped (0 child process, 0 MB idle!)
	if st := sp.Status(); st.State != "stopped" || st.PID != 0 {
		t.Fatalf("expected on-demand plugin to start stopped, got %+v", st)
	}

	// Invoke triggers lazy spawn + authenticated UDS call
	resp, err := sp.Invoke(context.Background(), &InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "m",
		Body:            []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
		Connection:      store.ProviderConnection{ID: "c1", Protocol: "helper-ondemand"},
	})
	if err != nil {
		t.Fatalf("supervised invoke failed: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}
	if st := sp.Status(); st.State != "running" || st.PID == 0 {
		t.Fatalf("expected plugin running after invoke, got %+v", st)
	}

	// Wait for IdleTTLSeconds (1s) + reaper tick → process MUST auto-reap to stopped!
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sp.Status().State == "stopped" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := sp.Status(); st.State != "stopped" {
		t.Fatalf("expected on-demand plugin to auto-reap after idle TTL, got %+v", st)
	}
}

func TestProcessSupervisorReloadFollowsSymlinkDirectories(t *testing.T) {
	realDir := t.TempDir()
	plugSrc := realDir + "/my-plugin"
	if err := os.MkdirAll(plugSrc, 0o700); err != nil {
		t.Fatal(err)
	}
	specJSON := `{
		"manifest": {"id": "symlinked-plug", "version": "1.0.0", "displayName": "Sym", "category": "external", "protocols": ["sym-proto"]},
		"endpoints": ["chat"],
		"exec": ["/bin/echo"],
		"lifecycle": "on-demand"
	}`
	if err := os.WriteFile(plugSrc+"/plugin.json", []byte(specJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	if err := os.Symlink(plugSrc, pluginsDir+"/my-plugin"); err != nil {
		t.Fatal(err)
	}

	bus := NewRegistry()
	sup, err := NewProcessSupervisor(bus, pluginsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer sup.StopAll()

	sum, err := sup.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if len(sum.Loaded) != 1 || sum.Loaded[0] != "symlinked-plug" {
		t.Fatalf("expected symlinked-plug to load, got %+v", sum)
	}
	if _, ok := bus.ByProtocol("sym-proto"); !ok {
		t.Fatal("expected sym-proto registered in bus")
	}
}
