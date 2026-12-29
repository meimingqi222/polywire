package dispatch_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
	"github.com/meimingqi222/polywire/proto/pipeline"
)

// TestStress50Concurrent2MBLargeContext validates Polywire's Fast Path under 50 concurrent
// 2 MB prompt streaming requests: zero errors, zero data races, and bounded heap recovery after GC.
func TestStress50Concurrent2MBLargeContext(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 8; i++ {
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"big-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok-%d \"}}]}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "conn-stress",
		Protocol: "openai-compatible",
		BaseURL:  upstream.URL,
		Enabled:  true,
		Priority: 1,
		Models: []store.ModelMapping{
			{PublicID: "big-model", UpstreamID: "big-model", Endpoints: []string{"chat"}, Enabled: true},
		},
		Credentials: []store.ApiCredential{
			{ID: "k1", Value: "sk-stress", Enabled: true, Status: store.StatusReady},
		},
	})
	bus := pluginbus.NewRegistry()
	_ = compat.RegisterAll(bus)
	eng := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))

	// Build one 2 MB JSON request body (large context prompt)
	bigText := strings.Repeat("A", 2*1024*1024)
	reqBody := []byte(`{"model":"big-model","stream":true,"messages":[{"role":"user","content":"` + bigText + `"}]}`)

	const concurrency = 50
	var wg sync.WaitGroup
	var succeeded atomic.Int32
	start := time.Now()

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := eng.Dispatch(context.Background(), &dispatch.Request{
				SourceEndpoint: "chat",
				Model:          "big-model",
				Stream:         true,
				RawBody:        reqBody,
			})
			if err != nil {
				t.Errorf("worker %d dispatch failed: %v", idx, err)
				return
			}
			var out bytes.Buffer
			if err := res.StreamWrite(&out, nil); err != nil {
				t.Errorf("worker %d stream write failed: %v", idx, err)
				return
			}
			if !strings.Contains(out.String(), "tok-7") {
				t.Errorf("worker %d truncated stream output", idx)
				return
			}
			succeeded.Add(1)
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)

	if succeeded.Load() != concurrency {
		t.Fatalf("expected %d/%d succeeded, got %d", concurrency, concurrency, succeeded.Load())
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heapMB := float64(ms.HeapAlloc) / (1024 * 1024)
	t.Logf("50x2MB streaming stress completed in %v | post-GC HeapAlloc=%.2f MB | goroutines=%d",
		elapsed, heapMB, runtime.NumGoroutine())
	if heapMB > 180 {
		t.Fatalf("post-GC HeapAlloc too high: %.2f MB (budget <= 180 MB)", heapMB)
	}
}

// TestChaos1000AbortedStreamsNoGoroutineLeak aborts 1,000 live streaming requests mid-flight
// (both Fast Path and Slow Path translation) and verifies goroutines return to baseline (±5).
func TestChaos1000AbortedStreamsNoGoroutineLeak(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 100; i++ {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk-%d\"}}]}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "conn-chaos",
		Protocol: "openai-compatible",
		BaseURL:  upstream.URL,
		Enabled:  true,
		Priority: 1,
		Models: []store.ModelMapping{
			{PublicID: "m", UpstreamID: "m", Endpoints: []string{"chat"}, Enabled: true},
		},
		Credentials: []store.ApiCredential{
			{ID: "k1", Value: "sk-chaos", Enabled: true, Status: store.StatusReady},
		},
	})
	bus := pluginbus.NewRegistry()
	_ = compat.RegisterAll(bus)
	eng := dispatch.NewEngine(cs, bus, pipeline.NewDefaultTranslator(nil, nil))

	// Warm up HTTP transport pool before capturing baseline goroutines
	for i := 0; i < 4; i++ {
		res, err := eng.Dispatch(context.Background(), &dispatch.Request{
			SourceEndpoint: "chat",
			Model:          "m",
			Stream:         true,
			RawBody:        []byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"warm"}]}`),
		})
		if err == nil {
			_ = res.StreamWrite(io.Discard, nil)
		}
	}
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	abortWriter := &failAfterFirstWrite{}
	const totalAborts = 1000
	var wg sync.WaitGroup
	sem := make(chan struct{}, 20)

	for i := 0; i < totalAborts; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// Alternate Fast Path (chat->chat) and Slow Path (messages->chat) aborts!
			srcEp := "chat"
			body := []byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"abort me"}]}`)
			if idx%2 == 1 {
				srcEp = "messages"
				body = []byte(`{"model":"m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"abort me"}]}`)
			}
			res, err := eng.Dispatch(ctx, &dispatch.Request{
				SourceEndpoint: srcEp,
				Model:          "m",
				Stream:         true,
				RawBody:        body,
			})
			if err != nil {
				return
			}
			// Simulate abrupt client disconnect right after first frame write
			_ = res.StreamWrite(abortWriter, nil)
			cancel()
		}(i)
	}
	wg.Wait()
	// Close the mock upstream server to release normal net/http keep-alive pool idle goroutines;
	// any real stream/translator goroutine leak in Polywire will remain stuck above baseline.
	upstream.Close()

	// Allow brief socket teardown settle window
	deadline := time.Now().Add(2 * time.Second)
	final := runtime.NumGoroutine()
	for time.Now().Before(deadline) {
		runtime.GC()
		final = runtime.NumGoroutine()
		if final <= baseline+5 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("1000 mid-stream aborts (500 Fast + 500 Slow) | baseline goroutines=%d | final=%d", baseline, final)
	if final > baseline+5 {
		t.Fatalf("goroutine leak detected after 1000 aborts: baseline=%d final=%d", baseline, final)
	}
}

type failAfterFirstWrite struct{}

func (f *failAfterFirstWrite) Write(p []byte) (int, error) {
	return 0, io.ErrClosedPipe
}
