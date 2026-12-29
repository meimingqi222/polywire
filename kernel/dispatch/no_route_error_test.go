package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/ingress"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

func TestDispatchAllRateLimitedCredentialsReturns429WithReason(t *testing.T) {
	bus := pluginbus.NewRegistry()
	_ = bus.Register(&statusReturnPlugin{
		id:        "rate-limit-plug",
		protocol:  "rate-limit-native",
		endpoints: []string{"chat"},
		invokeFunc: func(context.Context, *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			t.Fatal("cooldown credential must not be invoked")
			return nil, nil
		},
	})

	cs := store.NewConnectionStore("")
	until := time.Now().Add(90 * time.Second).UnixMilli()
	cs.Upsert(store.ProviderConnection{
		ID:       "c-rate",
		Name:     "CodeBuddy",
		Protocol: "rate-limit-native",
		Enabled:  true,
		Models: []store.ModelMapping{{
			PublicID:   "hy4.1-flash",
			UpstreamID: "hy4.1-flash",
			Endpoints:  []string{"chat"},
			Enabled:    true,
		}},
		Credentials: []store.ApiCredential{{
			ID:              "cred1",
			Label:           "主账号",
			Value:           "sk-test",
			Enabled:         true,
			Status:          store.StatusCooldown,
			CooldownUntil:   until,
			LastError:       "您使用 Hy4.1 flash 模型的免费额度已超出频率限制",
			LastErrorStatus: http.StatusTooManyRequests,
		}},
	})

	eng := dispatch.NewEngine(cs, bus, nil)
	var metric dispatch.DispatchMetric
	eng.OnComplete = func(m dispatch.DispatchMetric) { metric = m }

	_, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "responses",
		Model:          "hy4.1-flash",
		Stream:         false,
		RawBody:        []byte(`{"model":"hy4.1-flash","input":"hi"}`),
	})
	var noRoute *dispatch.NoRouteError
	if !errors.As(err, &noRoute) {
		t.Fatalf("expected NoRouteError, got %T %v", err, err)
	}
	if noRoute.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for rate-limited credential, got %d (%s)", noRoute.StatusCode, noRoute.Error())
	}
	if !strings.Contains(noRoute.Reason, "免费额度已超出频率限制") {
		t.Fatalf("expected upstream reason in error, got %q", noRoute.Reason)
	}
	if noRoute.RetryAfterMs <= 0 {
		t.Fatalf("expected positive RetryAfterMs, got %d", noRoute.RetryAfterMs)
	}
	if metric.StatusCode != http.StatusTooManyRequests || !strings.Contains(metric.ErrorMessage, "免费额度") {
		t.Fatalf("expected failed request to be recorded in metrics, got %+v", metric)
	}
	if metric.ConnectionName != "CodeBuddy" || metric.UpstreamModel != "hy4.1-flash" {
		t.Fatalf("expected metric to retain route diagnostics, got %+v", metric)
	}
}

func TestDispatchUnknownModelStillReturns404(t *testing.T) {
	bus := pluginbus.NewRegistry()
	_ = bus.Register(&statusReturnPlugin{
		id:        "unknown-model-plug",
		protocol:  "unknown-model-native",
		endpoints: []string{"chat"},
		invokeFunc: func(context.Context, *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			return nil, errors.New("unexpected invoke")
		},
	})
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "c-unknown",
		Protocol: "unknown-model-native",
		Enabled:  true,
		Models:   []store.ModelMapping{{PublicID: "other-model", UpstreamID: "other-model", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{
			ID: "k1", Value: "sk-1", Enabled: true, Status: store.StatusReady,
		}},
	})
	eng := dispatch.NewEngine(cs, bus, nil)
	_, err := eng.Dispatch(context.Background(), &dispatch.Request{
		SourceEndpoint: "chat",
		Model:          "does-not-exist",
		RawBody:        []byte(`{"model":"does-not-exist","messages":[]}`),
	})
	var noRoute *dispatch.NoRouteError
	if !errors.As(err, &noRoute) {
		t.Fatalf("expected NoRouteError, got %T %v", err, err)
	}
	if noRoute.StatusCode != 0 {
		t.Fatalf("unknown model should remain a plain 404, got status %d (%s)", noRoute.StatusCode, noRoute.Error())
	}
}

func TestHTTPGatewayReturns429AndRetryAfterForCooledDownCredential(t *testing.T) {
	bus := pluginbus.NewRegistry()
	_ = bus.Register(&statusReturnPlugin{
		id:        "gateway-rate-plug",
		protocol:  "gateway-rate-native",
		endpoints: []string{"chat"},
		invokeFunc: func(context.Context, *pluginbus.InvokeRequest) (*pluginbus.InvokeResponse, error) {
			t.Fatal("cooldown credential must not be invoked")
			return nil, nil
		},
	})
	cs := store.NewConnectionStore("")
	cs.Upsert(store.ProviderConnection{
		ID:       "c-gw",
		Name:     "CodeBuddy",
		Protocol: "gateway-rate-native",
		Enabled:  true,
		Models: []store.ModelMapping{{
			PublicID: "hy4.1-flash", UpstreamID: "hy4.1-flash", Endpoints: []string{"chat"}, Enabled: true,
		}},
		Credentials: []store.ApiCredential{{
			ID: "cred-gw", Value: "sk", Enabled: true,
			Status:          store.StatusCooldown,
			CooldownUntil:   time.Now().Add(time.Minute).UnixMilli(),
			LastError:       "您使用 Hy4.1 flash 模型的免费额度已超出频率限制，可在 2026-12-30 15:42:50 重置后继续使用。",
			LastErrorStatus: http.StatusTooManyRequests,
		}},
	})
	eng := dispatch.NewEngine(cs, bus, nil)
	gateway := httptest.NewServer(ingress.NewServer(eng, ingress.ServerConfig{Mode: "server"}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"hy4.1-flash","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 from gateway, got %d: %s", resp.StatusCode, string(body))
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header")
	}
	var envelope struct {
		Error map[string]any `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Error == nil {
		t.Fatalf("expected JSON error envelope, got %s", string(body))
	}
	msg, _ := envelope.Error["message"].(string)
	if !strings.Contains(msg, "免费额度已超出频率限制") {
		t.Fatalf("expected upstream reason in gateway error message, got %q", msg)
	}
	if envelope.Error["type"] != "rate_limit_error" {
		t.Fatalf("expected rate_limit_error type, got %v", envelope.Error["type"])
	}
}
