package ingress

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/claude"
	"github.com/meimingqi222/polywire/plugins/builtin/codex"
	"github.com/meimingqi222/polywire/plugins/builtin/gemini"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/plugins/builtin/xai"
)

// AuthFlowSession tracks one interactive login or connection creation workflow across
// API key, GitHub Device Flow, and OAuth PKCE methods.
type AuthFlowSession struct {
	ID              string         `json:"id"`
	PluginID        string         `json:"pluginId"`
	Protocol        string         `json:"protocol"`
	FlowType        string         `json:"flowType"` // "api_key" | "device_flow" | "oauth_pkce"
	Status          string         `json:"status"`   // "pending" | "completed" | "failed"
	VerificationURL string         `json:"verificationUrl,omitempty"`
	UserCode        string         `json:"userCode,omitempty"`
	AuthorizeURL    string         `json:"authorizeUrl,omitempty"`
	CallbackHint    string         `json:"callbackHint,omitempty"` // "auto_loopback" | "paste_code"
	ExpiresAtMs     int64          `json:"expiresAtMs"`
	ConnectionID    string         `json:"connectionId,omitempty"`
	Error           string         `json:"error,omitempty"`
	Meta            map[string]any `json:"meta,omitempty"`

	// Internal fields never serialized to API responses
	deviceCode   string
	codeVerifier string
	state        string
	redirectURI  string
	intervalSec  int
	lastPollMs   int64
	deviceKind   string
	deviceID     string
	region       string
	tokenURL     string
	clientID     string
	clientSecret string
	headers      map[string]string
	settings     map[string]any
	name         string
	baseURL      string
	proxyURL     string
	cancelLoop   context.CancelFunc
	strategyKind oauthFlowKind
	strategyData map[string]any
	mu           sync.Mutex
}

type authFlowManager struct {
	mu       sync.Mutex
	sessions map[string]*AuthFlowSession
}

func newAuthFlowManager() *authFlowManager {
	return &authFlowManager{
		sessions: make(map[string]*AuthFlowSession),
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func generatePKCE() (verifier, challenge string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func (m *authFlowManager) put(s *AuthFlowSession) {
	m.mu.Lock()
	now := time.Now().UnixMilli()
	var expired []*AuthFlowSession
	for id, old := range m.sessions {
		if old.ExpiresAtMs > 0 && now > old.ExpiresAtMs+5*60_000 {
			expired = append(expired, old)
			delete(m.sessions, id)
		}
	}
	m.sessions[s.ID] = s
	m.mu.Unlock()
	for _, old := range expired {
		old.finish("failed", "", "expired")
	}
}

func (m *authFlowManager) cancelPendingForRedirectURI(redirectURI string) {
	if redirectURI == "" {
		return
	}
	m.mu.Lock()
	var stale []*AuthFlowSession
	for _, old := range m.sessions {
		if old.redirectURI == redirectURI {
			stale = append(stale, old)
		}
	}
	m.mu.Unlock()
	for _, old := range stale {
		old.finish("failed", "", "superseded")
	}
}

func (m *authFlowManager) get(id string) (*AuthFlowSession, bool) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return snapshotAuthFlowSession(s), true
}

// snapshotAuthFlowSession copies exported fields without copying sync.Mutex.
func snapshotAuthFlowSession(s *AuthFlowSession) *AuthFlowSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &AuthFlowSession{
		ID:              s.ID,
		PluginID:        s.PluginID,
		Protocol:        s.Protocol,
		FlowType:        s.FlowType,
		Status:          s.Status,
		VerificationURL: s.VerificationURL,
		UserCode:        s.UserCode,
		AuthorizeURL:    s.AuthorizeURL,
		CallbackHint:    s.CallbackHint,
		ExpiresAtMs:     s.ExpiresAtMs,
		ConnectionID:    s.ConnectionID,
		Error:           s.Error,
		Meta:            s.Meta,
	}
}

func (m *authFlowManager) getLive(id string) *AuthFlowSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (s *AuthFlowSession) finish(status, connID, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Status != "pending" && s.Status != "completing" {
		return
	}
	s.Status = status
	s.ConnectionID = connID
	s.Error = errMsg
	if s.cancelLoop != nil {
		s.cancelLoop()
		s.cancelLoop = nil
	}
}

type pkceProviderConfig struct {
	AuthorizeURL string
	TokenURL     string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	Scopes       string
	UseJSON      bool
	// DiscoveryURL, when set, resolves authorization_endpoint/token_endpoint from OIDC metadata.
	DiscoveryURL string
	ExtraParams  url.Values
	// Hint shown in UI: auto_loopback when local callback listener catches it,
	// paste_code when provider shows a code the user can paste back.
	CallbackHint string
}

var (
	xaiOAuthDiscoveryURL = "https://auth.x.ai/.well-known/openid-configuration"
	ompOAuthDiscoveryURL = "https://auth.stencil.so/.well-known/openid-configuration"
	xaiFallbackAuthURL   = "https://auth.x.ai/oauth2/authorize"
	ompFallbackAuthURL   = "https://auth.stencil.so/oauth/authorize"
)

func pkceConfigForPlugin(pluginID string) (pkceProviderConfig, bool) {
	switch pluginID {
	case "claude":
		return pkceProviderConfig{
			AuthorizeURL: "https://claude.ai/oauth/authorize",
			TokenURL:     claude.DefaultTokenURL,
			ClientID:     claude.DefaultClientID,
			RedirectURI:  "https://console.anthropic.com/oauth/code/callback",
			Scopes:       "org:create_api_key user:profile user:inference",
			UseJSON:      true,
			CallbackHint: "paste_code",
		}, true
	case "codex":
		return pkceProviderConfig{
			AuthorizeURL: "https://auth.openai.com/oauth/authorize",
			TokenURL:     codex.DefaultTokenURL,
			ClientID:     codex.ClientID,
			RedirectURI:  "http://localhost:1455/auth/callback",
			Scopes:       "openid profile email offline_access",
			UseJSON:      false,
			ExtraParams: url.Values{
				"codex_cli_simplified_flow":  {"true"},
				"id_token_add_organizations": {"true"},
			},
			CallbackHint: "auto_loopback",
		}, true
	case "gemini":
		return pkceProviderConfig{
			AuthorizeURL: "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:     gemini.DefaultGoogleTokenURL,
			ClientID:     gemini.ClientID(),
			ClientSecret: gemini.ClientSecret(),
			RedirectURI:  "http://127.0.0.1:59656/oauth2callback",
			Scopes:       "https://www.googleapis.com/auth/cloud-platform https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile",
			ExtraParams: url.Values{
				"access_type": {"offline"},
				"prompt":      {"consent"},
			},
			CallbackHint: "auto_loopback",
		}, true
	case "xai":
		return pkceProviderConfig{
			AuthorizeURL: xaiFallbackAuthURL,
			TokenURL:     xai.DefaultOAuthTokenURL,
			ClientID:     xai.DefaultClientID,
			RedirectURI:  "http://127.0.0.1:56121/callback",
			Scopes:       "openid profile email offline_access grok-cli:access api:access",
			DiscoveryURL: xaiOAuthDiscoveryURL,
			ExtraParams: url.Values{
				"plan": {"generic"},
			},
			CallbackHint: "auto_loopback",
		}, true
	case "omp-pass":
		return pkceProviderConfig{
			AuthorizeURL: ompFallbackAuthURL,
			TokenURL:     "https://auth.stencil.so/oauth/token",
			ClientID:     "omp",
			RedirectURI:  "http://127.0.0.1:54547/callback",
			Scopes:       "openid profile email offline_access",
			DiscoveryURL: ompOAuthDiscoveryURL,
			CallbackHint: "auto_loopback",
		}, true
	case "dimagent":
		return dimagentPKCEConfig(), true
	case "meoo":
		return meooPKCEConfig(), true
	case "commandcode-plan":
		return pkceProviderConfig{
			AuthorizeURL: "https://commandcode.ai/studio/auth/cli",
			TokenURL:     "https://api.commandcode.ai/alpha/whoami",
			ClientID:     "commandcode-cli",
			RedirectURI:  "http://127.0.0.1:59654/callback",
			CallbackHint: "loopback_post",
		}, true
	case "zed":
		return pkceProviderConfig{
			AuthorizeURL: "https://zed.dev/native_app_signin",
			TokenURL:     "https://cloud.zed.dev/client/llm_tokens",
			ClientID:     "zed-native-app",
			RedirectURI:  "http://127.0.0.1:59655/callback",
			CallbackHint: "auto_loopback",
		}, true
	case "raccoon":
		return pkceProviderConfig{
			AuthorizeURL: "https://xiaohuanxiong.com/code/authorize",
			TokenURL:     "https://xiaohuanxiong.com/api/web/auth/v1/login_with_authorization_code",
			ClientID:     "raccoon-desktop",
			RedirectURI:  "http://127.0.0.1:59657/auth/callback",
			CallbackHint: "auto_loopback",
		}, true
	}
	return pkceProviderConfig{}, false
}

// resolveDiscovery fills AuthorizeURL / TokenURL from OIDC discovery when configured.
// Falls back to static defaults on network/parse failure so login can still proceed.
func resolveDiscovery(ctx context.Context, cfg *pkceProviderConfig, proxyURL string) {
	if cfg.DiscoveryURL == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.DiscoveryURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	client, err := httpx.ClientForProxy(proxyURL)
	if err != nil {
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}
	var d struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&d) == nil {
		if d.AuthorizationEndpoint != "" {
			cfg.AuthorizeURL = d.AuthorizationEndpoint
		}
		if d.TokenEndpoint != "" {
			cfg.TokenURL = d.TokenEndpoint
		}
	}
}

func buildPKCEAuthorizeURL(cfg pkceProviderConfig, challenge, state string) string {
	q := url.Values{
		"code":                  {"true"},
		"client_id":             {cfg.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {cfg.RedirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	if cfg.Scopes != "" {
		q.Set("scope", cfg.Scopes)
	}
	if cfg.ClientID != "" && strings.Contains(cfg.Scopes, "openid") {
		q.Set("nonce", randomHex(16))
	}
	for k, vals := range cfg.ExtraParams {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	return cfg.AuthorizeURL + "?" + q.Encode()
}

func (s *Server) handleStartAuthFlow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PluginID string            `json:"pluginId"`
		Protocol string            `json:"protocol"`
		FlowType string            `json:"flowType"`
		Name     string            `json:"name"`
		BaseURL  string            `json:"baseUrl"`
		ProxyURL string            `json:"proxyUrl"`
		Region   string            `json:"region"`
		APIKey   string            `json:"apiKey"`
		Headers  map[string]string `json:"headers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if req.PluginID == "" && req.Protocol == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "pluginId or protocol is required")
		return
	}

	proto := req.Protocol
	if proto == "" {
		if plug, ok := s.engine.Bus.ByID(req.PluginID); ok {
			if m := plug.Manifest(); len(m.Protocols) > 0 {
				proto = m.Protocols[0]
			}
		} else {
			proto = req.PluginID
		}
	}
	if req.Name == "" {
		req.Name = req.PluginID
		if req.Name == "" {
			req.Name = proto
		}
	}

	flowID := "flow_" + randomHex(8)
	now := time.Now().UnixMilli()

	switch req.FlowType {
	case "", "api_key":
		if req.APIKey == "" {
			sess := &AuthFlowSession{
				ID:          flowID,
				PluginID:    req.PluginID,
				Protocol:    proto,
				FlowType:    "api_key",
				Status:      "pending",
				ExpiresAtMs: now + 15*60_000,
				name:        req.Name,
				baseURL:     req.BaseURL,
				proxyURL:    req.ProxyURL,
			}
			s.authFlows.put(sess)
			writeJSON(w, http.StatusOK, sess)
			return
		}
		credCtx := map[string]any{"authKind": apiKeyKindForPlugin(req.PluginID)}
		if region := strings.TrimSpace(req.Region); region != "" {
			credCtx["region"] = region
		}
		conn := s.createConnectionFromToken(req.PluginID, proto, req.Name, req.BaseURL, req.ProxyURL, req.APIKey, req.Headers, credCtx)
		go s.discoverModelsAsync(conn.ID)
		sess := &AuthFlowSession{
			ID:           flowID,
			PluginID:     req.PluginID,
			Protocol:     proto,
			FlowType:     "api_key",
			Status:       "completed",
			ExpiresAtMs:  now + 60_000,
			ConnectionID: conn.ID,
		}
		s.authFlows.put(sess)
		writeJSON(w, http.StatusOK, sess)

	case "device_flow", "oauth_pkce":
		strat, ok := oauthStrategyFor(req.PluginID)
		if !ok || !oauthStrategySupports(req.PluginID, req.FlowType) {
			writeJSONError(w, http.StatusBadRequest, "unsupported_error", "该插件的 OAuth 授权登录暂未配置，请使用 API Key 接入")
			return
		}
		out, err := strat.start(r.Context(), oauthStartInput{
			PluginID: req.PluginID,
			Protocol: proto,
			Name:     req.Name,
			BaseURL:  req.BaseURL,
			ProxyURL: req.ProxyURL,
			Region:   req.Region,
		})
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "unsupported_error", err.Error())
			return
		}
		expires := positiveOr(out.ExpiresInSec, 900)
		sess := &AuthFlowSession{
			ID:              flowID,
			PluginID:        req.PluginID,
			Protocol:        proto,
			FlowType:        req.FlowType,
			Status:          "pending",
			VerificationURL: out.VerificationURL,
			UserCode:        out.UserCode,
			AuthorizeURL:    out.AuthorizeURL,
			CallbackHint:    out.CallbackHint,
			ExpiresAtMs:     now + expires*1000,
			deviceCode:      out.DeviceCode,
			deviceKind:      req.PluginID,
			state:           out.State,
			redirectURI:     out.RedirectURI,
			intervalSec:     out.IntervalSec,
			region:          req.Region,
			baseURL:         firstNonEmpty(req.BaseURL, out.BaseURL),
			headers:         out.Headers,
			proxyURL:        req.ProxyURL,
			name:            req.Name,
			strategyKind:    out.Kind,
			strategyData:    out.Data,
		}
		if sess.codeVerifier == "" {
			sess.codeVerifier = dataString(out.Data, "codeVerifier")
		}
		if v := dataString(out.Data, "deviceKind"); v != "" {
			sess.deviceKind = v
		}
		if v := dataString(out.Data, "deviceID"); v != "" {
			sess.deviceID = v
		}
		if v := dataString(out.Data, "region"); v != "" {
			sess.region = v
			sess.settings = map[string]any{"region": v}
		}
		if v := dataString(out.Data, "tokenURL"); v != "" {
			sess.tokenURL = v
		}
		if v := dataString(out.Data, "clientID"); v != "" {
			sess.clientID = v
		}
		if v := dataString(out.Data, "clientSecret"); v != "" {
			sess.clientSecret = v
		}
		if sess.CallbackHint == "" {
			switch out.Kind {
			case oauthKindDevice:
				// Kimi/MiniMax/Copilot device flows show a user code; CodeBuddy sets browser_confirm explicitly.
			case oauthKindLoopbackPost:
				sess.CallbackHint = "loopback_post"
			default:
				sess.CallbackHint = "paste_code"
			}
		}
		if out.Kind == oauthKindDevice {
			s.authFlows.put(sess)
			s.startBackgroundDevicePoller(sess.ID)
		} else {
			if sess.CallbackHint == "auto_loopback" || out.Kind == oauthKindLoopbackPost {
				s.authFlows.cancelPendingForRedirectURI(sess.redirectURI)
				if stop, ok := s.startLoopbackCallbackListener(sess, sess.redirectURI); ok {
					sess.cancelLoop = stop
				}
			}
			s.authFlows.put(sess)
		}
		writeJSON(w, http.StatusOK, snapshotAuthFlowSession(sess))

	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("unsupported flowType %q", req.FlowType))
	}
}

func apiKeyKindForPlugin(pluginID string) string {
	switch pluginID {
	case "claude":
		return "api_key"
	default:
		return "bearer"
	}
}

func (s *Server) handleGetAuthFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("flowId")
	sess, ok := s.authFlows.get(id)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "auth flow not found")
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleDeleteAuthFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("flowId")
	live := s.authFlows.getLive(id)
	if live != nil {
		live.finish("failed", "", "cancelled")
	}
	w.WriteHeader(http.StatusNoContent)
}

// pollDeviceAuthFlow performs at most one token poll per poll-interval window.
func (s *Server) startBackgroundDevicePoller(flowID string) {
	go func() {
		for {
			live := s.authFlows.getLive(flowID)
			if live == nil {
				return
			}
			live.mu.Lock()
			st := live.Status
			exp := live.ExpiresAtMs
			iv := maxInt(live.intervalSec, 3)
			if iv > 5 {
				iv = 5
			}
			live.mu.Unlock()
			if st != "pending" {
				return
			}
			if time.Now().UnixMilli() > exp {
				live.finish("failed", "", "授权已过期，请重新发起登录")
				return
			}
			s.pollDeviceAuthFlow(live)
			live.mu.Lock()
			kind := live.deviceKind
			live.mu.Unlock()
			sleepSec := iv
			if kind == "codebuddy" {
				sleepSec = 3
			}
			time.Sleep(time.Duration(sleepSec) * time.Second)
		}
	}()
}

func (s *Server) pollDeviceAuthFlow(sess *AuthFlowSession) {
	live := s.authFlows.getLive(sess.ID)
	if live == nil {
		return
	}
	live.mu.Lock()
	if live.Status != "pending" || live.deviceCode == "" {
		live.mu.Unlock()
		return
	}
	strat, ok := oauthStrategyFor(live.PluginID)
	if !ok || strat.poll == nil {
		live.mu.Unlock()
		return
	}
	nowMs := time.Now().UnixMilli()
	intervalMs := int64(3) * 1000
	if live.deviceKind != "codebuddy" {
		intervalMs = int64(maxInt(live.intervalSec, 5)) * 1000
	}
	if live.lastPollMs != 0 && nowMs-live.lastPollMs < intervalMs {
		live.mu.Unlock()
		return
	}
	live.lastPollMs = nowMs
	snap := &AuthFlowSession{
		PluginID:     live.PluginID,
		Protocol:     live.Protocol,
		deviceKind:   live.deviceKind,
		deviceCode:   live.deviceCode,
		deviceID:     live.deviceID,
		region:       live.region,
		baseURL:      live.baseURL,
		proxyURL:     live.proxyURL,
		codeVerifier: live.codeVerifier,
		headers:      live.headers,
		strategyKind: live.strategyKind,
		strategyData: live.strategyData,
	}
	live.mu.Unlock()

	res, err := strat.poll(context.Background(), snap)
	if err != nil || res == nil {
		return
	}
	live.mu.Lock()
	if res.SlowDown && live.Status == "pending" {
		live.intervalSec = minInt(live.intervalSec+5, 30)
	}
	if res.ErrMsg != "" {
		live.mu.Unlock()
		live.finish("failed", "", res.ErrMsg)
		return
	}
	if res.Credential == nil || res.Pending || live.Status != "pending" {
		live.mu.Unlock()
		return
	}
	live.Status = "completing"
	live.mu.Unlock()

	connID := s.applyOAuthCredential(live, res.Credential)

	live.mu.Lock()
	cancelled := live.Status != "completing"
	live.mu.Unlock()
	if cancelled {
		if connID != "" {
			s.engine.Store.Delete(connID)
			_ = s.engine.Store.Save()
		}
		return
	}
	live.finish("completed", connID, "")
}

func (s *Server) handleSubmitAuthFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("flowId")
	sess := s.authFlows.getLive(id)
	if sess == nil {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "auth flow not found")
		return
	}
	var payload struct {
		Code         string         `json:"code"`
		CallbackURL  string         `json:"callbackUrl"`
		APIKey       string         `json:"apiKey"`
		AccessToken  string         `json:"accessToken"`
		RefreshToken string         `json:"refreshToken"`
		Context      map[string]any `json:"context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	// OAuth authorization code submission (paste code or full callback URL as fallback).
	codeInput := strings.TrimSpace(payload.Code)
	if codeInput == "" {
		codeInput = strings.TrimSpace(payload.CallbackURL)
	}
	if sess.FlowType == "oauth_pkce" && codeInput != "" {
		s.completeOAuthCode(r.Context(), sess, codeInput, w)
		return
	}

	tokenVal := payload.APIKey
	if tokenVal == "" {
		tokenVal = payload.AccessToken
	}
	if tokenVal == "" && payload.RefreshToken == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "请填写凭证或授权码")
		return
	}
	ctxMap := payload.Context
	if ctxMap == nil {
		ctxMap = map[string]any{}
	}
	if payload.RefreshToken != "" {
		ctxMap["refreshToken"] = payload.RefreshToken
	}
	ctxMap["authKind"] = apiKeyKindForPlugin(sess.PluginID)
	conn := s.createConnectionFromToken(sess.PluginID, sess.Protocol, sess.name, sess.baseURL, sess.proxyURL, tokenVal, nil, ctxMap)
	if sess.PluginID == "claude" && ctxMap["refreshToken"] != nil {
		s.promoteClaudeOAuthCred(conn.ID)
	}
	go s.discoverModelsAsync(conn.ID)
	sess.finish("completed", conn.ID, "")
	writeJSON(w, http.StatusOK, snapshotAuthFlowSession(sess))
}

// completeOAuthCode exchanges a raw code or pasted callback URL for OAuth tokens and creates the connection.
func (s *Server) completeOAuthCode(ctx context.Context, sess *AuthFlowSession, codeOrURL string, w http.ResponseWriter) {
	rawCode := strings.TrimSpace(codeOrURL)
	var queryState string
	if strings.Contains(rawCode, "://") || strings.HasPrefix(rawCode, "/") {
		if u, err := url.Parse(rawCode); err == nil {
			q := u.Query()
			queryState = q.Get("state")
			if c := q.Get("code"); c != "" {
				rawCode = c
			} else if sess.strategyKind == oauthKindLoopbackPost || sess.PluginID == "zed" || q.Get("access_token") != "" {
				rawCode = ""
			} else {
				msg := firstNonEmpty(q.Get("error_description"), q.Get("error"), "未知错误")
				writeJSONError(w, http.StatusBadGateway, "oauth_error", "授权回调未包含 code："+msg)
				return
			}
		}
	} else if strings.Contains(rawCode, "code=") {
		if vals, err := url.ParseQuery(strings.TrimPrefix(rawCode, "?")); err == nil && vals.Get("code") != "" {
			rawCode = vals.Get("code")
			queryState = vals.Get("state")
		}
	}
	if strings.Contains(rawCode, "#") && queryState == "" {
		parts := strings.SplitN(rawCode, "#", 2)
		rawCode = parts[0]
		queryState = parts[1]
	}
	if sess.strategyKind != oauthKindLoopbackPost && sess.state != "" && queryState != sess.state {
		writeJSONError(w, http.StatusBadGateway, "oauth_error", "授权状态（state）不匹配或缺失，请使用最新打开的授权页重试")
		return
	}
	s.completeOAuthCodeWithStrategy(ctx, sess, oauthExchangeInput{
		Code:        rawCode,
		CallbackURL: strings.TrimSpace(codeOrURL),
	}, w)
}

// startLoopbackCallbackListener binds a temporary local HTTP server on 127.0.0.1 / localhost
// matching the redirect_uri so OAuth redirects complete automatically without copy-pasting.
func (s *Server) startLoopbackCallbackListener(sess *AuthFlowSession, redirectURI string) (context.CancelFunc, bool) {
	u, err := url.Parse(redirectURI)
	if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
		return nil, false
	}
	addr := u.Host
	if !strings.Contains(addr, ":") {
		addr += ":80"
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return nil, false
		}
	}
	deadline := time.Now().Add(15 * time.Minute)
	if sess.ExpiresAtMs > 0 {
		deadline = time.UnixMilli(sess.ExpiresAtMs)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			_ = ln.Close()
		})
	}
	mux := http.NewServeMux()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	mux.HandleFunc(u.Path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errCode := q.Get("error"); errCode != "" {
			sess.finish("failed", "", "授权被拒绝："+errCode)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(callbackResultHTML(false, "授权已取消", "你可以关闭此页面，回到 Polywire 重试。")))
			return
		}
		if sess.state != "" && sess.strategyKind != oauthKindLoopbackPost && q.Get("state") != sess.state {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(callbackResultHTML(false, "授权校验失败", "回调 state 缺失或不匹配，请回到 Polywire 重新发起登录。")))
			return
		}
		rawBody := ""
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
			rawBody = string(b)
		}
		rec := newDiscardStatusRecorder()
		s.completeOAuthCodeWithStrategy(r.Context(), sess, oauthExchangeInput{
			Code:        q.Get("code"),
			CallbackURL: r.URL.String(),
			RawBody:     rawBody,
		}, rec)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if rec.status >= 200 && rec.status < 300 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(callbackResultHTML(true, "登录成功", "Polywire 已完成授权，此页面可以关闭。")))
		} else {
			w.WriteHeader(rec.status)
			_, _ = w.Write([]byte(callbackResultHTML(false, "授权未完成", "请回到 Polywire 窗口查看错误详情或重试。")))
		}
	})
	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		if ctx.Err() == context.DeadlineExceeded {
			sess.finish("failed", "", "授权已过期，请重新发起登录")
		}
		_ = ln.Close()
		shCtx, c := context.WithTimeout(context.Background(), 2*time.Second)
		defer c()
		_ = srv.Shutdown(shCtx)
	}()
	return stop, true
}

type statusRecorder struct {
	header      http.Header
	status      int
	wroteHeader bool
}

func newDiscardStatusRecorder() *statusRecorder {
	return &statusRecorder{header: make(http.Header), status: http.StatusOK}
}

func (r *statusRecorder) Header() http.Header { return r.header }

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
	}
	return len(p), nil
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
}

func callbackResultHTML(ok bool, title, msg string) string {
	color := "#248a3d"
	if !ok {
		color = "#d70015"
	}
	return fmt.Sprintf(`<!doctype html><html><meta charset="utf-8"><title>%s</title><body style="font-family:-apple-system,system-ui,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;background:#f5f5f7"><div style="text-align:center;background:#fff;padding:40px 48px;border-radius:14px;box-shadow:0 4px 24px rgba(0,0,0,0.06)"><div style="font-size:36px;color:%s;margin-bottom:12px">%s</div><h2 style="margin:0 0 8px;font-weight:600">%s</h2><p style="margin:0;color:#666;font-size:14px">%s</p></div></body></html>`,
		title, color, map[bool]string{true: "✓", false: "✕"}[ok], title, msg)
}

func (s *Server) createConnectionFromToken(
	pluginID, protocol, name, baseURL, proxyURL, token string,
	headers map[string]string,
	credCtx map[string]any,
) store.ProviderConnection {
	now := time.Now().UnixMilli()
	var fallbackModels []store.ModelMapping
	if plug, ok := s.engine.Bus.ByProtocol(protocol); ok && plug.Catalog() != nil {
		fallbackModels = plug.Catalog().FallbackModels()
	}
	authMode := store.AuthModeBearer
	headerName := ""
	if httpx.MapString(credCtx, "authKind") == "api_key" && pluginID == "claude" {
		authMode = store.AuthModeHeader
		headerName = "x-api-key"
	}
	var meta map[string]any
	if tokenURL := httpx.MapString(credCtx, "tokenUrl"); tokenURL != "" {
		meta = map[string]any{"settings": map[string]any{"tokenUrl": tokenURL}}
	}
	if region := httpx.MapString(credCtx, "region"); region != "" {
		if meta == nil {
			meta = map[string]any{"settings": map[string]any{}}
		}
		if settings, ok := meta["settings"].(map[string]any); ok {
			settings["region"] = region
		}
	}
	conn := store.ProviderConnection{
		Metadata:  meta,
		ID:        "conn_" + randomHex(6),
		Name:      name,
		Protocol:  protocol,
		PluginID:  pluginID,
		BaseURL:   baseURL,
		ProxyURL:  proxyURL,
		Enabled:   true,
		Priority:  10,
		Weight:    1,
		Headers:   headers,
		Models:    fallbackModels,
		CreatedAt: now,
		UpdatedAt: now,
		Credentials: []store.ApiCredential{
			{
				ID:         "cred_" + randomHex(4),
				Label:      "default",
				AuthMode:   authMode,
				HeaderName: headerName,
				Value:      token,
				Enabled:    true,
				Status:     store.StatusReady,
				CreatedAt:  now,
				Context:    credCtx,
			},
		},
	}
	s.engine.Store.Upsert(conn)
	_ = s.engine.Store.Save()
	return conn
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
