package ingress

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// GatewayAuthStatus describes the current gateway bind/auth configuration for the Settings UI.
type GatewayAuthStatus struct {
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	LANEnabled bool     `json:"lanEnabled"`
	HasAPIKey  bool     `json:"hasApiKey"`
	APIKey     string   `json:"apiKey,omitempty"`
	LANUrls    []string `json:"lanUrls,omitempty"`
}

// GatewayControl lets the HTTP control plane read and change the gateway listener/API key.
// Implemented by kernel/runtime.Gateway.
type GatewayControl interface {
	AuthStatus() GatewayAuthStatus
	SetAPIKey(key string) (GatewayAuthStatus, error)
	SetLANEnabled(enabled bool) (GatewayAuthStatus, error)
}

func generateGatewayAPIKey() string {
	var rb [24]byte
	_, _ = rand.Read(rb[:])
	return "pw_" + hex.EncodeToString(rb[:])
}

func (s *Server) gatewayStatusOrError(w http.ResponseWriter) (GatewayAuthStatus, bool) {
	if s.cfg.GatewayControl == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "gateway control is not available in this mode")
		return GatewayAuthStatus{}, false
	}
	return s.cfg.GatewayControl.AuthStatus(), true
}

func (s *Server) handleGatewayAuth(w http.ResponseWriter, _ *http.Request) {
	status, ok := s.gatewayStatusOrError(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleSetGatewayAPIKey(w http.ResponseWriter, r *http.Request) {
	if s.cfg.GatewayControl == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "gateway control is not available in this mode")
		return
	}
	var req struct {
		APIKey string `json:"apiKey"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	key := strings.TrimSpace(req.APIKey)
	if key == "" {
		key = generateGatewayAPIKey()
	}
	if len(key) < 8 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "API Key 至少需要 8 个字符")
		return
	}
	status, err := s.cfg.GatewayControl.SetAPIKey(key)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleClearGatewayAPIKey(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.GatewayControl == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "gateway control is not available in this mode")
		return
	}
	status := s.cfg.GatewayControl.AuthStatus()
	if status.LANEnabled {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "请先关闭局域网访问，再清除 API Key")
		return
	}
	next, err := s.cfg.GatewayControl.SetAPIKey("")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, next)
}

func (s *Server) handleSetGatewayLAN(w http.ResponseWriter, r *http.Request) {
	if s.cfg.GatewayControl == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "gateway control is not available in this mode")
		return
	}
	var req struct {
		LANEnabled *bool `json:"lanEnabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.LANEnabled == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "lanEnabled is required")
		return
	}
	status, err := s.cfg.GatewayControl.SetLANEnabled(*req.LANEnabled)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "network_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}
