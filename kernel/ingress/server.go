package ingress

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/observability"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/resilience"
	"github.com/meimingqi222/polywire/kernel/routing"
	"github.com/meimingqi222/polywire/kernel/security"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/kernel/update"
	"github.com/meimingqi222/polywire/proto/pipeline/replay"
	"github.com/meimingqi222/polywire/proto/wire"
)

// ServerConfig configures the Polywire HTTP gateway and streamlined Control Plane.
type ServerConfig struct {
	DataDir        string `json:"-"`
	Version        string
	Mode           string // "server" | "desktop"
	APIKey         string
	AdminKey       string
	Supervisor     *pluginbus.ProcessSupervisor
	Stats          *store.StatsStore
	LogHub         *observability.LogHub
	Security       *security.Manager
	RoutingGroups  *store.RoutingGroupStore
	StaticHandler  http.Handler // Optional go:embed SPA handler for `/`
	GatewayControl GatewayControl
	UpdateChecker  *update.Checker
	// UpdateAvailableTrigger is notified non-blockingly when a desktop-mode
	// manual update check finds a newer release.
	UpdateAvailableTrigger chan<- struct{}
}

// Server exposes both the multi-protocol LLM Data Plane and the streamlined `/api/v1/*` Control Plane.
type Server struct {
	cfg       ServerConfig
	engine    *dispatch.Engine
	security  *security.Manager
	authFlows *authFlowManager
	mux       *http.ServeMux
	startedAt time.Time
}

func NewServer(engine *dispatch.Engine, cfg ServerConfig) *Server {
	if cfg.Mode == "" {
		cfg.Mode = "server"
	}
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}
	sec := cfg.Security
	if sec == nil {
		sec = security.NewManager(security.Config{
			Mode:         cfg.Mode,
			MasterAPIKey: cfg.APIKey,
			AdminKey:     cfg.AdminKey,
		})
	}
	if cfg.RoutingGroups != nil && engine.RoutingGroups == nil {
		engine.RoutingGroups = cfg.RoutingGroups
	}
	if cfg.DataDir == "" {
		if st := engine.Store; st != nil {
			cfg.DataDir = st.DataDir()
		}
	}
	s := &Server{
		cfg:       cfg,
		engine:    engine,
		security:  sec,
		authFlows: newAuthFlowManager(),
		mux:       http.NewServeMux(),
		startedAt: time.Now(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("OK"))
	})

	// Data Plane: Multi-protocol LLM endpoints
	s.mux.HandleFunc("POST /v1/chat/completions", s.guardInference(s.handleInference("chat")))
	s.mux.HandleFunc("POST /chat/completions", s.guardInference(s.handleInference("chat")))
	s.mux.HandleFunc("POST /v1/messages", s.guardInference(s.handleInference("messages")))
	s.mux.HandleFunc("POST /v1/messages/count_tokens", s.guardInference(s.handleCountTokens))
	s.mux.HandleFunc("GET /v1/responses", s.guardInference(s.handleResponsesWS))
	s.mux.HandleFunc("GET /responses", s.guardInference(s.handleResponsesWS))
	s.mux.HandleFunc("POST /v1/responses", s.guardInference(s.handleInference("responses")))
	s.mux.HandleFunc("POST /responses", s.guardInference(s.handleInference("responses")))
	s.mux.HandleFunc("POST /v1/embeddings", s.guardInference(s.handleInference("embeddings")))
	s.mux.HandleFunc("POST /embeddings", s.guardInference(s.handleInference("embeddings")))
	s.mux.HandleFunc("POST /v1beta/models/", s.guardInference(s.handleGemini))
	s.mux.HandleFunc("GET /v1/models", s.guardInference(s.handleListModels))
	s.mux.HandleFunc("GET /models", s.guardInference(s.handleListModels))
	// WorkBuddy CLI (CODEBUDDY_BASE_URL) appends /v2 before its model endpoints.
	s.mux.HandleFunc("POST /v2/chat/completions", s.guardInference(s.handleInference("chat")))
	s.mux.HandleFunc("POST /v2/messages", s.guardInference(s.handleInference("messages")))
	s.mux.HandleFunc("POST /v2/messages/count_tokens", s.guardInference(s.handleCountTokens))
	s.mux.HandleFunc("POST /v2/responses", s.guardInference(s.handleInference("responses")))
	s.mux.HandleFunc("GET /v2/models", s.guardInference(s.handleListModels))

	// Control Plane (`/api/v1/*`)
	s.mux.HandleFunc("GET /api/v1/meta", s.guardAdmin(s.handleMeta))
	s.mux.HandleFunc("GET /api/v1/plugins", s.guardAdmin(s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugins/status", s.guardAdmin(s.handlePluginsStatus))
	s.mux.HandleFunc("POST /api/v1/plugins/reload", s.guardAdmin(s.handleReloadPlugins))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/actions/{action}", s.guardAdmin(s.handlePluginAction))

	// Connections CRUD & operations
	s.mux.HandleFunc("GET /api/v1/connections", s.guardAdmin(s.handleListConnections))
	s.mux.HandleFunc("POST /api/v1/connections", s.guardAdmin(s.handleUpsertConnection))
	s.mux.HandleFunc("GET /api/v1/connections/{id}", s.guardAdmin(s.handleGetConnection))
	s.mux.HandleFunc("PATCH /api/v1/connections/{id}", s.guardAdmin(s.handlePatchConnection))
	s.mux.HandleFunc("DELETE /api/v1/connections/{id}", s.guardAdmin(s.handleDeleteConnection))
	s.mux.HandleFunc("PATCH /api/v1/connections/{id}/credentials/{credId}", s.guardAdmin(s.handlePatchCredential))
	s.mux.HandleFunc("PATCH /api/v1/connections/{id}/credentials/{credId}/account", s.guardAdmin(s.handleUpdateCredentialAccount))
	s.mux.HandleFunc("POST /api/v1/connections/{id}/discover-models", s.guardAdmin(s.handleDiscoverModels))
	s.mux.HandleFunc("POST /api/v1/connections/{id}/refresh-quota", s.guardAdmin(s.handleRefreshQuota))
	s.mux.HandleFunc("POST /api/v1/connections/{id}/test", s.guardAdmin(s.handleTestConnection))

	// Unified Auth Flows
	s.mux.HandleFunc("POST /api/v1/auth-flows/start", s.guardAdmin(s.handleStartAuthFlow))
	s.mux.HandleFunc("GET /api/v1/auth-flows/{flowId}", s.guardAdmin(s.handleGetAuthFlow))
	s.mux.HandleFunc("POST /api/v1/auth-flows/{flowId}/submit", s.guardAdmin(s.handleSubmitAuthFlow))
	s.mux.HandleFunc("DELETE /api/v1/auth-flows/{flowId}", s.guardAdmin(s.handleDeleteAuthFlow))

	// Local account auto-import & Agent quick setup
	s.mux.HandleFunc("GET /api/v1/local-accounts", s.guardAdmin(s.handleLocalAccounts))
	s.mux.HandleFunc("POST /api/v1/local-accounts/import", s.guardAdmin(s.handleImportAccount))
	s.mux.HandleFunc("POST /api/v1/open-external", s.guardAdmin(s.handleOpenExternal))
	s.mux.HandleFunc("GET /api/v1/client-snippets", s.guardAdmin(s.handleAgentSnippets))
	s.mux.HandleFunc("POST /api/v1/client-setup/apply", s.guardAdmin(s.handleApplyAgent))
	s.mux.HandleFunc("POST /api/v1/client-setup/api-key", s.guardAdmin(s.handleEnsureLocalAPIKey))
	s.mux.HandleFunc("GET /api/v1/client-setup/status", s.guardAdmin(s.handleAgentStatus))

	// Routing Groups
	s.mux.HandleFunc("GET /api/v1/routing-groups", s.guardAdmin(s.handleListRoutingGroups))
	s.mux.HandleFunc("POST /api/v1/routing-groups", s.guardAdmin(s.handleUpsertRoutingGroup))
	s.mux.HandleFunc("DELETE /api/v1/routing-groups/{id}", s.guardAdmin(s.handleDeleteRoutingGroup))

	// Observability: Stats & Live Request Logs (JSON + SSE)
	s.mux.HandleFunc("GET /api/v1/stats/overview", s.guardAdmin(s.handleStatsOverview))
	s.mux.HandleFunc("GET /api/v1/stats/timeseries", s.guardAdmin(s.handleStatsTimeseries))
	s.mux.HandleFunc("GET /api/v1/stats/models", s.guardAdmin(s.handleStatsModels))
	s.mux.HandleFunc("GET /api/v1/stats/speed", s.guardAdmin(s.handleStatsSpeed))
	s.mux.HandleFunc("GET /api/v1/logs/requests", s.guardAdmin(s.handleRequestLogs))

	// Request-log capture & retention settings
	s.mux.HandleFunc("GET /api/v1/settings/logging", s.guardAdmin(s.handleGetLogConfig))
	s.mux.HandleFunc("PATCH /api/v1/settings/logging", s.guardAdmin(s.handlePatchLogConfig))

	// Self-update check
	s.mux.HandleFunc("GET /api/v1/update/check", s.guardAdmin(s.handleUpdateCheck))

	// Gateway bind host + API key control
	s.mux.HandleFunc("GET /api/v1/gateway/auth", s.guardAdmin(s.handleGatewayAuth))
	s.mux.HandleFunc("POST /api/v1/gateway/api-key", s.guardAdmin(s.handleSetGatewayAPIKey))
	s.mux.HandleFunc("DELETE /api/v1/gateway/api-key", s.guardAdmin(s.handleClearGatewayAPIKey))
	s.mux.HandleFunc("PATCH /api/v1/gateway/network", s.guardAdmin(s.handleSetGatewayLAN))

	// Routing cache affinity + multi-account strategy
	s.mux.HandleFunc("GET /api/v1/config/routing", s.guardAdmin(s.handleGetRoutingConfig))
	s.mux.HandleFunc("PATCH /api/v1/config/routing", s.guardAdmin(s.handlePatchRoutingConfig))

	// Resilience / Concurrency Config
	s.mux.HandleFunc("GET /api/v1/config/concurrency", s.guardAdmin(s.handleGetConcurrency))
	s.mux.HandleFunc("PATCH /api/v1/config/concurrency", s.guardAdmin(s.handlePatchConcurrency))

	// Users & RBAC
	s.mux.HandleFunc("GET /api/v1/users", s.guardAdmin(s.handleListUsers))
	s.mux.HandleFunc("POST /api/v1/users", s.guardAdmin(s.handleCreateUser))
	s.mux.HandleFunc("DELETE /api/v1/users/{id}", s.guardAdmin(s.handleDeleteUser))

	// copilot-api v2 migration helper
	s.mux.HandleFunc("POST /api/v1/migrate/copilot-api", s.guardAdmin(s.handleMigrateCopilotAPI))

	if s.cfg.StaticHandler != nil {
		s.mux.Handle("/", s.cfg.StaticHandler)
	}
}

func (s *Server) guardInference(next func(http.ResponseWriter, *http.Request, security.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, reason := s.security.CheckClientGuard(r); !ok {
			writeJSONError(w, http.StatusForbidden, "permission_error", reason)
			return
		}
		p, ok := s.security.AuthenticateInference(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "authentication_error", "invalid api key")
			return
		}
		next(w, r, p)
	}
}

func (s *Server) guardAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.security.AuthenticateAdmin(r); !ok {
			writeJSONError(w, http.StatusUnauthorized, "authentication_error", "admin authorization required")
			return
		}
		next(w, r)
	}
}

const (
	maxInferenceBodyBytes   = 32 * 1024 * 1024
	maxCountTokensBodyBytes = 8 * 1024 * 1024
)

func readBodyWithLimit(r io.Reader, maxBytes int64) ([]byte, bool, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, true, nil
	}
	return raw, false, nil
}

// sanitizeForwardedHeaders strips gateway auth credentials, cookies, reverse-proxy headers,
// and hop-by-hop headers before handing request headers to builtin or external UDS plugins.
func sanitizeForwardedHeaders(h http.Header) http.Header {
	if len(h) == 0 {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vals := range h {
		switch strings.ToLower(k) {
		case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key",
			"cookie", "set-cookie", "host", "forwarded",
			"x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "x-forwarded-port",
			"connection", "keep-alive", "te", "trailers", "transfer-encoding", "upgrade", "content-length":
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

func (s *Server) handleInference(endpoint string) func(http.ResponseWriter, *http.Request, security.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p security.Principal) {
		raw, tooLarge, err := readBodyWithLimit(r.Body, maxInferenceBodyBytes)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
			return
		}
		if tooLarge {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body exceeds 32MB limit")
			return
		}
		var meta struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "invalid json payload")
			return
		}
		s.dispatchAndWrite(w, r, &dispatch.Request{
			SourceEndpoint:   endpoint,
			Model:            meta.Model,
			Stream:           meta.Stream,
			RawBody:          raw,
			ForwardedHeaders: sanitizeForwardedHeaders(r.Header),
			UserID:           p.UserID,
		})
	}
}

func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request, _ security.Principal) {
	raw, tooLarge, err := readBodyWithLimit(r.Body, maxCountTokensBodyBytes)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}
	if tooLarge {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body exceeds 8MB limit")
		return
	}
	// Lightweight deterministic character-based token estimate (~4 UTF-8 bytes per token) for offline counting
	est := len(raw) / 4
	if est < 1 {
		est = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{"input_tokens": est})
}

func (s *Server) handleGemini(w http.ResponseWriter, r *http.Request, p security.Principal) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	colon := strings.LastIndex(rest, ":")
	if colon <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "expected /v1beta/models/<model>:<action>")
		return
	}
	model := rest[:colon]
	action := rest[colon+1:]
	if action != "generateContent" && action != "streamGenerateContent" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("unsupported Gemini action %q (expected generateContent or streamGenerateContent)", action))
		return
	}
	stream := action == "streamGenerateContent"
	raw, tooLarge, err := readBodyWithLimit(r.Body, maxInferenceBodyBytes)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}
	if tooLarge {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body exceeds 32MB limit")
		return
	}
	s.dispatchAndWrite(w, r, &dispatch.Request{
		SourceEndpoint:   "gemini",
		Model:            model,
		Stream:           stream,
		RawBody:          raw,
		ForwardedHeaders: sanitizeForwardedHeaders(r.Header),
		UserID:           p.UserID,
	})
}

func inferenceError(err error) (int, map[string]any) {
	var noRoute *dispatch.NoRouteError
	var up *pluginbus.UpstreamError
	status, kind := http.StatusBadGateway, "upstream_error"
	switch {
	case errors.Is(err, replay.ErrPreviousResponseNotFound):
		return 400, map[string]any{"type": "invalid_request_error", "code": "previous_response_not_found", "param": "previous_response_id", "message": "Previous response not found. Resend the full input without previous_response_id."}
	case errors.Is(err, resilience.ErrQueueFull), errors.Is(err, resilience.ErrQueueTimeout):
		status, kind = 429, "rate_limit_error"
	case errors.As(err, &noRoute):
		if noRoute.StatusCode != 0 {
			status = noRoute.StatusCode
			kind = noRoute.ErrorKind
			if kind == "" {
				kind = "upstream_error"
			}
		} else {
			status, kind = 404, "not_found_error"
		}
	case wire.IsPayloadUnsupported(err):
		status, kind = 400, "invalid_request_error"
	case errors.As(err, &up):
		var envelope struct{ Error map[string]any }
		if json.Unmarshal([]byte(up.Body), &envelope) == nil && envelope.Error != nil {
			return up.StatusCode, envelope.Error
		}
		status = up.StatusCode
		if status == http.StatusTooManyRequests {
			kind = "rate_limit_error"
		}
		if summary := dispatch.SummarizeUpstreamErrorBody(up.Body); summary != "" {
			return status, map[string]any{"type": kind, "message": summary}
		}
	}
	detail := map[string]any{"type": kind, "message": err.Error()}
	if noRoute != nil && noRoute.ErrorKind == "rate_limit_error" {
		detail["code"] = "upstream_rate_limited"
	}
	return status, detail
}

func (s *Server) dispatchAndWrite(w http.ResponseWriter, r *http.Request, req *dispatch.Request) {
	s.applyLogCapture(req)
	res, err := s.engine.Dispatch(r.Context(), req)
	if err != nil {
		var upErr *pluginbus.UpstreamError
		if errors.As(err, &upErr) {
			if upErr.RetryAfterMs > 0 {
				w.Header().Set("Retry-After", strconv.FormatInt((upErr.RetryAfterMs+999)/1000, 10))
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upErr.StatusCode)
			_, _ = w.Write([]byte(upErr.Body))
			return
		}
		var noRoute *dispatch.NoRouteError
		if errors.As(err, &noRoute) && noRoute.RetryAfterMs > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt((noRoute.RetryAfterMs+999)/1000, 10))
		}
		status, detail := inferenceError(err)
		writeJSON(w, status, map[string]any{"error": detail})
		return
	}
	defer res.Close()

	if !res.Stream {
		w.Header().Set("Content-Type", res.ContentType)
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(res.Body)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(res.StatusCode)
	flusher, _ := w.(http.Flusher)
	_ = res.StreamWrite(w, flusher)
}

func (s *Server) handleListModels(w http.ResponseWriter, _ *http.Request, _ security.Principal) {
	seen := make(map[string]bool)
	var models []map[string]any
	// Expose enabled routing group virtual aliases first
	if s.engine.RoutingGroups != nil {
		for _, g := range s.engine.RoutingGroups.List() {
			if !g.Enabled || g.Alias == "" || seen[g.Alias] {
				continue
			}
			seen[g.Alias] = true
			models = append(models, map[string]any{
				"id":       g.Alias,
				"object":   "model",
				"owned_by": "polywire-group",
			})
		}
	}
	for _, conn := range s.engine.Store.List() {
		if !conn.Enabled {
			continue
		}
		for _, m := range conn.Models {
			if !m.Enabled || m.Hidden {
				continue
			}
			id := m.PublicID
			if conn.ModelPrefix != "" {
				id = strings.TrimSuffix(conn.ModelPrefix, "/") + "/" + id
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			models = append(models, map[string]any{
				"id":       id,
				"object":   "model",
				"owned_by": m.Vendor,
			})
		}
	}
	if models == nil {
		models = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": models})
}

func (s *Server) handleMeta(w http.ResponseWriter, _ *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	resp := map[string]any{
		"name":        "Polywire",
		"version":     s.cfg.Version,
		"mode":        s.cfg.Mode,
		"uptimeSec":   int64(time.Since(s.startedAt).Seconds()),
		"goVersion":   runtime.Version(),
		"goroutines":  runtime.NumGoroutine(),
		"heapAllocMB": float64(ms.HeapAlloc) / (1024 * 1024),
		"pluginCount": len(s.engine.Bus.Manifests()),
		"connections": len(s.engine.Store.List()),
	}
	if s.engine.Queue != nil {
		resp["concurrency"] = s.engine.Queue.Stats()
	}
	if s.cfg.Supervisor != nil {
		resp["externalPlugins"] = s.cfg.Supervisor.Status()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListPlugins(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"plugins": s.engine.Bus.Manifests()})
}

func (s *Server) handlePluginsStatus(w http.ResponseWriter, _ *http.Request) {
	var ext []pluginbus.SupervisedStatus
	if s.cfg.Supervisor != nil {
		ext = s.cfg.Supervisor.Status()
	}
	if ext == nil {
		ext = []pluginbus.SupervisedStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"external": ext})
}

func (s *Server) handleReloadPlugins(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Supervisor == nil {
		writeJSON(w, http.StatusOK, pluginbus.ReloadSummary{})
		return
	}
	summary, err := s.cfg.Supervisor.Reload(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "plugin_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handlePluginAction(w http.ResponseWriter, r *http.Request) {
	pluginID := r.PathValue("id")
	action := r.PathValue("action")
	plug, ok := s.engine.Bus.ByID(pluginID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "plugin not found")
		return
	}
	hooks := plug.Hooks()
	if hooks == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "plugin exposes no custom actions")
		return
	}
	var body struct {
		ConnectionID string          `json:"connectionId"`
		Params       json.RawMessage `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var conn store.ProviderConnection
	if body.ConnectionID != "" {
		if c, found := s.engine.Store.Get(body.ConnectionID); found {
			conn = *c
		}
	}
	out, err := hooks.ExecuteAction(r.Context(), conn, action, body.Params)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "plugin_error", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(out) == 0 {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_, _ = w.Write(out)
}

func (s *Server) handleListConnections(w http.ResponseWriter, _ *http.Request) {
	raw := s.engine.Store.List()
	public := make([]store.ProviderConnection, 0, len(raw))
	for _, c := range raw {
		cp := c
		cp.Credentials = append([]store.ApiCredential(nil), c.Credentials...)
		for j := range cp.Credentials {
			if cp.Credentials[j].Account == nil {
				cp.Credentials[j].Account = store.DeriveAccountInfo(cp.Credentials[j])
			}
		}
		public = append(public, store.RedactForPublic(cp))
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": public})
}

func (s *Server) handleGetConnection(w http.ResponseWriter, r *http.Request) {
	c, ok := s.engine.Store.Get(r.PathValue("id"))
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	cp := *c
	cp.Credentials = append([]store.ApiCredential(nil), c.Credentials...)
	for j := range cp.Credentials {
		if cp.Credentials[j].Account == nil {
			cp.Credentials[j].Account = store.DeriveAccountInfo(cp.Credentials[j])
		}
	}
	writeJSON(w, http.StatusOK, store.RedactForPublic(cp))
}

func rollbackConnectionSave(cs *store.ConnectionStore, prior *store.ProviderConnection, id string) {
	if prior != nil {
		cs.Upsert(*prior)
	} else {
		cs.Delete(id)
	}
}

func (s *Server) handleUpsertConnection(w http.ResponseWriter, r *http.Request) {
	var conn store.ProviderConnection
	if err := json.NewDecoder(r.Body).Decode(&conn); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if conn.ID == "" {
		conn.ID = "conn_" + randomHex(6)
	}
	if conn.Protocol == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "protocol is required")
		return
	}
	var prior *store.ProviderConnection
	if existing, ok := s.engine.Store.Get(conn.ID); ok {
		prior = existing
	}
	s.engine.Store.Upsert(conn)
	if err := s.engine.Store.Save(); err != nil {
		rollbackConnectionSave(s.engine.Store, prior, conn.ID)
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, store.RedactForPublic(conn))
}

func (s *Server) handlePatchConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, ok := s.engine.Store.Get(id)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	original, _ := s.engine.Store.Get(id)
	var patch struct {
		Name        *string              `json:"name"`
		BaseURL     *string              `json:"baseUrl"`
		ProxyURL    *string              `json:"proxyUrl"`
		ModelPrefix *string              `json:"modelPrefix"`
		Enabled     *bool                `json:"enabled"`
		Priority    *int                 `json:"priority"`
		Weight      *int                 `json:"weight"`
		Headers     map[string]string    `json:"headers"`
		Models      []store.ModelMapping `json:"models"`
		Metadata    map[string]any       `json:"metadata"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if patch.Name != nil {
		existing.Name = *patch.Name
	}
	if patch.BaseURL != nil {
		existing.BaseURL = *patch.BaseURL
	}
	if patch.ProxyURL != nil {
		existing.ProxyURL = *patch.ProxyURL
	}
	if patch.ModelPrefix != nil {
		existing.ModelPrefix = *patch.ModelPrefix
	}
	if patch.Enabled != nil {
		existing.Enabled = *patch.Enabled
	}
	if patch.Priority != nil {
		existing.Priority = *patch.Priority
	}
	if patch.Weight != nil && *patch.Weight > 0 {
		existing.Weight = *patch.Weight
	}
	if patch.Headers != nil {
		existing.Headers = patch.Headers
	}
	if patch.Models != nil {
		existing.Models = patch.Models
	}
	if patch.Metadata != nil {
		if existing.Metadata == nil {
			existing.Metadata = make(map[string]any)
		}
		for k, v := range patch.Metadata {
			if v == nil || v == "" {
				delete(existing.Metadata, k)
			} else {
				existing.Metadata[k] = v
			}
		}
	}
	s.engine.Store.Upsert(*existing)
	if err := s.engine.Store.Save(); err != nil {
		rollbackConnectionSave(s.engine.Store, original, id)
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, store.RedactForPublic(*existing))
}

func (s *Server) handlePatchCredential(w http.ResponseWriter, r *http.Request) {
	var patch struct {
		Priority *int `json:"priority"`
		Weight   *int `json:"weight"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid json")
		return
	}
	if patch.Priority == nil && patch.Weight == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "priority or weight is required")
		return
	}
	if patch.Weight != nil && *patch.Weight <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "weight must be positive")
		return
	}
	connID := r.PathValue("id")
	originalConn, _ := s.engine.Store.Get(connID)
	cred, ok := s.engine.Store.UpdateCredentialScheduling(connID, r.PathValue("credId"), patch.Priority, patch.Weight)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found", "credential not found")
		return
	}
	if err := s.engine.Store.Save(); err != nil {
		rollbackConnectionSave(s.engine.Store, originalConn, connID)
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	if cred.Value != "" {
		cred.Value = "***"
	}
	cred.Context = nil
	writeJSON(w, http.StatusOK, cred)
}

func (s *Server) handleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	original, ok := s.engine.Store.Get(id)
	if !ok || !s.engine.Store.Delete(id) {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	if err := s.engine.Store.Save(); err != nil {
		rollbackConnectionSave(s.engine.Store, original, id)
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, ok := s.engine.Store.Get(id)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug.Catalog() == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "plugin does not support model discovery")
		return
	}
	var cred store.ApiCredential
	if len(conn.Credentials) > 0 {
		cred = conn.Credentials[0]
	}
	models, err := plug.Catalog().DiscoverModels(r.Context(), *conn, cred)
	if err != nil {
		s.engine.Store.UpdateConnectionModels(id, nil, err.Error())
		writeJSONError(w, http.StatusBadGateway, "discovery_error", err.Error())
		return
	}
	s.engine.Store.UpdateConnectionModels(id, models, "")
	_ = s.engine.Store.Save()
	writeJSON(w, http.StatusOK, map[string]any{"models": models, "count": len(models)})
}

func (s *Server) handleRefreshQuota(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, ok := s.engine.Store.Get(id)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug.Quota() == nil {
		writeJSON(w, http.StatusOK, map[string]any{"supported": false, "snapshots": []any{}})
		return
	}
	snapshots := make([]map[string]any, 0, len(conn.Credentials))
	acctCap := pluginbus.AccountOf(plug)
	for _, cred := range conn.Credentials {
		if !cred.Enabled {
			continue
		}
		var acct *store.AccountInfo
		if acctCap != nil {
			if live, aerr := acctCap.FetchAccount(r.Context(), *conn, cred); aerr == nil && live != nil {
				store.PreserveCustomAccountName(cred.Account, live)
				acct = live
			}
		}
		if acct == nil {
			acct = store.DeriveAccountInfo(cred)
			store.PreserveCustomAccountName(cred.Account, acct)
		}
		if acct != nil {
			acct.FetchedAt = time.Now().UnixMilli()
			s.engine.Store.UpdateCredentialAccount(conn.ID, cred.ID, acct)
		}
		snap, err := plug.Quota().FetchQuota(r.Context(), *conn, cred)
		if err != nil {
			snapshots = append(snapshots, map[string]any{"credentialId": cred.ID, "error": err.Error(), "account": acct})
			continue
		}
		if snap != nil {
			s.engine.Store.UpdateCredentialQuota(conn.ID, cred.ID, snap)
		}
		snapshots = append(snapshots, map[string]any{"credentialId": cred.ID, "quota": snap, "account": acct})
	}
	_ = s.engine.Store.Save()
	writeJSON(w, http.StatusOK, map[string]any{"supported": true, "snapshots": snapshots})
}

func (s *Server) handleTestConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, ok := s.engine.Store.Get(id)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug.Transport() == nil {
		writeJSONError(w, http.StatusBadRequest, "plugin_error", fmt.Sprintf("no plugin registered for protocol %q", conn.Protocol))
		return
	}
	var cred store.ApiCredential
	if len(conn.Credentials) > 0 {
		cred = conn.Credentials[0]
	}
	t0 := time.Now()
	// Attempt discovery if supported; otherwise report credential & plugin readiness
	if plug.Catalog() != nil {
		models, err := plug.Catalog().DiscoverModels(r.Context(), *conn, cred)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         false,
				"latencyMs":  time.Since(t0).Milliseconds(),
				"error":      err.Error(),
				"pluginId":   plug.Manifest().ID,
				"protocol":   conn.Protocol,
				"modelCount": len(conn.Models),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"latencyMs":  time.Since(t0).Milliseconds(),
			"pluginId":   plug.Manifest().ID,
			"protocol":   conn.Protocol,
			"modelCount": len(models),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"latencyMs": time.Since(t0).Milliseconds(),
		"pluginId":  plug.Manifest().ID,
		"protocol":  conn.Protocol,
	})
}

func (s *Server) handleListRoutingGroups(w http.ResponseWriter, _ *http.Request) {
	var groups []store.RoutingGroup
	if s.engine.RoutingGroups != nil {
		groups = s.engine.RoutingGroups.List()
	}
	if groups == nil {
		groups = []store.RoutingGroup{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleUpsertRoutingGroup(w http.ResponseWriter, r *http.Request) {
	if s.engine.RoutingGroups == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "routing groups not enabled")
		return
	}
	var g store.RoutingGroup
	if err := json.NewDecoder(r.Body).Decode(&g); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if g.ID == "" {
		g.ID = "grp_" + randomHex(6)
	}
	if g.Alias == "" || len(g.Models) == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "alias and models are required")
		return
	}
	var prior *store.RoutingGroup
	for _, existing := range s.engine.RoutingGroups.List() {
		if existing.ID == g.ID {
			cp := existing
			prior = &cp
			break
		}
	}
	s.engine.RoutingGroups.Upsert(g)
	if err := s.engine.RoutingGroups.Save(); err != nil {
		if prior != nil {
			s.engine.RoutingGroups.Upsert(*prior)
		} else {
			s.engine.RoutingGroups.Delete(g.ID)
		}
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) handleDeleteRoutingGroup(w http.ResponseWriter, r *http.Request) {
	if s.engine.RoutingGroups == nil {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "routing group not found")
		return
	}
	id := r.PathValue("id")
	var prior *store.RoutingGroup
	for _, existing := range s.engine.RoutingGroups.List() {
		if existing.ID == id {
			cp := existing
			prior = &cp
			break
		}
	}
	if prior == nil || !s.engine.RoutingGroups.Delete(id) {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "routing group not found")
		return
	}
	if err := s.engine.RoutingGroups.Save(); err != nil {
		s.engine.RoutingGroups.Upsert(*prior)
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseSinceMs(r *http.Request) int64 {
	if raw := r.URL.Query().Get("sinceMs"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return v
		}
	}
	if raw := r.URL.Query().Get("hours"); raw != "" {
		if h, err := strconv.ParseInt(raw, 10, 64); err == nil && h > 0 {
			return time.Now().Add(-time.Duration(h) * time.Hour).UnixMilli()
		}
	}
	return 0
}

func (s *Server) handleStatsOverview(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stats == nil {
		writeJSON(w, http.StatusOK, store.StatsOverview{})
		return
	}
	ov, err := s.cfg.Stats.Overview(r.Context(), parseSinceMs(r))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "stats_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStatsTimeseries(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stats == nil {
		writeJSON(w, http.StatusOK, map[string]any{"buckets": []any{}})
		return
	}
	bucketMs := int64(3600_000)
	if raw := r.URL.Query().Get("bucketMs"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			bucketMs = v
		}
	}
	buckets, err := s.cfg.Stats.Timeseries(r.Context(), parseSinceMs(r), bucketMs)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "stats_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"buckets": buckets})
}

func (s *Server) handleStatsModels(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stats == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
		return
	}
	models, err := s.cfg.Stats.ModelBreakdown(r.Context(), parseSinceMs(r))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "stats_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleStatsSpeed(w http.ResponseWriter, r *http.Request) {
	empty := store.SpeedStats{Buckets: []store.SpeedBucket{}, Groups: []store.SpeedGroupStats{}, SlowRequests: []store.SpeedRequestStats{}}
	if s.cfg.Stats == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	bucketMs := int64(3600_000)
	if raw := r.URL.Query().Get("bucketMs"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			bucketMs = v
		}
	}
	groupBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("groupBy")))
	switch groupBy {
	case "", "provider", "connection", "credential", "account", "model", "protocol":
	default:
		groupBy = "provider"
	}
	stats, err := s.cfg.Stats.SpeedAnalytics(r.Context(), parseSinceMs(r), bucketMs, groupBy)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "stats_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleRequestLogs(w http.ResponseWriter, r *http.Request) {
	wantStream := r.URL.Query().Get("stream") == "true" || strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	if wantStream && s.cfg.LogHub != nil {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		ch, unsub := s.cfg.LogHub.Subscribe()
		defer unsub()

		// Send initial snapshot frame
		if recent := s.cfg.LogHub.Recent(50); len(recent) > 0 {
			if b, err := json.Marshal(recent); err == nil {
				_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}

		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = fmt.Fprint(w, ": ping\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			case entry := <-ch:
				if b, err := json.Marshal(entry); err == nil {
					_, _ = fmt.Fprintf(w, "event: request\ndata: %s\n\n", b)
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
		}
	}

	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	if s.cfg.Stats != nil {
		logs, err := s.cfg.Stats.RecentLogs(r.Context(), limit)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
			return
		}
	}
	var logs []store.RequestLogEntry
	if s.cfg.LogHub != nil {
		logs = s.cfg.LogHub.Recent(limit)
	}
	if logs == nil {
		logs = []store.RequestLogEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	checker := s.cfg.UpdateChecker
	if checker == nil {
		checker = update.NewChecker()
	}
	flavor := ""
	if s.cfg.Mode == "desktop" {
		flavor = "desktop"
	}
	st, err := checker.CheckFlavor(r.Context(), s.cfg.Version, flavor)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "update_error", err.Error())
		return
	}
	if st.UpdateAvailable && flavor == "desktop" && s.cfg.UpdateAvailableTrigger != nil {
		select {
		case s.cfg.UpdateAvailableTrigger <- struct{}{}:
		default:
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleGetRoutingConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.RoutingSettings.Config())
}

func validRoutingStrategy(v string) bool {
	switch v {
	case routing.StrategyQuota, routing.StrategyRoundRobin, routing.StrategyFillFirst, routing.StrategyLeastUsed:
		return true
	default:
		return false
	}
}

func validAffinityMode(v string) bool {
	switch v {
	case routing.AffinitySession, routing.AffinityTurn, routing.AffinityAuto, routing.AffinityOff:
		return true
	default:
		return false
	}
}

func (s *Server) handlePatchRoutingConfig(w http.ResponseWriter, r *http.Request) {
	var patch struct {
		Strategy             *string  `json:"strategy"`
		SessionAffinity      *bool    `json:"sessionAffinity"`
		Affinity             *string  `json:"affinity"`
		SessionAffinityTtlMs *int64   `json:"sessionAffinityTtlMs"`
		QuotaLowShare        *float64 `json:"quotaLowShare"`
		QuotaSpentShare      *float64 `json:"quotaSpentShare"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid json")
		return
	}
	if patch.Strategy != nil && !validRoutingStrategy(*patch.Strategy) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "strategy must be quota, round-robin, fill-first, or least-used")
		return
	}
	if patch.Affinity != nil && !validAffinityMode(*patch.Affinity) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "affinity must be session, turn, auto, or off")
		return
	}
	if patch.SessionAffinityTtlMs != nil && *patch.SessionAffinityTtlMs <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "sessionAffinityTtlMs must be positive")
		return
	}
	cfg := s.engine.RoutingSettings.Config()
	if patch.Strategy != nil {
		cfg.Strategy = *patch.Strategy
	}
	if patch.SessionAffinity != nil {
		cfg.SessionAffinity = *patch.SessionAffinity
	}
	if patch.Affinity != nil {
		cfg.Affinity = *patch.Affinity
	}
	if patch.SessionAffinityTtlMs != nil {
		cfg.SessionAffinityTtlMs = *patch.SessionAffinityTtlMs
	}
	if patch.QuotaLowShare != nil {
		cfg.QuotaLowShare = *patch.QuotaLowShare
	}
	if patch.QuotaSpentShare != nil {
		cfg.QuotaSpentShare = *patch.QuotaSpentShare
	}
	updated := s.engine.RoutingSettings.Update(cfg)
	if err := s.engine.RoutingSettings.Save(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleGetConcurrency(w http.ResponseWriter, _ *http.Request) {
	if s.engine.Queue == nil {
		writeJSON(w, http.StatusOK, resilience.QueueStats{})
		return
	}
	writeJSON(w, http.StatusOK, s.engine.Queue.Stats())
}

func (s *Server) handlePatchConcurrency(w http.ResponseWriter, r *http.Request) {
	if s.engine.Queue == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "concurrency queue disabled")
		return
	}
	var req struct {
		MaxConcurrentPerCred int   `json:"maxConcurrentPerCred"`
		MaxQueueSize         int   `json:"maxQueueSize"`
		QueueTimeoutMs       int64 `json:"queueTimeoutMs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	s.engine.Queue.UpdateConfig(resilience.QueueConfig{
		MaxConcurrentPerCred: req.MaxConcurrentPerCred,
		MaxQueueSize:         req.MaxQueueSize,
		QueueTimeout:         time.Duration(req.QueueTimeoutMs) * time.Millisecond,
	})
	writeJSON(w, http.StatusOK, s.engine.Queue.Stats())
}

func (s *Server) handleListUsers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"users": s.security.ListUsers()})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string        `json:"name"`
		Role security.Role `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "name is required")
		return
	}
	user := s.security.CreateUser(strings.TrimSpace(req.Name), req.Role)
	_ = s.security.SaveUsers()
	writeJSON(w, http.StatusCreated, user)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if !s.security.DeleteUser(r.PathValue("id")) {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "user not found")
		return
	}
	_ = s.security.SaveUsers()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMigrateCopilotAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Apply   bool            `json:"apply"`
		Replace bool            `json:"replace"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024*1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	tmp := store.NewConnectionStore("")
	if err := tmp.ImportJSON(req.Payload, true); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	parsed := tmp.List()
	supported := 0
	var unsupportedProtocols []string
	seenUnsupported := make(map[string]bool)
	for _, c := range parsed {
		if _, ok := s.engine.Bus.ByProtocol(c.Protocol); ok {
			supported++
		} else if !seenUnsupported[c.Protocol] {
			seenUnsupported[c.Protocol] = true
			unsupportedProtocols = append(unsupportedProtocols, c.Protocol)
		}
	}
	if req.Apply {
		before := s.engine.Store.List()
		if err := s.engine.Store.ImportJSON(req.Payload, req.Replace); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "migration_error", err.Error())
			return
		}
		if err := s.engine.Store.Save(); err != nil {
			if rollbackRaw, marshalErr := json.Marshal(map[string]any{"version": 2, "connections": before}); marshalErr == nil {
				_ = s.engine.Store.ImportJSON(rollbackRaw, true)
			}
			writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"applied":              req.Apply,
		"totalConnections":     len(parsed),
		"supportedConnections": supported,
		"unsupportedProtocols": unsupportedProtocols,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, errType, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"type":    errType,
			"message": message,
		},
	})
}
