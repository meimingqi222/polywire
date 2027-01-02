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
	"regexp"
	"runtime"
	"strings"

	"github.com/meimingqi222/polywire/kernel/agentcfg"
	"github.com/tailscale/hujson"
	"gopkg.in/yaml.v3"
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

// upsertCustomModelsJSON adds or updates Polywire-backed custom models in
// WorkBuddy/CodeBuddy models.json, preserving every other entry and field.
func upsertCustomModelsJSON(path, base, key string, modelIDs []string) (agentcfg.Result, error) {
	raw, _ := os.ReadFile(path)
	_, rootObj, list, err := parseModelsJSON(raw)
	if err != nil {
		return agentcfg.Result{}, fmt.Errorf("配置文件 %s 不是有效 JSON，已保留原文件：%w", path, err)
	}
	remaining := map[string]map[string]any{}
	for _, modelID := range modelIDs {
		remaining[modelID] = map[string]any{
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
	}
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		entry, wanted := remaining[id]
		if !wanted {
			continue
		}
		// Keep user fields such as maxInputTokens / reasoning while updating
		// the endpoint and credential to Polywire.
		for k, v := range entry {
			m[k] = v
		}
		list[i] = m
		delete(remaining, id)
	}
	for _, modelID := range modelIDs {
		if entry, missing := remaining[modelID]; missing {
			list = append(list, entry)
		}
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

func xdgConfigHome() string {
	if runtime.GOOS != "windows" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
			return xdg
		}
	}
	return agentConfigPath(".config")
}

func xdgAgentConfigPath(app string, parts ...string) string {
	return filepath.Join(append([]string{xdgConfigHome(), app}, parts...)...)
}

func piAgentDir() string {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return dir
	}
	return agentConfigPath(".pi", "agent")
}

func kimiCodeHome() string {
	if dir := strings.TrimSpace(os.Getenv("KIMI_CODE_HOME")); dir != "" {
		return dir
	}
	return agentConfigPath(".kimi-code")
}

func gooseConfigDir() string {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("APPDATA")); base != "" {
			return filepath.Join(base, "Block", "goose", "config")
		}
	}
	return filepath.Join(xdgConfigHome(), "goose")
}

func opencodeConfigPath() string {
	jsonc := xdgAgentConfigPath("opencode", "opencode.jsonc")
	if _, err := os.Stat(jsonc); err == nil {
		return jsonc
	}
	return xdgAgentConfigPath("opencode", "opencode.json")
}

func stripJSONC(raw []byte) []byte {
	var out []byte
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(raw) && raw[i+1] == '/' {
			for i < len(raw) && raw[i] != '\n' {
				i++
			}
			if i < len(raw) {
				out = append(out, '\n')
			}
			continue
		}
		if c == '/' && i+1 < len(raw) && raw[i+1] == '*' {
			i += 2
			for i+1 < len(raw) && !(raw[i] == '*' && raw[i+1] == '/') {
				if raw[i] == '\n' {
					out = append(out, '\n')
				}
				i++
			}
			i++
			continue
		}
		out = append(out, c)
	}

	var cleaned []byte
	inString = false
	escaped = false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inString {
			cleaned = append(cleaned, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			cleaned = append(cleaned, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		cleaned = append(cleaned, c)
	}
	return cleaned
}

func readJSONCObject(path string) (map[string]any, error) {
	raw, _ := os.ReadFile(path)
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal(stripJSONC(raw), &v); err != nil {
		return nil, fmt.Errorf("配置文件 %s 不是有效 JSON/JSONC，已保留原文件：%w", path, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("配置文件 %s 顶层必须是 JSON object，已保留原文件", path)
	}
	return obj, nil
}

func readJSONObject(path string) (map[string]any, error) {
	raw, _ := os.ReadFile(path)
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("配置文件 %s 不是有效 JSON，已保留原文件：%w", path, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("配置文件 %s 顶层必须是 JSON object，已保留原文件", path)
	}
	return obj, nil
}

func writeJSONObject(path string, obj map[string]any) (agentcfg.Result, error) {
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return agentcfg.Result{}, err
	}
	out = append(out, '\n')
	return agentcfg.WriteAtomic(path, out)
}

func ensureJSONObject(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok {
		return existing
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

func upsertObjectInList(list []any, matchKey, matchValue string, entry map[string]any) []any {
	for i, item := range list {
		if m, ok := item.(map[string]any); ok && jsonString(m[matchKey]) == matchValue {
			for k, v := range entry {
				m[k] = v
			}
			list[i] = m
			return list
		}
	}
	return append(list, entry)
}

func (s *Server) requestedAgentModel(raw string) string {
	if model := strings.TrimSpace(raw); model != "" {
		return model
	}
	if candidates := s.agentModelCandidates(); len(candidates) > 0 {
		return candidates[0]
	}
	return "polywire"
}

func (s *Server) requestedAgentModels(rawModel string, rawModels []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range rawModels {
		add(id)
	}
	if model := strings.TrimSpace(rawModel); model != "" {
		if seen[model] {
			without := out[:0]
			for _, id := range out {
				if id != model {
					without = append(without, id)
				}
			}
			out = without
		}
		out = append([]string{model}, out...)
	}
	if len(out) == 0 {
		out = append(out, s.requestedAgentModel(rawModel))
	}
	return out
}

func mergeAgentConfigResults(main agentcfg.Result, others ...agentcfg.Result) agentcfg.Result {
	for _, res := range others {
		main.BackedUp = main.BackedUp || res.BackedUp
		main.Changed = main.Changed || res.Changed
		if main.BackupPath == "" {
			main.BackupPath = res.BackupPath
		}
	}
	return main
}

func opencodeApplied(path, base string) bool {
	obj, err := readJSONCObject(path)
	if err != nil {
		return false
	}
	providers, _ := obj["providers"].(map[string]any)
	pw, _ := providers["polywire"].(map[string]any)
	settings, _ := pw["settings"].(map[string]any)
	return isGatewayBaseURL(jsonString(settings["baseURL"]), base+"/v1")
}

func piApplied(path, base string) bool {
	obj, err := readJSONObject(path)
	if err != nil {
		return false
	}
	providers, _ := obj["providers"].(map[string]any)
	pw, _ := providers["polywire"].(map[string]any)
	return isGatewayBaseURL(jsonString(pw["baseUrl"]), base+"/v1")
}

func crushApplied(path, base string) bool {
	raw := string(mustReadFile(path))
	return strings.Contains(raw, "provider add polywire") && strings.Contains(raw, base+"/v1")
}

func qwenApplied(path, base string) bool {
	obj, err := readJSONObject(path)
	if err != nil {
		return false
	}
	providers, _ := obj["modelProviders"].(map[string]any)
	list, _ := providers["openai"].([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && isGatewayBaseURL(jsonString(m["baseUrl"]), base+"/v1") {
			return true
		}
	}
	return false
}

func kimiApplied(path, base string) bool {
	raw := string(mustReadFile(path))
	return strings.Contains(raw, "[providers.polywire]") && strings.Contains(raw, base+"/v1")
}

func aiderApplied(path, base string) bool {
	raw := string(mustReadFile(path))
	return strings.Contains(raw, "openai-api-base:") && strings.Contains(raw, base+"/v1")
}

func gooseApplied(path, base string) bool {
	raw := string(mustReadFile(path))
	return strings.Contains(raw, base+"/v1/chat/completions")
}

func continueApplied(path, base string) bool {
	obj, err := readYAMLObject(path)
	if err != nil {
		return false
	}
	models, _ := obj["models"].([]any)
	for _, item := range models {
		if m, ok := item.(map[string]any); ok && isGatewayBaseURL(jsonString(m["apiBase"]), base+"/v1") {
			return true
		}
	}
	return false
}

func dotEnvApplied(path, key, want string) bool {
	for _, line := range strings.Split(string(mustReadFile(path)), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		k, v, ok := strings.Cut(trim, "=")
		if ok && strings.TrimSpace(k) == key && strings.Trim(strings.TrimSpace(v), `"'`) == want {
			return true
		}
	}
	return false
}

func dotEnvValue(v string) string {
	if v == "" || strings.ContainsAny(v, " \t\r\n#\"'") {
		b, _ := json.Marshal(v)
		return string(b)
	}
	return v
}

func upsertDotEnv(raw []byte, keys []string, vars map[string]string) []byte {
	lines := strings.Split(string(raw), "\n")
	remaining := map[string]bool{}
	for _, k := range keys {
		remaining[k] = true
	}
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		prefix := ""
		body := trim
		if strings.HasPrefix(body, "export ") {
			prefix = "export "
			body = strings.TrimSpace(strings.TrimPrefix(body, "export "))
		}
		k, _, ok := strings.Cut(body, "=")
		k = strings.TrimSpace(k)
		if !ok || !remaining[k] {
			continue
		}
		lines[i] = prefix + k + "=" + dotEnvValue(vars[k])
		delete(remaining, k)
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for _, k := range keys {
		if remaining[k] {
			lines = append(lines, k+"="+dotEnvValue(vars[k]))
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func upsertYAMLKeys(raw []byte, keys []string, vars map[string]string) []byte {
	lines := strings.Split(string(raw), "\n")
	remaining := map[string]bool{}
	for _, k := range keys {
		remaining[k] = true
	}
	for i, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		k, _, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != k || !remaining[k] {
			continue
		}
		b, _ := json.Marshal(vars[k])
		lines[i] = k + ": " + string(b)
		delete(remaining, k)
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for _, k := range keys {
		if remaining[k] {
			b, _ := json.Marshal(vars[k])
			lines = append(lines, k+": "+string(b))
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func readYAMLObject(path string) (map[string]any, error) {
	raw, _ := os.ReadFile(path)
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("配置文件 %s 不是有效 YAML，已保留原文件：%w", path, err)
	}
	if v == nil {
		return map[string]any{}, nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("配置文件 %s 顶层必须是 YAML object，已保留原文件", path)
	}
	return obj, nil
}

func writeYAMLObject(path string, obj map[string]any) (agentcfg.Result, error) {
	out, err := yaml.Marshal(obj)
	if err != nil {
		return agentcfg.Result{}, err
	}
	return agentcfg.WriteAtomic(path, out)
}

func jsonPointerEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func applyOpenCodeConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	obj, err := readJSONCObject(path)
	if err != nil {
		return agentcfg.Result{}, err
	}
	raw := mustReadFile(path)
	if len(strings.TrimSpace(string(raw))) == 0 {
		providers := ensureJSONObject(obj, "providers")
		pw := ensureJSONObject(providers, "polywire")
		pw["name"] = "Polywire"
		pw["package"] = "@opencode/ai/providers/openai-compatible"
		settings := ensureJSONObject(pw, "settings")
		settings["baseURL"] = strings.TrimRight(base, "/") + "/v1"
		settings["apiKey"] = key
		pw["discovery"] = map[string]any{"format": "openai"}
		if len(models) > 0 {
			modelEntries := ensureJSONObject(pw, "models")
			for _, model := range models {
				modelEntries[model] = map[string]any{"name": model}
			}
			obj["model"] = "polywire/" + models[0]
		}
		return writeJSONObject(path, obj)
	}

	isObject := func(v any) bool {
		_, ok := v.(map[string]any)
		return ok
	}
	ops := []map[string]any{}
	add := func(path string, value any) {
		ops = append(ops, map[string]any{"op": "add", "path": path, "value": value})
	}
	providers, _ := obj["providers"].(map[string]any)
	if !isObject(obj["providers"]) {
		add("/providers", map[string]any{})
		providers = map[string]any{}
	}
	pw, _ := providers["polywire"].(map[string]any)
	if !isObject(providers["polywire"]) {
		add("/providers/polywire", map[string]any{})
		pw = map[string]any{}
	}
	if !isObject(pw["settings"]) {
		add("/providers/polywire/settings", map[string]any{})
	}
	baseURL := strings.TrimRight(base, "/") + "/v1"
	add("/providers/polywire/name", "Polywire")
	add("/providers/polywire/package", "@opencode/ai/providers/openai-compatible")
	add("/providers/polywire/settings/baseURL", baseURL)
	add("/providers/polywire/settings/apiKey", key)
	add("/providers/polywire/discovery", map[string]any{"format": "openai"})
	if len(models) > 0 {
		modelEntries, _ := pw["models"].(map[string]any)
		if !isObject(pw["models"]) {
			add("/providers/polywire/models", map[string]any{})
			modelEntries = map[string]any{}
		}
		for _, model := range models {
			if _, exists := modelEntries[model]; !exists {
				add("/providers/polywire/models/"+jsonPointerEscape(model), map[string]any{"name": model})
			}
		}
		add("/model", "polywire/"+models[0])
	}

	parsed, err := hujson.Parse(raw)
	if err != nil {
		return agentcfg.Result{}, err
	}
	patch, err := json.Marshal(ops)
	if err != nil {
		return agentcfg.Result{}, err
	}
	if err := parsed.Patch(patch); err != nil {
		return agentcfg.Result{}, err
	}
	parsed.Format()
	out := strings.TrimRight(string(parsed.Pack()), " \t\r\n") + "\n"
	return agentcfg.WriteAtomic(path, []byte(out))
}

func applyPiConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	obj, err := readJSONObject(path)
	if err != nil {
		return agentcfg.Result{}, err
	}
	providers := ensureJSONObject(obj, "providers")
	pw := ensureJSONObject(providers, "polywire")
	pw["name"] = "Polywire"
	pw["baseUrl"] = strings.TrimRight(base, "/") + "/v1"
	pw["api"] = "openai-completions"
	pw["apiKey"] = key
	pw["authHeader"] = true
	for _, model := range models {
		list, _ := pw["models"].([]any)
		pw["models"] = upsertObjectInList(list, "id", model, map[string]any{"id": model})
	}
	res, err := writeJSONObject(path, obj)
	if err != nil || len(models) == 0 {
		return res, err
	}

	settingsPath := filepath.Join(filepath.Dir(path), "settings.json")
	settings, err := readJSONObject(settingsPath)
	if err != nil {
		return res, err
	}
	settings["defaultProvider"] = "polywire"
	settings["defaultModel"] = models[0]
	settingsRes, err := writeJSONObject(settingsPath, settings)
	return mergeAgentConfigResults(res, settingsRes), err
}

func shellQuoteValue(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
}

func upsertManagedBlock(raw []byte, start, end, body string) []byte {
	text := string(raw)
	block := start + "\n" + strings.TrimRight(body, "\n") + "\n" + end + "\n"
	startIdx := strings.Index(text, start)
	endIdx := strings.Index(text, end)
	if startIdx >= 0 && endIdx >= startIdx {
		endIdx += len(end)
		if endIdx < len(text) && text[endIdx] == '\r' {
			endIdx++
		}
		if endIdx < len(text) && text[endIdx] == '\n' {
			endIdx++
		}
		return []byte(text[:startIdx] + block + text[endIdx:])
	}
	if strings.TrimSpace(text) == "" {
		return []byte(block)
	}
	sep := "\n"
	if !strings.HasSuffix(text, "\n") {
		sep = "\n\n"
	}
	return []byte(text + sep + "\n" + block)
}

func appendMissingModels(models, existing []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(models)+len(existing))
	for _, id := range models {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range existing {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

var crushManagedModelRE = regexp.MustCompile(`(?m)^\s*model\s+add\s+'polywire/([^']+)'`)

func existingCrushModels(path string) []string {
	raw := string(mustReadFile(path))
	start := strings.Index(raw, "# >>> polywire >>>")
	end := strings.Index(raw, "# <<< polywire <<<")
	if start < 0 || end < start {
		return nil
	}
	var out []string
	for _, match := range crushManagedModelRE.FindAllStringSubmatch(raw[start:end], -1) {
		out = append(out, match[1])
	}
	return out
}

func existingGooseModels(path string) []string {
	obj, err := readJSONObject(path)
	if err != nil {
		return nil
	}
	var out []string
	if list, ok := obj["models"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, jsonString(m["name"]))
			}
		}
	}
	return out
}

func applyCrushConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	models = appendMissingModels(models, existingCrushModels(path))
	lines := []string{
		"provider add polywire --type completions --base-url " + shellQuoteValue(strings.TrimRight(base, "/")+"/v1") + " --api-key " + shellQuoteValue(key),
	}
	for _, model := range models {
		modelRef := "polywire/" + model
		lines = append(lines,
			"model add "+shellQuoteValue(modelRef)+" --name "+shellQuoteValue(model)+" --context-window 128000 --default-max-tokens 8192",
		)
	}
	if len(models) > 0 {
		lines = append(lines, "model large "+shellQuoteValue("polywire/"+models[0]))
	}
	out := upsertManagedBlock(mustReadFile(path), "# >>> polywire >>>", "# <<< polywire <<<", strings.Join(lines, "\n"))
	return agentcfg.WriteAtomic(path, out)
}

func applyQwenConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	obj, err := readJSONObject(path)
	if err != nil {
		return agentcfg.Result{}, err
	}
	providers := ensureJSONObject(obj, "modelProviders")
	for _, model := range models {
		list, _ := providers["openai"].([]any)
		entry := map[string]any{
			"id": model, "name": model, "baseUrl": strings.TrimRight(base, "/") + "/v1", "envKey": "POLYWIRE_API_KEY",
		}
		providers["openai"] = upsertObjectInList(list, "id", model, entry)
	}
	env := ensureJSONObject(obj, "env")
	env["POLYWIRE_API_KEY"] = key
	security := ensureJSONObject(obj, "security")
	auth := ensureJSONObject(security, "auth")
	auth["selectedType"] = "openai"
	if len(models) > 0 {
		modelCfg := ensureJSONObject(obj, "model")
		modelCfg["name"] = models[0]
	}
	return writeJSONObject(path, obj)
}

func applyKimiConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	raw := mustReadFile(path)
	var err error
	out := raw
	for k, v := range map[string]string{
		"type": "openai", "base_url": strings.TrimRight(base, "/") + "/v1", "api_key": key,
	} {
		out, _, err = agentcfg.UpsertTOMLSection(out, "providers.polywire", k, v)
		if err != nil {
			return agentcfg.Result{}, err
		}
	}
	if len(models) == 0 {
		return agentcfg.WriteAtomic(path, out)
	}
	defaultAlias := "polywire/" + models[0]
	out, _, err = agentcfg.UpsertTOMLSection(out, "", "default_model", defaultAlias)
	if err != nil {
		return agentcfg.Result{}, err
	}
	for _, model := range models {
		alias := "polywire/" + model
		encAlias, _ := json.Marshal(alias)
		modelSection := "models." + string(encAlias)
		for k, v := range map[string]string{"provider": "polywire", "model": model} {
			out, _, err = agentcfg.UpsertTOMLSection(out, modelSection, k, v)
			if err != nil {
				return agentcfg.Result{}, err
			}
		}
		for _, item := range [][2]string{
			{"max_context_size", "128000"},
			{"capabilities", `["tool_use"]`},
		} {
			out, _, err = agentcfg.UpsertTOMLSectionLiteral(out, modelSection, item[0], item[1])
			if err != nil {
				return agentcfg.Result{}, err
			}
		}
	}
	return agentcfg.WriteAtomic(path, out)
}

func applyAiderConfig(path, base, key, model string) (agentcfg.Result, error) {
	vars := map[string]string{
		"openai-api-base": strings.TrimRight(base, "/") + "/v1",
		"openai-api-key":  key,
		"model":           "openai/" + model,
	}
	out := upsertYAMLKeys(mustReadFile(path), []string{"openai-api-base", "openai-api-key", "model"}, vars)
	return agentcfg.WriteAtomic(path, out)
}

func applyContinueConfig(path, base, key string, models []string) (agentcfg.Result, error) {
	obj, err := readYAMLObject(path)
	if err != nil {
		return agentcfg.Result{}, err
	}
	if _, ok := obj["name"]; !ok {
		obj["name"] = "Local Config"
	}
	if _, ok := obj["version"]; !ok {
		obj["version"] = "1.0.0"
	}
	if _, ok := obj["schema"]; !ok {
		obj["schema"] = "v1"
	}
	for _, model := range models {
		list, _ := obj["models"].([]any)
		name := "Polywire: " + model
		entry := map[string]any{
			"name": name, "provider": "openai", "model": model,
			"apiBase": strings.TrimRight(base, "/") + "/v1", "apiKey": key,
			"useResponsesApi": false,
		}
		obj["models"] = upsertObjectInList(list, "name", name, entry)
	}
	return writeYAMLObject(path, obj)
}

func applyGeminiConfig(path, base, key, model string) (agentcfg.Result, error) {
	vars := map[string]string{
		"GOOGLE_GEMINI_BASE_URL": strings.TrimRight(base, "/"),
		"GEMINI_API_KEY":         key,
		"GEMINI_MODEL":           model,
	}
	out := upsertDotEnv(mustReadFile(path), []string{"GOOGLE_GEMINI_BASE_URL", "GEMINI_API_KEY", "GEMINI_MODEL"}, vars)
	res, err := agentcfg.WriteAtomic(path, out)
	if err != nil {
		return res, err
	}

	settingsPath := filepath.Join(filepath.Dir(path), "settings.json")
	settings, err := readJSONObject(settingsPath)
	if err != nil {
		return res, err
	}
	security := ensureJSONObject(settings, "security")
	auth := ensureJSONObject(security, "auth")
	auth["selectedType"] = "gemini-api-key"
	settingsRes, err := writeJSONObject(settingsPath, settings)
	res.BackedUp = res.BackedUp || settingsRes.BackedUp
	res.Changed = res.Changed || settingsRes.Changed
	if res.BackupPath == "" {
		res.BackupPath = settingsRes.BackupPath
	}
	return res, err
}

func applyGooseConfig(configDir, base, key string, models []string) (agentcfg.Result, string, error) {
	providerPath := filepath.Join(configDir, "custom_providers", "custom_polywire.json")
	models = appendMissingModels(models, existingGooseModels(providerPath))
	modelEntries := make([]any, 0, len(models))
	for _, model := range models {
		modelEntries = append(modelEntries, map[string]any{"name": model, "context_limit": 128000})
	}
	provider := map[string]any{
		"name": "custom_polywire", "engine": "openai", "display_name": "Polywire",
		"description": "Polywire local gateway", "api_key_env": "CUSTOM_POLYWIRE_API_KEY",
		"base_url":           strings.TrimRight(base, "/") + "/v1/chat/completions",
		"models":             modelEntries,
		"supports_streaming": true, "requires_auth": true,
	}
	providerOut, err := json.MarshalIndent(provider, "", "  ")
	if err != nil {
		return agentcfg.Result{}, "", err
	}
	providerOut = append(providerOut, '\n')
	res, err := agentcfg.WriteAtomic(providerPath, providerOut)
	if err != nil {
		return res, "", err
	}

	secretsPath := filepath.Join(configDir, "secrets.yaml")
	secretsOut := upsertYAMLKeys(mustReadFile(secretsPath), []string{"CUSTOM_POLYWIRE_API_KEY"}, map[string]string{"CUSTOM_POLYWIRE_API_KEY": key})
	secretsRes, err := agentcfg.WriteAtomic(secretsPath, secretsOut)
	if err != nil {
		return res, "", err
	}

	configPath := filepath.Join(configDir, "config.yaml")
	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0]
	}
	configOut := upsertYAMLKeys(mustReadFile(configPath), []string{"GOOSE_PROVIDER", "GOOSE_MODEL"}, map[string]string{
		"GOOSE_PROVIDER": "custom_polywire", "GOOSE_MODEL": defaultModel,
	})
	cfgRes, err := agentcfg.WriteAtomic(configPath, configOut)
	res = mergeAgentConfigResults(res, secretsRes, cfgRes)
	return res, providerPath, err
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
	opencodePath := opencodeConfigPath()
	piPath := filepath.Join(piAgentDir(), "models.json")
	crushPath := xdgAgentConfigPath("crush", "crushrc")
	qwenPath := agentConfigPath(".qwen", "settings.json")
	kimiPath := filepath.Join(kimiCodeHome(), "config.toml")
	aiderPath := agentConfigPath(".aider.conf.yml")
	continuePath := agentConfigPath(".continue", "config.yaml")
	geminiEnvPath := agentConfigPath(".gemini", ".env")
	gooseProviderPath := filepath.Join(gooseConfigDir(), "custom_providers", "custom_polywire.json")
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
			Agent: "opencode", Label: "OpenCode",
			Snippet:    "# 一键写入配置后直接运行\nopencode",
			Env:        map[string]string{},
			ConfigPath: displayPath(opencodePath), ApplyHint: "写入 OpenCode 全局 providers 配置并启用模型发现（自动备份）",
			Applied: opencodeApplied(opencodePath, base),
		},
		{
			Agent: "pi", Label: "Pi",
			Snippet:    "# 一键写入配置后直接运行\npi",
			Env:        map[string]string{},
			ConfigPath: displayPath(piPath), ApplyHint: "写入 Pi 的 models.json 自定义 OpenAI 兼容端点（自动备份）",
			Applied: piApplied(piPath, base),
		},
		{
			Agent: "aider", Label: "Aider",
			Snippet:    envShell("OPENAI_API_BASE", v1, "OPENAI_API_KEY", key) + "\naider --model openai/<模型>",
			Env:        map[string]string{"OPENAI_API_BASE": v1, "OPENAI_API_KEY": key},
			ConfigPath: displayPath(aiderPath), ApplyHint: "写入 Aider 的 ~/.aider.conf.yml（自动备份）",
			Applied: aiderApplied(aiderPath, base),
		},
		{
			Agent: "goose", Label: "Goose",
			Snippet:    "# 一键写入配置后直接运行\ngoose session start --provider custom_polywire",
			Env:        map[string]string{"CUSTOM_POLYWIRE_API_KEY": key},
			ConfigPath: displayPath(gooseProviderPath), ApplyHint: "写入 Goose custom provider、secrets.yaml 和默认模型（自动备份）",
			Applied: gooseApplied(gooseProviderPath, base),
		},
		{
			Agent: "crush", Label: "Crush",
			Snippet:    "# 一键写入配置后直接运行\ncrush",
			Env:        map[string]string{},
			ConfigPath: displayPath(crushPath), ApplyHint: "写入 Crush 的 crushrc 受管配置块并设为 large 模型（自动备份）",
			Applied: crushApplied(crushPath, base),
		},
		{
			Agent: "kimi", Label: "Kimi Code",
			Snippet:    "# 一键写入配置后直接运行\nkimi",
			Env:        map[string]string{},
			ConfigPath: displayPath(kimiPath), ApplyHint: "写入 Kimi Code 的 config.toml 并设为默认模型（自动备份）",
			Applied: kimiApplied(kimiPath, base),
		},
		{
			Agent: "qwen", Label: "Qwen Code",
			Snippet:    "# 一键写入配置后直接运行\nqwen",
			Env:        map[string]string{"POLYWIRE_API_KEY": key},
			ConfigPath: displayPath(qwenPath), ApplyHint: "写入 Qwen Code 的 settings.json 并设为默认模型（自动备份）",
			Applied: qwenApplied(qwenPath, base),
		},
		{
			Agent: "continue", Label: "Continue",
			Snippet:    "# 一键写入后在 VS Code / JetBrains 的 Continue 中选择 Polywire 模型",
			Env:        map[string]string{},
			ConfigPath: displayPath(continuePath), ApplyHint: "写入 Continue 的 config.yaml 并添加 Polywire 模型（自动备份）",
			Applied: continueApplied(continuePath, base),
		},
		{
			Agent: "gemini", Label: "Gemini CLI",
			Snippet:    envShell("GOOGLE_GEMINI_BASE_URL", base, "GEMINI_API_KEY", key, "GEMINI_MODEL", "<模型>") + "\ngemini",
			Env:        map[string]string{"GOOGLE_GEMINI_BASE_URL": base, "GEMINI_API_KEY": key, "GEMINI_MODEL": "<模型>"},
			ConfigPath: displayPath(geminiEnvPath), ApplyHint: "写入 ~/.gemini/.env 和 auth settings 的 Gemini CLI 网关配置（自动备份）",
			Applied: dotEnvApplied(geminiEnvPath, "GOOGLE_GEMINI_BASE_URL", base),
		},
		{
			Agent: "openai", Label: "OpenAI 兼容客户端",
			Snippet:   envShell("OPENAI_BASE_URL", v1, "OPENAI_API_KEY", key),
			Env:       map[string]string{"OPENAI_BASE_URL": v1, "OPENAI_API_KEY": key},
			ApplyHint: "适用于任意支持 OPENAI_BASE_URL 的 SDK 或 Agent（如 Cline、Roo Code、Cursor 等需在界面内填写）",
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
		"snippets": buildAgentSnippets(base, key), "apiKey": key, "models": s.agentModelCandidates(),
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
		Agent  string   `json:"agent"`
		Model  string   `json:"model"`
		Models []string `json:"models"`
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
	var modelsPath string
	modelIDs := s.requestedAgentModels(req.Model, req.Models)
	explicitModelSelection := strings.TrimSpace(req.Model) != "" || len(req.Models) > 0
	modelID := modelIDs[0]
	writeModelIDs := modelIDs
	if req.Agent == "opencode" || req.Agent == "aider" || req.Agent == "gemini" {
		writeModelIDs = modelIDs[:1]
	}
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
		if !explicitModelSelection {
			modelIDs[0] = s.pickAgentModelID(modelsPath, base)
			modelID = modelIDs[0]
		}
		res, err = s.applyJSONEnvConfig(path, base, key, nil, buddyEnvVars(base, key), nil)
		if err == nil {
			modelsRes, err = upsertCustomModelsJSON(modelsPath, base, key, writeModelIDs)
		}
	case "workbuddy":
		path = agentConfigPath(".workbuddy", "settings.json")
		modelsPath = agentConfigPath(".workbuddy", "models.json")
		if !explicitModelSelection {
			modelIDs[0] = s.pickAgentModelID(modelsPath, base)
			modelID = modelIDs[0]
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
			modelsRes, err = upsertCustomModelsJSON(modelsPath, base, key, writeModelIDs)
		}
	case "opencode":
		path = opencodeConfigPath()
		res, err = applyOpenCodeConfig(path, base, key, writeModelIDs)
	case "pi":
		path = filepath.Join(piAgentDir(), "models.json")
		res, err = applyPiConfig(path, base, key, writeModelIDs)
	case "aider":
		path = agentConfigPath(".aider.conf.yml")
		res, err = applyAiderConfig(path, base, key, modelID)
	case "goose":
		res, path, err = applyGooseConfig(gooseConfigDir(), base, key, writeModelIDs)
	case "crush":
		path = xdgAgentConfigPath("crush", "crushrc")
		res, err = applyCrushConfig(path, base, key, writeModelIDs)
	case "kimi":
		path = filepath.Join(kimiCodeHome(), "config.toml")
		res, err = applyKimiConfig(path, base, key, writeModelIDs)
	case "qwen":
		path = agentConfigPath(".qwen", "settings.json")
		res, err = applyQwenConfig(path, base, key, writeModelIDs)
	case "continue":
		path = agentConfigPath(".continue", "config.yaml")
		res, err = applyContinueConfig(path, base, key, writeModelIDs)
	case "gemini":
		path = agentConfigPath(".gemini", ".env")
		res, err = applyGeminiConfig(path, base, key, modelID)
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
	responseModelID := modelID
	responseModelIDs := writeModelIDs
	if req.Agent == "claude" || req.Agent == "codex" {
		responseModelID = ""
		responseModelIDs = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"applied": true, "path": res.Path, "backedUp": res.BackedUp,
		"backupPath": res.BackupPath, "changed": res.Changed,
		"modelsPath": modelsPath, "modelId": responseModelID, "modelIds": responseModelIDs,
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
	opencodePath := opencodeConfigPath()
	piPath := filepath.Join(piAgentDir(), "models.json")
	crushPath := xdgAgentConfigPath("crush", "crushrc")
	qwenPath := agentConfigPath(".qwen", "settings.json")
	kimiPath := filepath.Join(kimiCodeHome(), "config.toml")
	aiderPath := agentConfigPath(".aider.conf.yml")
	continuePath := agentConfigPath(".continue", "config.yaml")
	geminiEnvPath := agentConfigPath(".gemini", ".env")
	gooseProviderPath := filepath.Join(gooseConfigDir(), "custom_providers", "custom_polywire.json")
	writeJSON(w, http.StatusOK, map[string]any{
		"claude":    map[string]any{"path": displayPath(claudePath), "connected": jsonEnvApplied(claudePath, base, "ANTHROPIC_BASE_URL")},
		"codex":     map[string]any{"path": displayPath(codexPath), "connected": codexConfigApplied(codexPath, base)},
		"codebuddy": map[string]any{"path": displayPath(buddyModelsPath), "settingsPath": displayPath(buddyPath), "connected": jsonEnvApplied(buddyPath, base, "CODEBUDDY_BASE_URL", "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "OPENAI_API_BASE_URL") && modelsJSONApplied(buddyModelsPath, base)},
		"workbuddy": map[string]any{"path": displayPath(workBuddyModelsPath), "settingsPath": displayPath(workBuddyPath), "connected": jsonEnvApplied(workBuddyPath, base, "CODEBUDDY_BASE_URL") && modelsJSONApplied(workBuddyModelsPath, base)},
		"opencode":  map[string]any{"path": displayPath(opencodePath), "connected": opencodeApplied(opencodePath, base)},
		"pi":        map[string]any{"path": displayPath(piPath), "connected": piApplied(piPath, base)},
		"crush":     map[string]any{"path": displayPath(crushPath), "connected": crushApplied(crushPath, base)},
		"qwen":      map[string]any{"path": displayPath(qwenPath), "connected": qwenApplied(qwenPath, base)},
		"kimi":      map[string]any{"path": displayPath(kimiPath), "connected": kimiApplied(kimiPath, base)},
		"aider":     map[string]any{"path": displayPath(aiderPath), "connected": aiderApplied(aiderPath, base)},
		"goose":     map[string]any{"path": displayPath(gooseProviderPath), "connected": gooseApplied(gooseProviderPath, base)},
		"continue":  map[string]any{"path": displayPath(continuePath), "connected": continueApplied(continuePath, base)},
		"gemini":    map[string]any{"path": displayPath(geminiEnvPath), "connected": dotEnvApplied(geminiEnvPath, "GOOGLE_GEMINI_BASE_URL", base)},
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
