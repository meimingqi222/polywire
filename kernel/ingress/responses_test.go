package ingress_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/security"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/codebuddy"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

type responseGateway struct {
	t             *testing.T
	url, otherKey string
	requests      chan string
	cancelled     chan struct{}
}

func startResponses(t *testing.T, cache pipeline.ReplayStore) *responseGateway {
	g := &responseGateway{t: t, requests: make(chan string, 16), cancelled: make(chan struct{})}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		g.requests <- string(raw)
		if strings.Contains(string(raw), "wait-for-close") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"waiting\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"waiting\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				close(g.cancelled)
			case <-time.After(10 * time.Second):
				t.Error("upstream did not receive cancellation")
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_1","model":"claude","type":"message","role":"assistant","content":[{"type":"text","text":"reply"}],"stop_reason":"end_turn"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, ":generateContent") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"reply"}]},"finishReason":"STOP"}]}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/responses") {
			if strings.Contains(string(raw), `"stream":true`) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","response":{"id":"stream_native","status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":"stream reply"}]}]}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"native","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"native answer"}]}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Deliberately reuse the upstream ID. Branches must still have independent histories.
		if strings.Contains(string(raw), `"role":"tool"`) {
			fmt.Fprint(w, `data: {"id":"shared","model":"kimi-k3.2-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"both done"},"finish_reason":"stop"}]}

`)
		} else {
			fmt.Fprint(w, `data: {"id":"shared","model":"kimi-k3.2-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_A","type":"function","function":{"name":"ping","arguments":"{"}},{"index":1,"id":"call_B","type":"function","function":{"name":"pong","arguments":"{}"}}]},"finish_reason":null}]}

data: {"id":"shared","model":"kimi-k3.2-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}

`)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(up.Close)
	bus := pluginbus.NewRegistry()
	if err := compat.RegisterAll(bus); err != nil {
		t.Fatal(err)
	}
	if err := bus.Register(codebuddy.New()); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConnectionStore("")
	for _, id := range []string{"kimi", "native", "strip", "messages", "gemini"} {
		protocol, endpoint := "openai-responses-compatible", "responses"
		if id == "messages" {
			protocol, endpoint = "anthropic-compatible", "messages"
		}
		if id == "gemini" {
			protocol, endpoint = "gemini-compatible", "gemini"
		}
		if id == "kimi" {
			protocol, endpoint = "codebuddy-native", "chat"
		}
		cs.Upsert(store.ProviderConnection{ID: id, Protocol: protocol, BaseURL: up.URL, Enabled: true, StripPreviousResponseID: id == "strip",
			Models:      []store.ModelMapping{{PublicID: id, UpstreamID: "kimi-k3.2-flash", Endpoints: []string{endpoint}, Enabled: true}},
			Credentials: []store.ApiCredential{{ID: "c", AuthMode: store.AuthModeBearer, Value: "test", Enabled: true, Status: store.StatusReady}}})
	}
	sec := security.NewManager(security.Config{Mode: "server", MasterAPIKey: "master"})
	g.otherKey = sec.CreateUser("other", security.RoleUser).APIKey
	engine := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, cache))
	srv := httptest.NewServer(ingress.NewServer(engine, ingress.ServerConfig{Security: sec}))
	t.Cleanup(srv.Close)
	g.url = srv.URL
	return g
}

func (g *responseGateway) post(key, body string, status int) string {
	g.t.Helper()
	r, _ := http.NewRequestWithContext(g.t.Context(), "POST", g.url+"/v1/responses", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		g.t.Fatalf("status %d: %s (%v)", resp.StatusCode, b, err)
	}
	if status == 400 {
		if !strings.Contains(string(b), `"code":"previous_response_not_found"`) {
			g.t.Fatal(string(b))
		}
		return ""
	}
	var obj struct{ ID string }
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, f := range sse.NewParser().Feed(b) {
			if f.Event == "response.completed" {
				var ev struct{ Response struct{ ID string } }
				json.Unmarshal(f.Data, &ev)
				obj.ID = ev.Response.ID
			}
		}
	} else {
		json.Unmarshal(b, &obj)
	}
	if obj.ID == "" {
		g.t.Fatalf("no response ID: %s", b)
	}
	return obj.ID
}
func (g *responseGateway) next() string {
	g.t.Helper()
	select {
	case b := <-g.requests:
		return b
	default:
		g.t.Fatal("missing upstream request")
		return ""
	}
}
func (g *responseGateway) noRequest() {
	g.t.Helper()
	select {
	case b := <-g.requests:
		g.t.Fatalf("unexpected upstream request %s", b)
	default:
	}
}

const outputs = `[{"type":"function_call_output","call_id":"call_A","output":"alpha"},{"type":"function_call_output","call_id":"call_B","output":"beta"}]`

func checkTools(t *testing.T, b string) {
	t.Helper()
	var req struct {
		Messages []struct {
			Role, Content string
			ID            string `json:"tool_call_id"`
			Calls         []struct {
				ID       string
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
	}
	if err := json.Unmarshal([]byte(b), &req); err != nil {
		t.Fatal(err)
	}
	m := req.Messages
	if len(m) != 5 || m[0].Role != "system" || m[1].Content != "start" || m[2].Role != "assistant" || len(m[2].Calls) != 2 || m[2].Calls[0].ID != "call_A" || m[2].Calls[0].Function.Arguments != "{}" || m[2].Calls[1].ID != "call_B" || m[3].ID != "call_A" || m[3].Content != "alpha" || m[4].ID != "call_B" || m[4].Content != "beta" || strings.Contains(b, "previous_response_id") {
		t.Fatalf("broken replay %s", b)
	}
}

func TestResponsesHTTPContinuation(t *testing.T) {
	g := startResponses(t, nil)
	first := g.post("master", `{"model":"kimi","input":"start"}`, 200)
	g.next()
	delta := fmt.Sprintf(`{"model":"kimi","previous_response_id":"%s","stream":true,"input":%s}`, first, outputs)
	g.post(g.otherKey, delta, 400)
	g.noRequest()
	second := g.post("master", delta, 200)
	checkTools(t, g.next())
	if first == second {
		t.Fatal("ID collision")
	}
	g.post("master", fmt.Sprintf(`{"model":"kimi","previous_response_id":"%s","input":"third"}`, second), 200)
	b := g.next()
	if !strings.Contains(b, "both done") || !strings.Contains(b, "third") || strings.Count(b, "start") != 1 {
		t.Fatal(b)
	}
	g.post("master", delta, 200)
	checkTools(t, g.next())
	private := g.post("master", `{"model":"kimi","store":false,"input":"private"}`, 200)
	g.next()
	g.post("master", strings.Replace(delta, first, private, 1), 400)
	g.noRequest()
}

func TestResponsesCacheEviction(t *testing.T) {
	g := startResponses(t, pipeline.NewMemoryReplayStore(1, 0))
	first := g.post("master", `{"model":"kimi","input":"start"}`, 200)
	g.next()
	g.post("master", `{"model":"kimi","input":"other"}`, 200)
	g.next()
	g.post("master", fmt.Sprintf(`{"model":"kimi","input":"next","previous_response_id":"%s"}`, first), 400)
	g.noRequest()
}

func TestResponsesNativeAndStrip(t *testing.T) {
	g := startResponses(t, nil)
	g.post("master", `{"model":"native","previous_response_id":"opaque","input":"next"}`, 200)
	if b := g.next(); !strings.Contains(b, `"previous_response_id":"opaque"`) {
		t.Fatal(b)
	}
	g.post("master", `{"model":"strip","input":"first"}`, 200)
	g.next()
	g.post("master", `{"model":"strip","previous_response_id":"native","input":"next"}`, 200)
	if b := g.next(); strings.Contains(b, "previous_response_id") || !strings.Contains(b, "native answer") || !strings.Contains(b, "first") {
		t.Fatal(b)
	}
}

func TestResponsesReplayOtherUpstreams(t *testing.T) {
	g := startResponses(t, nil)
	for _, model := range []string{"messages", "gemini", "strip"} {
		id := g.post("master", fmt.Sprintf(`{"model":"%s","stream":%t,"input":"original"}`, model, model == "strip"), 200)
		g.next()
		g.post("master", fmt.Sprintf(`{"model":"%s","previous_response_id":"%s","input":"followup"}`, model, id), 200)
		b := g.next()
		for _, part := range []string{"original", "reply", "followup"} {
			if !strings.Contains(b, part) || strings.Contains(b, "previous_response_id") {
				t.Fatalf("%s: %s", model, b)
			}
		}
	}
}

func TestResponsesWebSocketContinuation(t *testing.T) {
	g := startResponses(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(g.url, "http")
	if c, r, err := websocket.Dial(ctx, url+"/v1/responses", nil); err == nil || r == nil || r.StatusCode != 401 {
		if c != nil {
			c.CloseNow()
		}
		t.Fatalf("unauthorized handshake %v %v", r, err)
	}
	dial := func(path string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, url+path, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer master"}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	send := func(c *websocket.Conn, body, code string) string {
		t.Helper()
		if err := c.Write(ctx, websocket.MessageText, []byte(body)); err != nil {
			t.Fatal(err)
		}
		var id string
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ev struct {
				Type     string
				Status   int
				Error    struct{ Code string }
				Response struct{ ID string }
			}
			if typ != websocket.MessageText || json.Unmarshal(b, &ev) != nil {
				t.Fatalf("bad event %s", b)
			}
			switch ev.Type {
			case "error":
				if code == "" || ev.Error.Code != code || ev.Status != 400 {
					t.Fatalf("unexpected error %s", b)
				}
				return ""
			case "response.created":
				id = ev.Response.ID
			case "response.completed":
				if code != "" || id == "" || id != ev.Response.ID {
					t.Fatalf("bad completion %s", b)
				}
				return id
			}
		}
	}
	c := dial("/v1/responses")
	first := send(c, `{"type":"response.create","model":"kimi","input":"start","store":false}`, "")
	g.next()
	delta := fmt.Sprintf(`{"type":"response.create","model":"kimi","store":false,"previous_response_id":"%s","input":%s}`, first, outputs)
	other := dial("/responses")
	send(other, delta, "previous_response_not_found")
	g.noRequest()
	send(c, delta, "")
	checkTools(t, g.next())
	warm := send(other, `{"type":"response.create","model":"kimi","generate":false,"input":"warm"}`, "")
	g.noRequest()
	send(other, fmt.Sprintf(`{"type":"response.create","model":"kimi","previous_response_id":"%s","input":"next"}`, warm), "")
	if b := g.next(); !strings.Contains(b, "warm") || !strings.Contains(b, "next") {
		t.Fatal(b)
	}
}

func TestResponsesWSConcurrentStreamsAndDisconnect(t *testing.T) {
	g := startResponses(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(g.url, "http")+"/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer master"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	send := func(id, input string) {
		b := fmt.Sprintf(`{"type":"response.create","model":"kimi","stream_id":"%s","input":"%s"}`, id, input)
		if err := c.Write(ctx, websocket.MessageText, []byte(b)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (string, string) {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			Type     string
			StreamID string `json:"stream_id"`
		}
		if json.Unmarshal(b, &event) != nil || event.StreamID == "" || event.Type == "error" {
			t.Fatalf("unexpected frame %s", b)
		}
		return event.StreamID, event.Type
	}
	send("slow", "wait-for-close")
	if id, kind := read(); id != "slow" || kind != "response.created" {
		t.Fatalf("%s %s", id, kind)
	}
	send("fast", "start")
	for {
		id, kind := read()
		if id == "fast" && kind == "response.completed" {
			break
		}
	}
	c.CloseNow()
	select {
	case <-g.cancelled:
	case <-ctx.Done():
		t.Fatal("upstream still active after disconnect")
	}
}
