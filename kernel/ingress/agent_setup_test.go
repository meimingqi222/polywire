package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

func TestAgentSetupLosslessAndAllAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	// Pre-existing Claude config with unknown keys and unrelated env vars.
	claudeDir := filepath.Join(home, ".claude")
	_ = os.MkdirAll(claudeDir, 0o700)
	claudePath := filepath.Join(claudeDir, "settings.json")
	original := "{\n  \"permissions\": {\"allow\": [\"Read\"]},\n  \"env\": {\"KEEP\": \"yes\", \"ANTHROPIC_API_KEY\": \"sk-user\"},\n  \"model\": \"sonnet\"\n}\n"
	if err := os.WriteFile(claudePath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-existing Codex config with comments and unrelated sections.
	codexDir := filepath.Join(home, ".codex")
	_ = os.MkdirAll(codexDir, 0o700)
	codexPath := filepath.Join(codexDir, "config.toml")
	codexOrig := "# my config\nmodel = \"gpt-5\"\n\n[other]\nfoo = \"bar\"\n"
	if err := os.WriteFile(codexPath, []byte(codexOrig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-existing WorkBuddy config: old Polywire env keys plus an existing custom model.
	wbDir := filepath.Join(home, ".workbuddy")
	_ = os.MkdirAll(wbDir, 0o700)
	wbSettingsPath := filepath.Join(wbDir, "settings.json")
	wbSettingsOrig := `{"env":{"KEEP":"yes","ANTHROPIC_BASE_URL":"http://127.0.0.1:4141","ANTHROPIC_AUTH_TOKEN":"polywire-local","OPENAI_BASE_URL":"http://127.0.0.1:4141/v1","OPENAI_API_KEY":"polywire-local"},"model":"x"}`
	if err := os.WriteFile(wbSettingsPath, []byte(wbSettingsOrig), 0o600); err != nil {
		t.Fatal(err)
	}
	wbModelsPath := filepath.Join(wbDir, "models.json")
	wbModelsOrig := `[{"id":"kimi-k2.7-code","name":"kimi-k2.7-code","vendor":"Custom","url":"https://other.example/v1","apiKey":"other-key"}]`
	if err := os.WriteFile(wbModelsPath, []byte(wbModelsOrig), 0o600); err != nil {
		t.Fatal(err)
	}

	eng := dispatch.NewEngine(store.NewConnectionStore(""), pluginbus.NewRegistry(), nil)
	eng.Store.Upsert(store.ProviderConnection{
		ID: "conn-test", Enabled: true, Protocol: "openai-compatible",
		Models:      []store.ModelMapping{{PublicID: "test-model", UpstreamID: "test-model", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "k1", Value: "sk-test", Enabled: true, Status: store.StatusReady}},
	})
	srv := NewServer(eng, ServerConfig{Mode: "desktop"})

	// Snippets must include all agents.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/client-snippets", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("snippets: %d %s", rec.Code, rec.Body.String())
	}
	var snips struct {
		Snippets []agentSnippet `json:"snippets"`
		Models   []string       `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snips); err != nil {
		t.Fatal(err)
	}
	if len(snips.Models) == 0 || snips.Models[0] != "test-model" {
		t.Fatalf("snippets missing available models: %+v", snips.Models)
	}
	got := map[string]bool{}
	for _, s := range snips.Snippets {
		got[s.Agent] = true
	}
	for _, want := range []string{"claude", "codex", "codebuddy", "workbuddy", "opencode", "pi", "aider", "goose", "crush", "kimi", "qwen", "continue", "gemini", "openai"} {
		if !got[want] {
			t.Fatalf("missing agent %q: %v", want, got)
		}
	}
	for _, s := range snips.Snippets {
		if s.Agent == "workbuddy" {
			if !strings.Contains(s.Snippet, "CODEBUDDY_BASE_URL") || strings.Contains(s.Snippet, "ANTHROPIC_BASE_URL") {
				t.Fatalf("WorkBuddy snippet must use CODEBUDDY_* env names: %s", s.Snippet)
			}
			if s.Env["CODEBUDDY_BASE_URL"] == "" || s.Env["CODEBUDDY_AUTH_TOKEN"] == "" || s.Env["CODEBUDDY_API_KEY"] == "" {
				t.Fatalf("WorkBuddy env missing CODEBUDDY_* keys: %+v", s.Env)
			}
		}
	}

	for _, agent := range []string{"claude", "codex", "codebuddy", "workbuddy"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/client-setup/apply", strings.NewReader(`{"agent":"`+agent+`"}`))
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("apply %s: %d %s", agent, res.Code, res.Body.String())
		}
		var out struct {
			BackedUp   bool   `json:"backedUp"`
			BackupPath string `json:"backupPath"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &out)
		if agent == "claude" || agent == "codex" || agent == "workbuddy" {
			if !out.BackedUp || out.BackupPath == "" {
				t.Fatalf("apply %s did not back up existing file: %+v", agent, out)
			}
		}
	}

	claudeAfter, _ := os.ReadFile(claudePath)
	for _, want := range []string{"\"permissions\": {\"allow\": [\"Read\"]}", "\"model\": \"sonnet\"", "\"KEEP\":\"yes\"", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"} {
		if !strings.Contains(string(claudeAfter), want) {
			t.Fatalf("claude config lost %q: %s", want, string(claudeAfter))
		}
	}
	if strings.Contains(string(claudeAfter), "ANTHROPIC_API_KEY") {
		t.Fatalf("conflicting ANTHROPIC_API_KEY still present: %s", string(claudeAfter))
	}
	codexAfter, _ := os.ReadFile(codexPath)
	for _, want := range []string{"# my config", "model = \"gpt-5\"", "[other]\nfoo = \"bar\"", "[model_providers.polywire]", "base_url"} {
		if !strings.Contains(string(codexAfter), want) {
			t.Fatalf("codex config lost %q: %s", want, string(codexAfter))
		}
	}
	if !strings.Contains(string(codexAfter), "model_provider = \"polywire\"") {
		t.Fatalf("codex config missing top-level model_provider: %s", string(codexAfter))
	}
	if strings.Contains(string(codexAfter), "\n[]\n") {
		t.Fatalf("codex config contains invalid empty section: %s", string(codexAfter))
	}
	// Backup must contain original bytes.
	entries, _ := os.ReadDir(claudeDir)
	foundBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "settings.json.bak-polywire-") {
			b, _ := os.ReadFile(filepath.Join(claudeDir, e.Name()))
			if string(b) == original {
				foundBackup = true
			}
		}
	}
	if !foundBackup {
		t.Fatal("original Claude config not found in backup")
	}

	// WorkBuddy settings.json must now contain CODEBUDDY_* keys and old
	// Polywire-injected ANTHROPIC/OPENAI keys must be cleaned up.
	wbAfter, _ := os.ReadFile(wbSettingsPath)
	for _, want := range []string{"\"KEEP\":\"yes\"", "\"model\":\"x\"", "CODEBUDDY_BASE_URL", "CODEBUDDY_AUTH_TOKEN", "CODEBUDDY_API_KEY"} {
		if !strings.Contains(string(wbAfter), want) {
			t.Fatalf("WorkBuddy settings lost %q: %s", want, string(wbAfter))
		}
	}
	for _, gone := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "OPENAI_BASE_URL", "OPENAI_API_KEY"} {
		if strings.Contains(string(wbAfter), gone) {
			t.Fatalf("old Polywire key %q still present in WorkBuddy settings: %s", gone, string(wbAfter))
		}
	}

	// WorkBuddy models.json must keep the existing custom model and add Polywire's.
	wbModelsAfter, _ := os.ReadFile(wbModelsPath)
	var wbRoot struct {
		Models          []map[string]any `json:"models"`
		AvailableModels []string         `json:"availableModels"`
	}
	if err := json.Unmarshal(wbModelsAfter, &wbRoot); err != nil {
		t.Fatalf("WorkBuddy models.json invalid: %v: %s", err, string(wbModelsAfter))
	}
	var sawExisting, sawPolywire bool
	for _, m := range wbRoot.Models {
		id, _ := m["id"].(string)
		if id == "kimi-k2.7-code" && m["url"] == "https://other.example/v1" {
			sawExisting = true
		}
		if id == "test-model" && m["url"] == "http://127.0.0.1:4141/v1" && m["vendor"] == "Polywire" {
			sawPolywire = true
		}
	}
	if !sawExisting || !sawPolywire {
		t.Fatalf("WorkBuddy models.json missing expected entries: %s", string(wbModelsAfter))
	}
	avail := map[string]bool{}
	for _, id := range wbRoot.AvailableModels {
		avail[id] = true
	}
	if !avail["kimi-k2.7-code"] || !avail["test-model"] {
		t.Fatalf("WorkBuddy models.json availableModels missing entries: %s", string(wbModelsAfter))
	}

	// Explicit model selection from the homepage must be written instead of the auto-picked one.
	selectReq := httptest.NewRequest(http.MethodPost, "/api/v1/client-setup/apply", strings.NewReader(`{"agent":"workbuddy","model":"chosen-model","models":["chosen-model","second-model"]}`))
	selectRes := httptest.NewRecorder()
	srv.ServeHTTP(selectRes, selectReq)
	if selectRes.Code != http.StatusOK {
		t.Fatalf("apply workbuddy with chosen model: %d %s", selectRes.Code, selectRes.Body.String())
	}
	wbModelsAfter2, _ := os.ReadFile(wbModelsPath)
	var wbRoot2 struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(wbModelsAfter2, &wbRoot2); err != nil {
		t.Fatalf("WorkBuddy models.json invalid after model override: %v: %s", err, string(wbModelsAfter2))
	}
	foundChosen := false
	for _, m := range wbRoot2.Models {
		if m["id"] == "chosen-model" && m["url"] == "http://127.0.0.1:4141/v1" && m["vendor"] == "Polywire" {
			foundChosen = true
		}
	}
	if !foundChosen {
		t.Fatalf("WorkBuddy models.json did not use chosen model id: %s", string(wbModelsAfter2))
	}
	foundSecond := false
	for _, m := range wbRoot2.Models {
		if m["id"] == "second-model" && m["url"] == "http://127.0.0.1:4141/v1" && m["vendor"] == "Polywire" {
			foundSecond = true
		}
	}
	if !foundSecond {
		t.Fatalf("WorkBuddy models.json did not write additional selected model: %s", string(wbModelsAfter2))
	}
}

func TestApplyAdditionalAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	xdg := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", xdg)

	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	opencodePath := filepath.Join(xdg, "opencode", "opencode.jsonc")
	write(opencodePath, "{\n  // user comment\n  \"theme\": \"dark\",\n  \"providers\": {},\n}\n")
	piPath := filepath.Join(home, ".pi", "agent", "models.json")
	write(piPath, `{"providers":{"other":{"baseUrl":"https://other.example/v1"}}}`)
	aiderPath := filepath.Join(home, ".aider.conf.yml")
	write(aiderPath, "# keep me\neditor: vim\n")
	crushPath := filepath.Join(xdg, "crush", "crushrc")
	write(crushPath, "# user config\noption theme dark\n")
	kimiPath := filepath.Join(home, ".kimi-code", "config.toml")
	write(kimiPath, "# kimi\n[other]\nfoo = \"bar\"\n")
	qwenPath := filepath.Join(home, ".qwen", "settings.json")
	write(qwenPath, `{"theme":"dark"}`)
	continuePath := filepath.Join(home, ".continue", "config.yaml")
	write(continuePath, "name: My Config\nversion: 1.0.0\nschema: v1\nmodels:\n  - name: Existing\n    provider: ollama\n    model: llama3\n")
	geminiEnvPath := filepath.Join(home, ".gemini", ".env")
	write(geminiEnvPath, "OTHER=value\n")
	write(filepath.Join(home, ".gemini", "settings.json"), `{"theme":"dark"}`)

	eng := dispatch.NewEngine(store.NewConnectionStore(""), pluginbus.NewRegistry(), nil)
	eng.Store.Upsert(store.ProviderConnection{
		ID: "conn-test", Enabled: true, Protocol: "openai-compatible",
		Models:      []store.ModelMapping{{PublicID: "test-model", UpstreamID: "test-model", Endpoints: []string{"chat"}, Enabled: true}},
		Credentials: []store.ApiCredential{{ID: "k1", Value: "sk-test", Enabled: true, Status: store.StatusReady}},
	})
	srv := NewServer(eng, ServerConfig{Mode: "desktop"})

	for _, agent := range []string{"opencode", "pi", "aider", "goose", "crush", "kimi", "qwen", "continue", "gemini"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/client-setup/apply", strings.NewReader(`{"agent":"`+agent+`","model":"test-model","models":["test-model","second-model"]}`))
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("apply %s: %d %s", agent, res.Code, res.Body.String())
		}
		var applied struct {
			ModelID  string   `json:"modelId"`
			ModelIDs []string `json:"modelIds"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &applied); err != nil {
			t.Fatal(err)
		}
		wantCount := 2
		if agent == "opencode" || agent == "aider" || agent == "gemini" {
			wantCount = 1
		}
		if applied.ModelID != "test-model" || len(applied.ModelIDs) != wantCount {
			t.Fatalf("apply %s returned wrong models: %+v", agent, applied)
		}
	}

	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(b)
	}

	opencode := read(opencodePath)
	for _, want := range []string{`"theme": "dark"`, `"providers"`, `"polywire"`, `"baseURL": "http://127.0.0.1:4141/v1"`, `"model": "polywire/test-model"`, `"test-model"`} {
		if !strings.Contains(opencode, want) {
			t.Fatalf("opencode missing %q: %s", want, opencode)
		}
	}
	if !strings.Contains(opencode, "user comment") {
		t.Fatalf("opencode rewrite should preserve JSONC comments: %s", opencode)
	}

	pi := read(piPath)
	for _, want := range []string{"other.example", `"polywire"`, `"api": "openai-completions"`, `"test-model"`, `"second-model"`} {
		if !strings.Contains(pi, want) {
			t.Fatalf("pi missing %q: %s", want, pi)
		}
	}

	piSettings := read(filepath.Join(home, ".pi", "agent", "settings.json"))
	if !strings.Contains(piSettings, `"defaultProvider": "polywire"`) || !strings.Contains(piSettings, `"defaultModel": "test-model"`) {
		t.Fatalf("pi settings missing default model: %s", piSettings)
	}

	aider := read(aiderPath)
	for _, want := range []string{"# keep me", "editor: vim", `openai-api-base: "http://127.0.0.1:4141/v1"`, `model: "openai/test-model"`} {
		if !strings.Contains(aider, want) {
			t.Fatalf("aider missing %q: %s", want, aider)
		}
	}

	gooseProvider := read(filepath.Join(xdg, "goose", "custom_providers", "custom_polywire.json"))
	for _, want := range []string{"custom_polywire", "http://127.0.0.1:4141/v1/chat/completions", "test-model", "second-model"} {
		if !strings.Contains(gooseProvider, want) {
			t.Fatalf("goose provider missing %q: %s", want, gooseProvider)
		}
	}
	gooseConfig := read(filepath.Join(xdg, "goose", "config.yaml"))
	if !strings.Contains(gooseConfig, `GOOSE_PROVIDER: "custom_polywire"`) || !strings.Contains(gooseConfig, `GOOSE_MODEL: "test-model"`) {
		t.Fatalf("goose config missing defaults: %s", gooseConfig)
	}
	gooseSecrets := read(filepath.Join(xdg, "goose", "secrets.yaml"))
	if !strings.Contains(gooseSecrets, "CUSTOM_POLYWIRE_API_KEY") {
		t.Fatalf("goose secrets missing key: %s", gooseSecrets)
	}

	crush := read(crushPath)
	for _, want := range []string{"# user config", "option theme dark", "# >>> polywire >>>", "provider add polywire", "model large 'polywire/test-model'", "model add 'polywire/second-model'"} {
		if !strings.Contains(crush, want) {
			t.Fatalf("crush missing %q: %s", want, crush)
		}
	}

	kimi := read(kimiPath)
	for _, want := range []string{"# kimi", "[other]", `default_model = "polywire/test-model"`, "[providers.polywire]", `base_url = "http://127.0.0.1:4141/v1"`, `[models."polywire/test-model"]`, `model = "test-model"`, `[models."polywire/second-model"]`, "max_context_size = 128000", `capabilities = ["tool_use"]`} {
		if !strings.Contains(kimi, want) {
			t.Fatalf("kimi missing %q: %s", want, kimi)
		}
	}

	qwen := read(qwenPath)
	for _, want := range []string{`"theme": "dark"`, `"modelProviders"`, `"baseUrl": "http://127.0.0.1:4141/v1"`, `"POLYWIRE_API_KEY"`, `"selectedType": "openai"`, `"second-model"`} {
		if !strings.Contains(qwen, want) {
			t.Fatalf("qwen missing %q: %s", want, qwen)
		}
	}

	cont := read(continuePath)
	for _, want := range []string{"name: My Config", "provider: ollama", "name: 'Polywire: test-model'", "provider: openai", "apiBase: http://127.0.0.1:4141/v1", "model: test-model", "useResponsesApi: false", "second-model"} {
		if !strings.Contains(cont, want) {
			t.Fatalf("continue missing %q: %s", want, cont)
		}
	}

	geminiEnv := read(geminiEnvPath)
	for _, want := range []string{"OTHER=value", "GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:4141", "GEMINI_API_KEY=", "GEMINI_MODEL=test-model"} {
		if !strings.Contains(geminiEnv, want) {
			t.Fatalf("gemini env missing %q: %s", want, geminiEnv)
		}
	}
	geminiSettings := read(filepath.Join(home, ".gemini", "settings.json"))
	if !strings.Contains(geminiSettings, `"theme": "dark"`) || !strings.Contains(geminiSettings, `"selectedType": "gemini-api-key"`) {
		t.Fatalf("gemini settings missing auth selection: %s", geminiSettings)
	}

	// Re-applying the executable Crush config must update the managed block rather
	// than appending a duplicate one.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/client-setup/apply", strings.NewReader(`{"agent":"crush","model":"test-model"}`))
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("reapply crush: %d %s", res.Code, res.Body.String())
	}
	crushAgain := read(crushPath)
	if strings.Count(crushAgain, "# >>> polywire >>>") != 1 {
		t.Fatalf("crush managed block duplicated: %s", crushAgain)
	}
	if !strings.Contains(crushAgain, "model add 'polywire/second-model'") {
		t.Fatalf("crush rewrite dropped previously written additive model: %s", crushAgain)
	}
}

func TestStripJSONC(t *testing.T) {
	raw := []byte("{\n  // comment with https://example.com\n  \"url\": \"https://example.com//not-comment\",\n  /* block\n     comment */\n  \"arr\": [1,2,],\n}\n")
	var out map[string]any
	if err := json.Unmarshal(stripJSONC(raw), &out); err != nil {
		t.Fatalf("strip jsonc: %v\n%s", err, string(stripJSONC(raw)))
	}
	if out["url"] != "https://example.com//not-comment" {
		t.Fatalf("string content changed: %#v", out)
	}
}
