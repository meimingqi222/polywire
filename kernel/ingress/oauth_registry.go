package ingress

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

// oauthFlowKind classifies how an interactive OAuth login completes.
type oauthFlowKind string

const (
	// oauthKindPKCE: open authorize URL; provider redirects back with code+state (loopback listener or paste).
	oauthKindPKCE oauthFlowKind = "pkce"
	// oauthKindDevice: device code / browser-confirm polling until tokens are issued.
	oauthKindDevice oauthFlowKind = "device"
	// oauthKindLoopbackPost: open a provider page that POSTs credentials (e.g. apiKey JSON) to our loopback listener.
	oauthKindLoopbackPost oauthFlowKind = "loopback_post"
)

// oauthStartInput is the provider-agnostic input for starting an OAuth login.
type oauthStartInput struct {
	PluginID string
	Protocol string
	Name     string
	BaseURL  string
	ProxyURL string
	Region   string
}

// oauthStartOutput is returned by a provider strategy when a flow has been initiated.
type oauthStartOutput struct {
	Kind            oauthFlowKind
	AuthorizeURL    string
	VerificationURL string
	UserCode        string
	DeviceCode      string // opaque poll state (device_code / state / flow_id / nonce)
	State           string
	RedirectURI     string
	CallbackHint    string // auto_loopback | paste_code | browser_confirm | loopback_post
	ExpiresInSec    int64
	IntervalSec     int
	BaseURL         string
	Headers         map[string]string
	Data            map[string]any // provider-specific state persisted on the session
}

// oauthPollOutput is returned by a device-flow strategy poll.
type oauthPollOutput struct {
	Pending    bool
	SlowDown   bool
	ErrMsg     string
	Credential *oauthCredential
}

// oauthExchangeInput carries the authorization code or full callback payload for code-based flows.
type oauthExchangeInput struct {
	Code        string
	CallbackURL string
	RawBody     string
}

// oauthCredential is the normalized credential produced by any OAuth strategy.
type oauthCredential struct {
	Value      string
	AuthMode   store.CredentialAuthMode
	HeaderName string
	BaseURL    string
	Headers    map[string]string
	Context    map[string]any
}

// oauthStrategy implements the Strategy pattern for one or more providers.
// Providers sharing the same flow shape (PKCE loopback, device code, etc.) reuse the same implementation.
type oauthStrategy struct {
	kind     oauthFlowKind
	start    func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error)
	poll     func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error)
	exchange func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error)
}

var oauthStrategyRegistry = map[string]*oauthStrategy{}

func registerOAuthStrategy(ids []string, s *oauthStrategy) {
	for _, id := range ids {
		oauthStrategyRegistry[id] = s
	}
}

func oauthStrategyFor(pluginID string) (*oauthStrategy, bool) {
	s, ok := oauthStrategyRegistry[pluginID]
	return s, ok
}

// oauthStrategySupports reports whether the plugin supports the requested frontend flow type.
func oauthStrategySupports(pluginID, flowType string) bool {
	s, ok := oauthStrategyFor(pluginID)
	if !ok {
		return false
	}
	switch flowType {
	case "device_flow":
		return s.kind == oauthKindDevice
	case "oauth_pkce":
		return s.kind == oauthKindPKCE || s.kind == oauthKindLoopbackPost
	}
	return false
}

func dataString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func sessionDataString(sess *AuthFlowSession, key string) string {
	if sess == nil || sess.strategyData == nil {
		return ""
	}
	if v, ok := sess.strategyData[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func sessionDataBool(sess *AuthFlowSession, key string) bool {
	if sess == nil || sess.strategyData == nil {
		return false
	}
	v, _ := sess.strategyData[key].(bool)
	return v
}

// applyOAuthCredential persists an oauthCredential as a managed Connection and completes the session.
func (s *Server) applyOAuthCredential(sess *AuthFlowSession, cred *oauthCredential) string {
	baseURL := firstNonEmpty(cred.BaseURL, sess.baseURL)
	authMode := cred.AuthMode
	if authMode == "" {
		authMode = store.AuthModeBearer
	}
	credCtx := cred.Context
	if credCtx == nil {
		credCtx = map[string]any{}
	}
	if _, ok := credCtx["authKind"]; !ok {
		credCtx["authKind"] = "oauth"
	}
	now := time.Now().UnixMilli()
	var fallbackModels []store.ModelMapping
	if plug, ok := s.engine.Bus.ByProtocol(sess.Protocol); ok && plug.Catalog() != nil {
		fallbackModels = plug.Catalog().FallbackModels()
	}
	var meta map[string]any
	settings := map[string]any{}
	if tokenURL := httpx.MapString(credCtx, "tokenUrl"); tokenURL != "" {
		settings["tokenUrl"] = tokenURL
	}
	if region := httpx.MapString(credCtx, "region"); region != "" {
		settings["region"] = region
	}
	if len(settings) > 0 {
		meta = map[string]any{"settings": settings}
	}
	conn := store.ProviderConnection{
		Metadata:  meta,
		ID:        "conn_" + randomHex(6),
		Name:      sess.name,
		Protocol:  sess.Protocol,
		PluginID:  sess.PluginID,
		BaseURL:   baseURL,
		ProxyURL:  sess.proxyURL,
		Enabled:   true,
		Priority:  10,
		Weight:    1,
		Headers:   cred.Headers,
		Models:    fallbackModels,
		CreatedAt: now,
		UpdatedAt: now,
		Credentials: []store.ApiCredential{
			{
				ID:         "cred_" + randomHex(4),
				Label:      "default",
				AuthMode:   authMode,
				HeaderName: cred.HeaderName,
				Value:      cred.Value,
				Enabled:    true,
				Status:     store.StatusReady,
				CreatedAt:  now,
				Context:    credCtx,
			},
		},
	}
	s.engine.Store.Upsert(conn)
	_ = s.engine.Store.Save()
	if sess.PluginID == "claude" {
		s.promoteClaudeOAuthCred(conn.ID)
	}
	if credCtx["githubToken"] != nil {
		_ = refreshCopilotCredNow(context.Background(), s, conn.ID)
	}
	go s.discoverModelsAsync(conn.ID)
	return conn.ID
}

// completeOAuthCodeWithStrategy drives a provider strategy's exchange and finishes the session.
func (s *Server) completeOAuthCodeWithStrategy(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput, w http.ResponseWriter) {
	sess.mu.Lock()
	if sess.Status != "pending" {
		status := sess.Status
		sess.mu.Unlock()
		if status == "completed" {
			writeJSON(w, http.StatusOK, snapshotAuthFlowSession(sess))
		} else {
			writeJSONError(w, http.StatusConflict, "flow_error", "授权流程已结束，请重新发起")
		}
		return
	}
	sess.Status = "completing"
	sess.mu.Unlock()

	fail := func(msg string) {
		sess.mu.Lock()
		if sess.Status == "completing" {
			sess.Status = "pending"
		}
		sess.mu.Unlock()
		writeJSONError(w, http.StatusBadGateway, "oauth_error", msg)
	}

	strat, ok := oauthStrategyFor(sess.PluginID)
	if !ok || strat.exchange == nil {
		fail("该插件不支持 OAuth 授权码兑换")
		return
	}
	cred, err := strat.exchange(ctx, sess, in)
	if err != nil {
		fail(err.Error())
		return
	}
	connID := s.applyOAuthCredential(sess, cred)
	sess.mu.Lock()
	if sess.Status != "completing" {
		sess.mu.Unlock()
		s.engine.Store.Delete(connID)
		_ = s.engine.Store.Save()
		writeJSONError(w, http.StatusConflict, "flow_error", "授权流程已取消")
		return
	}
	sess.Status = "completed"
	sess.ConnectionID = connID
	cancel := sess.cancelLoop
	sess.cancelLoop = nil
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, snapshotAuthFlowSession(sess))
}

// oauthHTTPJSON performs a JSON request and decodes into out; returns status code + raw body.
func oauthHTTPJSON(ctx context.Context, proxyURL, method, rawURL string, headers map[string]string, body any, out any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client, err := httpx.ClientForProxy(proxyURL)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, raw, nil
}

func oauthErr(format string, args ...any) error { return fmt.Errorf(format, args...) }
