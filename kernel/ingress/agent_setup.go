package ingress

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/meimingqi222/polywire/kernel/agentcfg"
)

type agentSnippet struct {
	Agent      string            `json:"agent"`
	Label      string            `json:"label"`
	Snippet    string            `json:"snippet"`
	Env        map[string]string `json:"env"`
	ConfigPath string            `json:"configPath,omitempty"`
	ApplyHint  string            `json:"applyHint"`
	Applied    bool              `json:"applied"`
}

func agentConfigHome() string {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("USERPROFILE")); base != "" {
			return base
		}
	}
	return localHomeDir()
}

func agentConfigPath(parts ...string) string {
	return filepath.Join(append([]string{agentConfigHome()}, parts...)...)
}

func shellExport(k, v string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("$env:%s=%q", k, v)
	}
	return fmt.Sprintf("export %s=%q", k, v)
}

func displayPath(path string) string { return filepath.ToSlash(path) }

func isGatewayBaseURL(got, base string) bool {
	g, b := strings.TrimRight(strings.TrimSpace(got), "/"), strings.TrimRight(strings.TrimSpace(base), "/")
	return g != "" && strings.EqualFold(g, b)
}

func jsonEnvApplied(path, base string, keys ...string) bool {
	doc, err := agentcfg.ParseJSON(mustReadFile(path))
	if err != nil {
		return false
	}
	for _, k := range keys {
		if v, ok := doc.GetEnvVar(k); ok && isGatewayBaseURL(v, base) {
			return true
		}
	}
	return false
}

func mustReadFile(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func codexConfigApplied(path, base string) bool {
	raw := string(mustReadFile(path))
	return strings.Contains(raw, "[model_providers.polywire]") && strings.Contains(raw, base+"/v1")
}

// parseModelsJSON accepts both shapes WorkBuddy/CodeBuddy have used for
// models.json: a top-level array of model entries (what the desktop UI writes)
// and an object with a "models" array (what the CLI's saveCustomModel writes).
func parseModelsJSON(raw []byte) (isArray bool, rootObj map[string]any, list []any, err error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return true, nil, []any{}, nil
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, nil, nil, err
	}
	switch v := parsed.(type) {
	case []any:
		return true, nil, v, nil
	case map[string]any:
		if m, ok := v["models"].([]any); ok {
			list = m
		} else {
			list = []any{}
		}
		return false, v, list, nil
	default:
		return false, nil, nil, fmt.Errorf("models.json root must be an array or object")
	}
}

func modelsJSONApplied(path, base string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_, _, list, err := parseModelsJSON(raw)
	if err != nil {
		return false
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		u, _ := m["url"].(string)
		if isGatewayBaseURL(u, base) || isGatewayBaseURL(u, base+"/v1") || isGatewayBaseURL(u, base+"/v2") {
			return true
		}
	}
	return false
}

func existingCustomModelURLs(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	_, _, list, err := parseModelsJSON(raw)
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		if id == "" {
			continue
		}
		u, _ := m["url"].(string)
		out[id] = u
	}
	return out
}

// upsertCustomModelJSON adds or updates one Polywire-backed custom model in
// WorkBuddy/CodeBuddy models.json, preserving every other entry and field.
func upsertCustomModelJSON(path, base, key, modelID string) (agentcfg.Result, error) {
	raw, _ := os.ReadFile(path)
	_, rootObj, list, err := parseModelsJSON(raw)
	if err != nil {
		return agentcfg.Result{}, fmt.Errorf("配置文件 %s 不是有效 JSON，已保留原文件：%w", path, err)
	}
	entry := map[string]any{
		"id":                modelID,
		"name":              modelID,
		"vendor":            "Polywire",
		"url":               strings.TrimRight(base, "/") + "/v1",
		"apiKey":            key,
		"supportsToolCall":  true,
		"supportsImages":    true,
		"supportsReasoning": true,
		"useCustomProtocol": false,
	}
	replaced := false
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := m["id"].(string); id == modelID {
			// Keep user fields such as maxInputTokens / reasoning while updating
			// the endpoint and credential to Polywire.
			for k, v := range entry {
				m[k] = v
			}
			list[i] = m
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, entry)
	}
	if rootObj == nil {
		rootObj = map[string]any{}
	}
	rootObj["models"] = list
	availSet := map[string]bool{}
	var avail []any
	if existing, ok := rootObj["availableModels"].([]any); ok {
		for _, v := range existing {
			if s, ok := v.(string); ok && s != "" && !availSet[s] {
				availSet[s] = true
				avail = append(avail, s)
			}
		}
	}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if id, _ := m["id"].(string); id != "" && !availSet[id] {
				availSet[id] = true
				avail = append(avail, id)
			}
		}
	}
	if len(avail) > 0 {
		rootObj["availableModels"] = avail
	}
	out, err := json.MarshalIndent(rootObj, "", "  ")
	if err != nil {
		return agentcfg.Result{}, err
	}
	out = append(out, '\n')
	return agentcfg.WriteAtomic(path, out)
}

func (s *Server) agentModelCandidates() []string {
	var preferred, fallback []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		// CodeBuddy's static fallback catalog exposes placeholder names before
		// real discovered models; avoid picking one for the WorkBuddy custom model.
		switch id {
		case "fast-model", "balanced-model", "deep-model":
			fallback = append(fallback, id)
		default:
			preferred = append(preferred, id)
		}
	}
	if s.engine.RoutingGroups != nil {
		for _, g := range s.engine.RoutingGroups.List() {
			if g.Enabled {
				add(g.Alias)
			}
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
			add(id)
		}
	}
	return append(preferred, fallback...)
}

func (s *Server) pickAgentModelID(modelsPath, base string) string {
	existing := existingCustomModelURLs(modelsPath)
	candidates := s.agentModelCandidates()
	for _, id := range candidates {
		u, exists := existing[id]
		if !exists || isGatewayBaseURL(u, base) || isGatewayBaseURL(u, base+"/v1") || isGatewayBaseURL(u, base+"/v2") {
			return id
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return "polywire"
}

func buildAgentSnippets(baseURL, apiKeyOverride string) []agentSnippet {
	key := strings.TrimSpace(apiKeyOverride)
	if key == "" {
		key = "polywire-local"
	}
	base := strings.TrimRight(baseURL, "/")
	v1 := base + "/v1"
	claudePath := agentConfigPath(".claude", "settings.json")
	codexPath := agentConfigPath(".codex", "config.toml")
	buddyPath := agentConfigPath(".codebuddy", "settings.json")
	workBuddyPath := agentConfigPath(".workbuddy", "settings.json")
	buddyModelsPath := agentConfigPath(".codebuddy", "models.json")
	workBuddyModelsPath := agentConfigPath(".workbuddy", "models.json")
	envShell := func(pairs ...string) string {
		var lines []string
		for i := 0; i+1 < len(pairs); i += 2 {
			lines = append(lines, shellExport(pairs[i], pairs[i+1]))
		}
		return strings.Join(lines, "\n")
	}
	// CodeBuddy / WorkBuddy CLI read their model endpoint and credentials from
	// settings.json "env" using the CODEBUDDY_* names. WorkBuddy's CLI does not
	// read ANTHROPIC_BASE_URL / OPENAI_BASE_URL at all.
	buddyEnv := map[string]string{
		"CODEBUDDY_BASE_URL":   base,
		"CODEBUDDY_AUTH_TOKEN": key,
		"CODEBUDDY_API_KEY":    key,
	}
	buddySnippet := envShell("CODEBUDDY_BASE_URL", base, "CODEBUDDY_AUTH_TOKEN", key, "CODEBUDDY_API_KEY", key)
	return []agentSnippet{
		{
			Agent: "claude", Label: "Claude Code",
			Snippet:    envShell("ANTHROPIC_BASE_URL", base, "ANTHROPIC_AUTH_TOKEN", key) + "\nclaude",
			Env:        map[string]string{"ANTHROPIC_BASE_URL": base, "ANTHROPIC_AUTH_TOKEN": key},
			ConfigPath: displayPath(claudePath), ApplyHint: "无损合并写入 Claude Code 的 settings.json（自动备份）",
			Applied: jsonEnvApplied(claudePath, base, "ANTHROPIC_BASE_URL"),
		},
		{
			Agent: "codex", Label: "Codex CLI",
			Snippet:    fmt.Sprintf("%s codex -c 'model_provider=\"polywire\"' -c 'model_providers.polywire={name=\"Polywire\",base_url=%q,env_key=\"OPENAI_API_KEY\",wire_api=\"responses\"}'", shellExport("OPENAI_API_KEY", key), v1),
			Env:        map[string]string{"OPENAI_API_KEY": key},
			ConfigPath: displayPath(codexPath), ApplyHint: "无损合并写入 ~/.codex/config.toml 的 [model_providers.polywire]（自动备份）",
			Applied: codexConfigApplied(codexPath, base),
		},
		{
			Agent: "codebuddy", Label: "CodeBuddy",
			Snippet: buddySnippet + "\ncodebuddy", Env: buddyEnv,
			ConfigPath: displayPath(buddyModelsPath), ApplyHint: "写入 CodeBuddy 的 settings.json，并在 models.json 添加 Polywire 自定义模型（自动备份）",
			Applied: jsonEnvApplied(buddyPath, base, "CODEBUDDY_BASE_URL", "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "OPENAI_API_BASE_URL") && modelsJSONApplied(buddyModelsPath, base),
		},
		{
			Agent: "workbuddy", Label: "WorkBuddy",
			Snippet: buddySnippet + "\nworkbuddy", Env: buddyEnv,
			ConfigPath: displayPath(workBuddyModelsPath), ApplyHint: "写入 WorkBuddy 的 settings.json，并在 models.json 添加 Polywire 自定义模型（自动备份）",
			Applied: jsonEnvApplied(workBuddyPath, base, "CODEBUDDY_BASE_URL") && modelsJSONApplied(workBuddyModelsPath, base),
		},
		{
			Agent: "openai", Label: "OpenAI 兼容客户端",
			Snippet:   envShell("OPENAI_BASE_URL", v1, "OPENAI_API_KEY", key),
			Env:       map[string]string{"OPENAI_BASE_URL": v1, "OPENAI_API_KEY": key},
			ApplyHint: "适用于任意支持 OPENAI_BASE_URL 的 SDK 或 Agent",
		},
	}
}

func isValidHostHeader(host string) bool {
	if host == "" || strings.ContainsAny(host, " \t\r\n/@\\?#'\"") {
		return false
	}
	u, err := url.Parse("http://" + host)
	return err == nil && u.Host == host && u.User == nil && u.Path == "" && u.Hostname() != ""
}

func isLoopbackHostHeader(host string) bool {
	u, err := url.Parse("http://" + host)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	if remoteAddr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) gatewayBaseURL(r *http.Request, localOnly bool) string {
	fallbackLocal := "http://127.0.0.1:4141"
	var st GatewayAuthStatus
	hasControl := s.cfg.GatewayControl != nil
	if hasControl {
		st = s.cfg.GatewayControl.AuthStatus()
		if st.Port > 0 {
			fallbackLocal = fmt.Sprintf("http://127.0.0.1:%d", st.Port)
		}
	}
	if localOnly && hasControl {
		return fallbackLocal
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if isLoopbackRemoteAddr(r.RemoteAddr) {
		switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))) {
		case "http", "https":
			scheme = strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")))
		}
	}
	host := strings.TrimSpace(r.Host)
	if !isValidHostHeader(host) {
		return fallbackLocal
	}
	if localOnly {
		if isLoopbackHostHeader(host) {
			return scheme + "://" + host
		}
		return fallbackLocal
	}
	if hasControl {
		allowed := map[string]bool{}
		if st.Port > 0 {
			p := fmt.Sprintf("%d", st.Port)
			allowed["127.0.0.1:"+p], allowed["localhost:"+p], allowed["[::1]:"+p] = true, true, true
		}
		for _, lanURL := range st.LANUrls {
			if u, err := url.Parse(lanURL); err == nil && u.Host != "" {
				allowed[strings.ToLower(u.Host)] = true
			}
		}
		if allowed[strings.ToLower(host)] {
			return scheme + "://" + host
		}
		return fallbackLocal
	}
	if isLoopbackHostHeader(host) {
		return scheme + "://" + host
	}
	return fallbackLocal
}

func (s *Server) handleAgentSnippets(w http.ResponseWriter, r *http.Request) {
	key := s.currentAgentAPIKey(r)
	base := s.gatewayBaseURL(r, false)
	writeJSON(w, http.StatusOK, map[string]any{
		"snippets": buildAgentSnippets(base, key), "apiKey": key,
		"authRequired": s.security.HasAnyInferenceKey(), "gatewayOrigin": base,
		"isLoopbackOnly": strings.HasPrefix(base, "http://127.") || strings.HasPrefix(base, "http://localhost") || strings.HasPrefix(base, "https://127.") || strings.HasPrefix(base, "https://localhost"),
	})
}

func claudeEnvVars(base, key string) map[string]string {
	return map[string]string{
		"ANTHROPIC_BASE_URL":   base,
		"ANTHROPIC_AUTH_TOKEN": key,
	}
}

func buddyEnvVars(base, key string) map[string]string {
	return map[string]string{
		"CODEBUDDY_BASE_URL":   base,
		"CODEBUDDY_AUTH_TOKEN": key,
		"CODEBUDDY_API_KEY":    key,
	}
}

func (s *Server) applyJSONEnvConfig(path, base, key string, deleteKeys []string, vars map[string]string, cleanup func(*agentcfg.JSONDocument)) (agentcfg.Result, error) {
	doc, err := agentcfg.ParseJSON(mustReadFile(path))
	if err != nil {
		return agentcfg.Result{}, fmt.Errorf("配置文件 %s 不是有效 JSON，已保留原文件：%w", path, err)
	}
	for _, dk := range deleteKeys {
		_ = doc.DeleteEnvVar(dk)
	}
	if cleanup != nil {
		cleanup(doc)
	}
	for k, v := range vars {
		if err := doc.SetEnvVar(k, v); err != nil {
			return agentcfg.Result{}, err
		}
	}
	return agentcfg.WriteAtomic(path, doc.Bytes())
}

func (s *Server) applyCodexConfig(path, base string) (agentcfg.Result, error) {
	raw := mustReadFile(path)
	out, _, err := agentcfg.UpsertTOMLSection(raw, "model_providers.polywire", "name", "Polywire")
	if err != nil {
		return agentcfg.Result{}, err
	}
	for k, v := range map[string]string{"base_url": base + "/v1", "env_key": "OPENAI_API_KEY", "wire_api": "responses"} {
		out, _, err = agentcfg.UpsertTOMLSection(out, "model_providers.polywire", k, v)
		if err != nil {
			return agentcfg.Result{}, err
		}
	}
	out, _, err = agentcfg.UpsertTOMLSection(out, "", "model_provider", "polywire")
	if err != nil {
		return agentcfg.Result{}, err
	}
	return agentcfg.WriteAtomic(path, out)
}

func (s *Server) handleApplyAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	base := s.gatewayBaseURL(r, true)
	key := s.currentAgentAPIKey(r)
	if key == "" {
		key = "polywire-local"
	}
	var path string
	var res agentcfg.Result
	var err error
	var modelsPath, modelID string
	var modelsRes agentcfg.Result
	switch req.Agent {
	case "claude":
		path = agentConfigPath(".claude", "settings.json")
		res, err = s.applyJSONEnvConfig(path, base, key, []string{"ANTHROPIC_API_KEY"}, claudeEnvVars(base, key), nil)
	case "codex":
		path = agentConfigPath(".codex", "config.toml")
		res, err = s.applyCodexConfig(path, base)
	case "codebuddy":
		path = agentConfigPath(".codebuddy", "settings.json")
		modelsPath = agentConfigPath(".codebuddy", "models.json")
		modelID = strings.TrimSpace(req.Model)
		if modelID == "" {
			modelID = s.pickAgentModelID(modelsPath, base)
		}
		res, err = s.applyJSONEnvConfig(path, base, key, nil, buddyEnvVars(base, key), nil)
		if err == nil {
			modelsRes, err = upsertCustomModelJSON(modelsPath, base, key, modelID)
		}
	case "workbuddy":
		path = agentConfigPath(".workbuddy", "settings.json")
		modelsPath = agentConfigPath(".workbuddy", "models.json")
		modelID = strings.TrimSpace(req.Model)
		if modelID == "" {
			modelID = s.pickAgentModelID(modelsPath, base)
		}
		// Older Polywire builds wrote ANTHROPIC_*/OPENAI_* keys here, which the
		// WorkBuddy CLI never reads. Remove only values that match our gateway so
		// user-authored entries are preserved.
		cleanup := func(doc *agentcfg.JSONDocument) {
			for k, want := range map[string]string{
				"ANTHROPIC_BASE_URL":   base,
				"ANTHROPIC_AUTH_TOKEN": key,
				"OPENAI_BASE_URL":      base + "/v1",
				"OPENAI_API_KEY":       key,
			} {
				if v, ok := doc.GetEnvVar(k); ok && strings.TrimSpace(v) == want {
					_ = doc.DeleteEnvVar(k)
				}
			}
		}
		res, err = s.applyJSONEnvConfig(path, base, key, nil, buddyEnvVars(base, key), cleanup)
		if err == nil {
			modelsRes, err = upsertCustomModelJSON(modelsPath, base, key, modelID)
		}
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "该 Agent 请直接复制启动命令使用")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "io_error", err.Error())
		return
	}
	if modelsPath != "" {
		settingsRes := res
		res = modelsRes
		res.BackedUp = settingsRes.BackedUp || modelsRes.BackedUp
		if res.BackupPath == "" {
			res.BackupPath = settingsRes.BackupPath
		}
		res.Changed = settingsRes.Changed || modelsRes.Changed
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"applied": true, "path": res.Path, "backedUp": res.BackedUp,
		"backupPath": res.BackupPath, "changed": res.Changed,
		"modelsPath": modelsPath, "modelId": modelID,
	})
}

func (s *Server) handleAgentStatus(w http.ResponseWriter, r *http.Request) {
	base := s.gatewayBaseURL(r, true)
	claudePath := agentConfigPath(".claude", "settings.json")
	codexPath := agentConfigPath(".codex", "config.toml")
	buddyPath := agentConfigPath(".codebuddy", "settings.json")
	workBuddyPath := agentConfigPath(".workbuddy", "settings.json")
	buddyModelsPath := agentConfigPath(".codebuddy", "models.json")
	workBuddyModelsPath := agentConfigPath(".workbuddy", "models.json")
	writeJSON(w, http.StatusOK, map[string]any{
		"claude":    map[string]any{"path": displayPath(claudePath), "connected": jsonEnvApplied(claudePath, base, "ANTHROPIC_BASE_URL")},
		"codex":     map[string]any{"path": displayPath(codexPath), "connected": codexConfigApplied(codexPath, base)},
		"codebuddy": map[string]any{"path": displayPath(buddyModelsPath), "settingsPath": displayPath(buddyPath), "connected": jsonEnvApplied(buddyPath, base, "CODEBUDDY_BASE_URL", "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "OPENAI_API_BASE_URL") && modelsJSONApplied(buddyModelsPath, base)},
		"workbuddy": map[string]any{"path": displayPath(workBuddyModelsPath), "settingsPath": displayPath(workBuddyPath), "connected": jsonEnvApplied(workBuddyPath, base, "CODEBUDDY_BASE_URL") && modelsJSONApplied(workBuddyModelsPath, base)},
	})
}

func (s *Server) localAPIKeyFile() string {
	if s.cfg.DataDir != "" {
		return filepath.Join(s.cfg.DataDir, "local-api-key")
	}
	return filepath.Join(localHomeDir(), ".polywire-local-api-key")
}

func (s *Server) currentAgentAPIKey(r *http.Request) string {
	if k := s.readPersistedLocalKey(); k != "" {
		return k
	}
	if k := s.security.MasterAPIKey(); k != "" {
		return k
	}
	return ""
}

func (s *Server) readPersistedLocalKey() string {
	raw, err := os.ReadFile(s.localAPIKeyFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (s *Server) handleEnsureLocalAPIKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rotate bool `json:"rotate"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	key := s.readPersistedLocalKey()
	if key == "" || req.Rotate {
		var rb [16]byte
		_, _ = rand.Read(rb[:])
		key = "pw_" + hex.EncodeToString(rb[:])
		s.security.SetUserAPIKeyByName("desktop-local-agent", "user", key)
		if err := s.security.SaveUsers(); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
		if err := os.MkdirAll(filepath.Dir(s.localAPIKeyFile()), 0o700); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
		_ = os.WriteFile(s.localAPIKeyFile(), []byte(key+"\n"), 0o600)
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKey": key, "authMode": "key"})
}
