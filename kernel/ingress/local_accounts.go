package ingress

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/codex"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

// LocalAccountCandidate describes a credential already present on this machine
// (e.g. from Codex CLI, Claude Code, or GitHub Copilot) that can be imported in one click.
type LocalAccountCandidate struct {
	Source    string `json:"source"`
	PluginID  string `json:"pluginId"`
	Label     string `json:"label"`
	Detail    string `json:"detail"`
	Available bool   `json:"available"`
	Supported bool   `json:"supported"`
}

func localHomeDir() string {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("USERPROFILE")); base != "" {
			return base
		}
	}
	// Honor HOME on Unix even when user.Current() reports a different home
	// (e.g. tests or isolated HOME overrides).
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" && runtime.GOOS != "windows" {
		return h
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	h, _ := os.UserHomeDir()
	return h
}

func decodeJWTPayload(jwt string) map[string]any {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func detectLocalAccounts() []LocalAccountCandidate {
	home := localHomeDir()
	out := make([]LocalAccountCandidate, 0, 3)

	// 1. Codex CLI: ~/.codex/auth.json
	codexPath := filepath.Join(home, ".codex", "auth.json")
	if raw, err := os.ReadFile(codexPath); err == nil {
		var data struct {
			AuthMode string `json:"auth_mode"`
			Tokens   *struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				IDToken      string `json:"id_token"`
				AccountID    string `json:"account_id"`
			} `json:"tokens"`
		}
		if json.Unmarshal(raw, &data) == nil && data.Tokens != nil && data.Tokens.RefreshToken != "" {
			plan := ""
			claims := decodeJWTPayload(data.Tokens.IDToken)
			if authClaim, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
				plan, _ = authClaim["chatgpt_plan_type"].(string)
			}
			detail := "Codex CLI (~/.codex/auth.json)"
			if plan != "" {
				detail = "ChatGPT " + strings.ToUpper(plan) + " · 来自 Codex CLI"
			}
			out = append(out, LocalAccountCandidate{
				Source:    "codex-cli",
				PluginID:  "codex",
				Label:     "Codex 本地已登录账号",
				Detail:    detail,
				Available: true,
				Supported: true,
			})
		}
	}

	// 2. Claude Code: ~/.claude/.credentials.json or macOS Keychain
	claudeCreds := readClaudeCodeCredentials(home)
	if claudeCreds != nil {
		detail := "Claude Code 订阅凭证"
		if claudeCreds.SubscriptionType != "" {
			detail = "Claude " + strings.ToUpper(claudeCreds.SubscriptionType[:1]) + claudeCreds.SubscriptionType[1:] + " · 来自本机 Claude Code"
		}
		out = append(out, LocalAccountCandidate{
			Source:    "claude-code",
			PluginID:  "claude",
			Label:     "Claude Code 本地已登录账号",
			Detail:    detail,
			Available: true,
			Supported: claudeCreds.AccessToken != "" && claudeCreds.RefreshToken != "",
		})
	}

	// 3. GitHub Copilot: ~/.config/github-copilot/hosts.json or apps.json
	for _, fname := range []string{"apps.json", "hosts.json"} {
		p := filepath.Join(home, ".config", "github-copilot", fname)
		if raw, err := os.ReadFile(p); err == nil {
			var m map[string]map[string]any
			if json.Unmarshal(raw, &m) == nil {
				for host, entry := range m {
					if tok, ok := entry["oauth_token"].(string); ok && tok != "" {
						detail := "GitHub 账号 " + host
						if u, ok := entry["user"].(string); ok && u != "" {
							detail = "GitHub @" + u
						}
						out = append(out, LocalAccountCandidate{
							Source:    "copilot-local",
							PluginID:  "copilot",
							Label:     "GitHub Copilot 本地凭证",
							Detail:    detail,
							Available: true,
							Supported: true,
						})
						break
					}
				}
			}
		}
		if len(out) > 0 && out[len(out)-1].PluginID == "copilot" {
			break
		}
	}

	return out
}

type claudeCodeCredentialFile struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAtMs      int64
	SubscriptionType string
}

func parseClaudeCredsJSON(raw []byte) *claudeCodeCredentialFile {
	var d struct {
		ClaudeAiOauth *struct {
			AccessToken      string `json:"accessToken"`
			RefreshToken     string `json:"refreshToken"`
			ExpiresAt        int64  `json:"expiresAt"`
			SubscriptionType string `json:"subscriptionType"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(raw, &d) != nil || d.ClaudeAiOauth == nil {
		return nil
	}
	if d.ClaudeAiOauth.AccessToken == "" {
		return nil
	}
	return &claudeCodeCredentialFile{
		AccessToken:      d.ClaudeAiOauth.AccessToken,
		RefreshToken:     d.ClaudeAiOauth.RefreshToken,
		ExpiresAtMs:      d.ClaudeAiOauth.ExpiresAt,
		SubscriptionType: d.ClaudeAiOauth.SubscriptionType,
	}
}

func readClaudeCodeCredentials(home string) *claudeCodeCredentialFile {
	p := filepath.Join(home, ".claude", ".credentials.json")
	if raw, err := os.ReadFile(p); err == nil {
		if c := parseClaudeCredsJSON(raw); c != nil {
			return c
		}
	}
	if runtime.GOOS == "darwin" {
		// Read Keychain entry for the logged-in console user. Skip gracefully when headless/denied.
		cmd := exec.Command("security", "find-generic-password", "-s", "Claude Code-credentials", "-w")
		cmd.Env = append(os.Environ(), "HOME="+home)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			return nil
		}
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				return nil
			}
			return parseClaudeCredsJSON(bytes.TrimSpace(stdout.Bytes()))
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			return nil
		}
	}
	return nil
}

// handleLocalAccounts lists local CLI / desktop accounts that can be imported with one click.
func (s *Server) handleLocalAccounts(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"accounts": detectLocalAccounts()})
}

// handleSupported imports a detected local account into a managed Connection.
func (s *Server) handleImportAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "source is required")
		return
	}
	home := localHomeDir()

	switch req.Source {
	case "codex-cli":
		raw, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json"))
		if err != nil {
			writeJSONError(w, http.StatusNotFound, "not_found_error", "未找到本机 Codex 登录凭证")
			return
		}
		var data struct {
			Tokens *struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				IDToken      string `json:"id_token"`
				AccountID    string `json:"account_id"`
			} `json:"tokens"`
		}
		if json.Unmarshal(raw, &data) != nil || data.Tokens == nil || data.Tokens.RefreshToken == "" {
			writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "本机 Codex 凭证不是 OAuth 登录模式")
			return
		}
		accountID := data.Tokens.AccountID
		claims := decodeJWTPayload(data.Tokens.IDToken)
		plan := ""
		if authClaim, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if v, ok := authClaim["chatgpt_account_id"].(string); ok && v != "" {
				accountID = v
			}
			if v, ok := authClaim["chatgpt_plan_type"].(string); ok && v != "" {
				plan = v
			}
		}
		credCtx := map[string]any{
			"refreshToken": data.Tokens.RefreshToken,
		}
		if accountID != "" {
			credCtx["accountId"] = accountID
		}
		if email, ok := claims["email"].(string); ok && email != "" {
			credCtx["email"] = email
		}
		if name, ok := claims["name"].(string); ok && name != "" {
			credCtx["name"] = name
		}
		if plan != "" {
			credCtx["plan"] = plan
		}
		if exp := extractJWTExp(claims); exp > 0 {
			credCtx["expiresAtMs"] = exp
		}
		access := data.Tokens.AccessToken
		// Reuse the local access_token when still fresh to avoid rotating the refresh_token
		// out from under the user's local Codex CLI. Refresh only when expired/missing.
		expMs, _ := credCtx["expiresAtMs"].(int64)
		if access == "" || expMs == 0 || time.Now().UnixMilli()+2*60*1000 >= expMs {
			if tok, err := exchangeCodexRefreshToken(r.Context(), data.Tokens.RefreshToken); err == nil {
				access = tok.AccessToken
				credCtx["expiresAtMs"] = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UnixMilli()
				if tok.RefreshToken != "" {
					credCtx["refreshToken"] = tok.RefreshToken
				}
			} else if access == "" {
				writeJSONError(w, http.StatusBadGateway, "upstream_error", "刷新 Codex Token 失败: "+err.Error())
				return
			}
		}
		conn := s.createConnectionFromToken("codex", "codex-native", "Codex (本机账号)", "", "", access, nil, credCtx)
		go s.discoverModelsAsync(conn.ID)
		writeJSON(w, http.StatusOK, map[string]any{"connectionId": conn.ID, "connection": store.RedactForPublic(conn)})

	case "claude-code":
		c := readClaudeCodeCredentials(home)
		if c == nil {
			writeJSONError(w, http.StatusNotFound, "not_found_error", "未找到本机 Claude Code 登录凭证")
			return
		}
		access := c.AccessToken
		credCtx := map[string]any{"refreshToken": c.RefreshToken}
		if c.ExpiresAtMs > 0 {
			credCtx["expiresAtMs"] = c.ExpiresAtMs
		}
		if email, acctID, org := readClaudeAccountInfo(home); email != "" || acctID != "" {
			if email != "" {
				credCtx["email"] = email
			}
			if acctID != "" {
				credCtx["accountId"] = acctID
			}
			if org != "" {
				credCtx["org"] = org
			}
		}
		// Refresh if expired or within 5 min of expiry so access token works immediately.
		if c.RefreshToken != "" && (c.ExpiresAtMs == 0 || time.Now().UnixMilli()+5*60*1000 >= c.ExpiresAtMs) {
			if tok, err := exchangeClaudeRefreshToken(r.Context(), c.RefreshToken); err == nil {
				access = tok.AccessToken
				credCtx["expiresAtMs"] = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UnixMilli()
				if tok.RefreshToken != "" {
					credCtx["refreshToken"] = tok.RefreshToken
				}
			}
		}
		conn := s.createConnectionFromToken("claude", "claude-native", "Claude (本机 Claude Code)", "", "", access, nil, credCtx)
		// Ensure AuthModeBearer for OAuth credentials.
		s.promoteClaudeOAuthCred(conn.ID)
		go s.discoverModelsAsync(conn.ID)
		fresh, _ := s.engine.Store.Get(conn.ID)
		writeJSON(w, http.StatusOK, map[string]any{"connectionId": conn.ID, "connection": store.RedactForPublic(*fresh)})

	case "copilot-local":
		for _, fname := range []string{"apps.json", "hosts.json"} {
			raw, err := os.ReadFile(filepath.Join(home, ".config", "github-copilot", fname))
			if err != nil {
				continue
			}
			var m map[string]map[string]any
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			for _, entry := range m {
				if tok, ok := entry["oauth_token"].(string); ok && tok != "" {
					conn := s.createConnectionFromToken("copilot", "copilot-native", "GitHub Copilot (本机)", "", "", "", nil, map[string]any{
						"githubToken": tok,
						"expiresAtMs": int64(1),
					})
					// Force Copilot token exchange on first use.
					_ = refreshCopilotCredNow(r.Context(), s, conn.ID)
					go s.discoverModelsAsync(conn.ID)
					fresh, _ := s.engine.Store.Get(conn.ID)
					writeJSON(w, http.StatusOK, map[string]any{"connectionId": conn.ID, "connection": store.RedactForPublic(*fresh)})
					return
				}
			}
		}
		writeJSONError(w, http.StatusNotFound, "not_found_error", "未找到本机 GitHub Copilot 登录凭证")
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "unsupported local account source")
	}
}

func extractJWTExp(claims map[string]any) int64 {
	if claims == nil {
		return 0
	}
	switch v := claims["exp"].(type) {
	case float64:
		return int64(v) * 1000
	case int64:
		return v * 1000
	}
	return 0
}

func exchangeCodexRefreshToken(ctx context.Context, refreshTok string) (*httpx.OAuthTokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return httpx.PostOAuthForm(ctx, codex.DefaultTokenURL, "", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {codex.ClientID},
	})
}

func exchangeClaudeRefreshToken(ctx context.Context, refreshTok string) (*httpx.OAuthTokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return httpx.PostOAuthJSON(ctx, "https://console.anthropic.com/v1/oauth/token", "", map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": refreshTok,
		"client_id":     "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
	})
}

func refreshCopilotCredNow(ctx context.Context, s *Server, connID string) error {
	conn, ok := s.engine.Store.Get(connID)
	if !ok || len(conn.Credentials) == 0 {
		return fmt.Errorf("connection not found")
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug.Auth() == nil {
		return nil
	}
	_, err := s.engine.Refresher.EnsureFresh(ctx, *conn, conn.Credentials[0], plug, true)
	return err
}

func (s *Server) promoteClaudeOAuthCred(connID string) {
	conn, ok := s.engine.Store.Get(connID)
	if !ok {
		return
	}
	for i := range conn.Credentials {
		if httpx.MapString(conn.Credentials[i].Context, "refreshToken") != "" || strings.HasPrefix(conn.Credentials[i].Value, "sk-ant-oat") {
			conn.Credentials[i].AuthMode = store.AuthModeBearer
		}
	}
	s.engine.Store.Upsert(*conn)
	_ = s.engine.Store.Save()
}

func (s *Server) discoverModelsAsync(connID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, ok := s.engine.Store.Get(connID)
	if !ok {
		return
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug.Catalog() == nil || len(conn.Credentials) == 0 {
		return
	}
	models, err := plug.Catalog().DiscoverModels(ctx, *conn, conn.Credentials[0])
	if err == nil && len(models) > 0 {
		s.engine.Store.UpdateConnectionModels(connID, models, "")
		_ = s.engine.Store.Save()
	}
	s.refreshAccountAndQuotaForConn(connID)
}

// refreshAccountAndQuotaForConn fetches account identity and quota snapshots for every credential
// of a connection, persisting any successful results. Failures are silent (cached values remain).
func (s *Server) refreshAccountAndQuotaForConn(connID string) {
	conn, ok := s.engine.Store.Get(connID)
	if !ok || conn == nil {
		return
	}
	plug, ok := s.engine.Bus.ByProtocol(conn.Protocol)
	if !ok || plug == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	changed := false
	acctCap := pluginbus.AccountOf(plug)
	quotaCap := plug.Quota()
	for _, cred := range conn.Credentials {
		if !cred.Enabled {
			continue
		}
		acct := store.DeriveAccountInfo(cred)
		if acctCap != nil {
			if live, err := acctCap.FetchAccount(ctx, *conn, cred); err == nil && live != nil {
				store.PreserveCustomAccountName(cred.Account, live)
				acct = live
			}
		}
		if acct != nil {
			acct.FetchedAt = time.Now().UnixMilli()
			if s.engine.Store.UpdateCredentialAccount(connID, cred.ID, acct) {
				changed = true
			}
		}
		if quotaCap != nil {
			if snap, err := quotaCap.FetchQuota(ctx, *conn, cred); err == nil && snap != nil {
				if s.engine.Store.UpdateCredentialQuota(connID, cred.ID, snap) {
					changed = true
				}
			}
		}
	}
	if changed {
		_ = s.engine.Store.Save()
	}
}

// handleOpenExternal opens an OAuth/verification URL in the system browser.
func (s *Server) handleOpenExternal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.URL == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "url is required")
		return
	}
	if !strings.HasPrefix(req.URL, "https://") && !strings.HasPrefix(req.URL, "http://") {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "invalid url scheme")
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", req.URL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", req.URL)
	default:
		cmd = exec.Command("xdg-open", req.URL)
	}
	if err := cmd.Start(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "open_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// readClaudeAccountInfo reads the signed-in account metadata Claude Code stores in ~/.claude.json.
func readClaudeAccountInfo(home string) (email, accountID, org string) {
	raw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		return "", "", ""
	}
	var cfg struct {
		OAuthAccount struct {
			AccountUUID      string `json:"accountUuid"`
			EmailAddress     string `json:"emailAddress"`
			OrganizationUUID string `json:"organizationUuid"`
		} `json:"oauthAccount"`
		KnownAccounts map[string]struct {
			Organizations map[string]string `json:"organizations"`
		} `json:"knownAccounts"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return "", "", ""
	}
	email = cfg.OAuthAccount.EmailAddress
	accountID = cfg.OAuthAccount.AccountUUID
	org = cfg.OAuthAccount.OrganizationUUID
	if known, ok := cfg.KnownAccounts[accountID]; ok && org != "" {
		if name := known.Organizations[org]; name != "" {
			org = name
		}
	}
	return email, accountID, org
}
