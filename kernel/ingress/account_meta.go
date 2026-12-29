package ingress

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/meimingqi222/polywire/kernel/store"
)

// handleUpdateCredentialAccount sets or clears a user-defined account display name.
func (s *Server) handleUpdateCredentialAccount(w http.ResponseWriter, r *http.Request) {
	connID := r.PathValue("id")
	credID := r.PathValue("credId")
	conn, ok := s.engine.Store.Get(connID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "connection not found")
		return
	}
	var req struct {
		CustomName string `json:"customName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	name := strings.TrimSpace(req.CustomName)
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	found := false
	for _, cred := range conn.Credentials {
		if cred.ID == credID {
			found = true
			break
		}
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "not_found_error", "credential not found")
		return
	}
	if !s.engine.Store.UpdateCredentialAccountName(connID, credID, name) {
		writeJSONError(w, http.StatusInternalServerError, "storage_error", "failed to update account name")
		return
	}
	_ = s.engine.Store.Save()
	fresh, _ := s.engine.Store.Get(connID)
	var acct *store.AccountInfo
	if fresh != nil {
		for _, cred := range fresh.Credentials {
			if cred.ID == credID {
				acct = cred.Account
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"credentialId": credID, "account": acct})
}
