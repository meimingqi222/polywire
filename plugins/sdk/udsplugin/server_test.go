package udsplugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
)

func TestUDSPluginSDKRoundtripJSONAndSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"sdk ok"}}]}`)
	}))
	defer upstream.Close()

	dir, err := os.MkdirTemp("/tmp", "pw-sdk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "plug.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = ServeUnix(ctx, sock, "tok-xyz", compat.NewOpenAICompatible())
	}()

	// Wait for socket
	var client *pluginbus.ExternalUDSPlugin
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, cerr := pluginbus.ConnectExternalUDS(context.Background(), sock, "tok-xyz")
		if cerr == nil {
			client = c
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if client == nil {
		t.Fatal("failed to connect to udsplugin server")
	}

	conn := store.ProviderConnection{ID: "c1", Protocol: "openai-compatible", BaseURL: upstream.URL}
	cred := store.ApiCredential{ID: "k1", Value: "sk-1"}

	// JSON roundtrip
	resp, err := client.Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "m1",
		Body:            []byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`),
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil || !strings.Contains(string(resp.Body), "sdk ok") {
		t.Fatalf("JSON roundtrip failed: resp=%+v err=%v", resp, err)
	}

	// Streaming SSE roundtrip
	sResp, err := client.Invoke(context.Background(), &pluginbus.InvokeRequest{
		Endpoint:        "chat",
		UpstreamModelID: "m1",
		Stream:          true,
		Body:            []byte(`{"model":"m1","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Connection:      conn,
		Credential:      cred,
	})
	if err != nil || !sResp.Stream || sResp.StreamBody == nil {
		t.Fatalf("SSE roundtrip failed: resp=%+v err=%v", sResp, err)
	}
	defer sResp.StreamBody.Close()
	out, _ := io.ReadAll(sResp.StreamBody)
	if !strings.Contains(string(out), `"content":"hi"`) {
		t.Fatalf("unexpected SSE output: %s", string(out))
	}
}
