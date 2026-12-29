package udsplugin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

// Server exposes any ProviderPlugin as a Track 2 out-of-process Unix Domain Socket plugin.
type Server struct {
	plugin pluginbus.ProviderPlugin
	token  string
	mux    *http.ServeMux
}

// NewServer wraps plugin with Track 2 UDS HTTP+SSE endpoints authenticated by token.
func NewServer(plugin pluginbus.ProviderPlugin, token string) *Server {
	s := &Server{
		plugin: plugin,
		token:  token,
		mux:    http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.token != "" {
		got := r.Header.Get("X-Polywire-Plugin-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			http.Error(w, "unauthorized plugin token", http.StatusUnauthorized)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("OK"))
	})

	s.mux.HandleFunc("GET /v1/manifest", func(w http.ResponseWriter, _ *http.Request) {
		m := s.plugin.Manifest()
		m.Track = pluginbus.TrackOutOfProc
		var endpoints []string
		var traits any
		if t := s.plugin.Transport(); t != nil {
			endpoints = t.SupportedEndpoints()
			traits = t.TranslationTraits()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"manifest":  m,
			"endpoints": endpoints,
			"traits":    traits,
		})
	})

	s.mux.HandleFunc("POST /v1/invoke", s.handleInvoke)
	s.mux.HandleFunc("POST /v1/auth/refresh", s.handleRefreshAuth)
	s.mux.HandleFunc("POST /v1/catalog/discover", s.handleDiscoverModels)
	s.mux.HandleFunc("POST /v1/quota/fetch", s.handleFetchQuota)
	s.mux.HandleFunc("POST /v1/actions/{action}", s.handleAction)
}

type invokeWireRequest struct {
	Endpoint         string                   `json:"endpoint"`
	UpstreamModelID  string                   `json:"upstreamModelId"`
	Stream           bool                     `json:"stream"`
	Body             json.RawMessage          `json:"body"`
	ForwardedHeaders map[string]string        `json:"forwardedHeaders,omitempty"`
	Connection       store.ProviderConnection `json:"connection"`
	Credential       store.ApiCredential      `json:"credential"`
}

func (s *Server) handleInvoke(w http.ResponseWriter, r *http.Request) {
	transport := s.plugin.Transport()
	if transport == nil {
		http.Error(w, "transport capability unsupported", http.StatusNotImplemented)
		return
	}
	var req invokeWireRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024*1024)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("decode invoke payload: %v", err), http.StatusBadRequest)
		return
	}
	fwd := make(http.Header, len(req.ForwardedHeaders))
	for k, v := range req.ForwardedHeaders {
		fwd.Set(k, v)
	}
	resp, err := transport.Invoke(r.Context(), &pluginbus.InvokeRequest{
		Endpoint:         req.Endpoint,
		UpstreamModelID:  req.UpstreamModelID,
		Stream:           req.Stream,
		Body:             req.Body,
		ForwardedHeaders: fwd,
		Connection:       req.Connection,
		Credential:       req.Credential,
	})
	if err != nil {
		var upErr *pluginbus.UpstreamError
		if errors.As(err, &upErr) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upErr.StatusCode)
			_, _ = w.Write([]byte(upErr.Body))
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	if !resp.Stream || resp.StreamBody == nil {
		ct := resp.ContentType
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		code := resp.StatusCode
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
		_, _ = w.Write(resp.Body)
		return
	}

	defer resp.StreamBody.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 8192)
	for {
		n, rerr := resp.StreamBody.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

type connCredPayload struct {
	Connection store.ProviderConnection `json:"connection"`
	Credential store.ApiCredential      `json:"credential"`
}

func (s *Server) handleRefreshAuth(w http.ResponseWriter, r *http.Request) {
	authCap := s.plugin.Auth()
	if authCap == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body connCredPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	patch, err := authCap.RefreshAuth(r.Context(), body.Connection, body.Credential)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if patch == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, patch)
}

func (s *Server) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	cat := s.plugin.Catalog()
	if cat == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []store.ModelMapping{}})
		return
	}
	var body connCredPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	models, err := cat.DiscoverModels(r.Context(), body.Connection, body.Credential)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleFetchQuota(w http.ResponseWriter, r *http.Request) {
	quotaCap := s.plugin.Quota()
	if quotaCap == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body connCredPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	snap, err := quotaCap.FetchQuota(r.Context(), body.Connection, body.Credential)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if snap == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	hooks := s.plugin.Hooks()
	if hooks == nil {
		http.Error(w, "plugin does not implement custom actions", http.StatusNotImplemented)
		return
	}
	var body struct {
		Connection store.ProviderConnection `json:"connection"`
		Params     json.RawMessage          `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out, err := hooks.ExecuteAction(r.Context(), body.Connection, r.PathValue("action"), body.Params)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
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

// ServeEnv runs plugin as a Track 2 UDS process reading POLYWIRE_PLUGIN_SOCKET and POLYWIRE_PLUGIN_TOKEN
// from the environment and shutting down cleanly on SIGINT/SIGTERM.
func ServeEnv(plugin pluginbus.ProviderPlugin) error {
	sockPath := os.Getenv("POLYWIRE_PLUGIN_SOCKET")
	if sockPath == "" {
		return errors.New("POLYWIRE_PLUGIN_SOCKET is required")
	}
	token := os.Getenv("POLYWIRE_PLUGIN_TOKEN")
	return ServeUnix(context.Background(), sockPath, token, plugin)
}

// ServeUnix listens on a Unix Domain Socket (0600 permissions) until ctx cancels or SIGINT/SIGTERM arrives.
func ServeUnix(ctx context.Context, sockPath, token string, plugin pluginbus.ProviderPlugin) error {
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	srv := &http.Server{
		Handler:           NewServer(plugin, token),
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
	case <-sigCh:
	case err := <-errCh:
		return err
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
