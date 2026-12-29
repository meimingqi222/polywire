package ingress

import (
	"encoding/json"
	"net/http"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/store"
)

func (s *Server) applyLogCapture(req *dispatch.Request) {
	cfg := store.DefaultLogConfig()
	if s.cfg.Stats != nil {
		cfg = s.cfg.Stats.LogConfig()
	}
	req.CaptureLevel = cfg.CaptureLevel
	req.MaxBodyBytes = cfg.MaxBodyBytes
}

func (s *Server) handleGetLogConfig(w http.ResponseWriter, _ *http.Request) {
	cfg := store.DefaultLogConfig()
	if s.cfg.Stats != nil {
		cfg = s.cfg.Stats.LogConfig()
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handlePatchLogConfig(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stats == nil {
		writeJSONError(w, http.StatusNotImplemented, "unsupported_error", "stats store unavailable")
		return
	}
	current := s.cfg.Stats.LogConfig()
	var patch struct {
		CaptureLevel  *string `json:"captureLevel"`
		RetentionDays *int    `json:"retentionDays"`
		MaxRows       *int    `json:"maxRows"`
		MaxBodyBytes  *int    `json:"maxBodyBytes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if patch.CaptureLevel != nil {
		current.CaptureLevel = *patch.CaptureLevel
	}
	if patch.RetentionDays != nil {
		current.RetentionDays = *patch.RetentionDays
	}
	if patch.MaxRows != nil {
		current.MaxRows = *patch.MaxRows
	}
	if patch.MaxBodyBytes != nil {
		current.MaxBodyBytes = *patch.MaxBodyBytes
	}
	current = current.Normalized()
	if err := s.cfg.Stats.SetLogConfig(r.Context(), current); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, current)
}
