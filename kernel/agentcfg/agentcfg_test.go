package agentcfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONDocumentPreservesUnknownKeys(t *testing.T) {
	raw := []byte("{\n  \"permissions\": {\"allow\": [\"Read\", \"Write\"]},\n  \"env\": {\"KEEP\": \"1\", \"ANTHROPIC_BASE_URL\": \"http://old\"},\n  \"model\": \"sonnet\"\n}\n")
	doc, err := ParseJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.SetEnvVar("ANTHROPIC_BASE_URL", "http://127.0.0.1:4141"); err != nil {
		t.Fatal(err)
	}
	if err := doc.SetEnvVar("ANTHROPIC_AUTH_TOKEN", "pw_secret"); err != nil {
		t.Fatal(err)
	}
	if err := doc.DeleteEnvVar("ANTHROPIC_API_KEY"); err != nil {
		t.Fatal(err)
	}
	out := string(doc.Bytes())
	if !strings.Contains(out, "\"permissions\": {\"allow\": [\"Read\", \"Write\"]}") || !strings.Contains(out, "\"model\": \"sonnet\"") || !strings.Contains(out, "\"KEEP\":\"1\"") {
		t.Fatalf("unrelated keys lost: %s", out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("invalid JSON output: %s", out)
	}
	if got, ok := doc.GetEnvVar("ANTHROPIC_AUTH_TOKEN"); !ok || got != "pw_secret" {
		t.Fatalf("missing token: %q %v", got, ok)
	}
}

func TestWriteAtomicBackupAndIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("{\"env\":{}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := WriteAtomic(path, []byte("{\"env\":{\"A\":\"1\"}}\n"))
	if err != nil || !res.BackedUp || !res.Changed || res.BackupPath == "" {
		t.Fatalf("first write: %+v %v", res, err)
	}
	bak, err := os.ReadFile(res.BackupPath)
	if err != nil || string(bak) != "{\"env\":{}}\n" {
		t.Fatalf("backup mismatch: %q %v", string(bak), err)
	}
	res2, err := WriteAtomic(path, []byte("{\"env\":{\"A\":\"1\"}}\n"))
	if err != nil || res2.Changed || res2.BackedUp {
		t.Fatalf("idempotent write: %+v %v", res2, err)
	}
}

func TestUpsertTOMLSectionPreservesComments(t *testing.T) {
	raw := []byte("# header\nmodel = \"old\"\n\n[model_providers.polywire]\nname = \"Old\"\nbase_url = \"http://old/v1\"\n\n[other]\nkey = \"value\"\n")
	out, changed, err := UpsertTOMLSection(raw, "model_providers.polywire", "base_url", "http://127.0.0.1:4141/v1")
	if err != nil || !changed {
		t.Fatalf("upsert: %v changed=%v", err, changed)
	}
	s := string(out)
	if !strings.Contains(s, "# header") || !strings.Contains(s, "name = \"Old\"") || !strings.Contains(s, "[other]\nkey = \"value\"") {
		t.Fatalf("lost content: %s", s)
	}
	if !strings.Contains(s, "base_url = \"http://127.0.0.1:4141/v1\"") {
		t.Fatalf("did not update base_url: %s", s)
	}
	if _, changed2, err := UpsertTOMLSection(out, "model_providers.polywire", "base_url", "http://127.0.0.1:4141/v1"); err != nil || changed2 {
		t.Fatalf("expected idempotent, got changed=%v err=%v", changed2, err)
	}
}

func TestUpsertTOMLTopLevelKeyDoesNotCreateEmptySection(t *testing.T) {
	raw := []byte("model = \"gpt-6\"\n\n[desktop]\nenabled = true\n")
	out, changed, err := UpsertTOMLSection(raw, "", "model_provider", "polywire")
	if err != nil || !changed {
		t.Fatalf("upsert top-level: %v changed=%v", err, changed)
	}
	s := string(out)
	if strings.Contains(s, "[]") {
		t.Fatalf("top-level upsert must not create an empty [] section: %s", s)
	}
	if !strings.Contains(s, "model_provider = \"polywire\"\n\n[desktop]") {
		t.Fatalf("top-level key not inserted before first section: %s", s)
	}
	if _, changed2, err := UpsertTOMLSection(out, "", "model_provider", "polywire"); err != nil || changed2 {
		t.Fatalf("expected idempotent top-level upsert, changed=%v err=%v", changed2, err)
	}
	out2, changed3, err := UpsertTOMLSection(out, "", "model_provider", "other")
	if err != nil || !changed3 || !strings.Contains(string(out2), "model_provider = \"other\"") {
		t.Fatalf("top-level key update failed: changed=%v err=%v out=%s", changed3, err, string(out2))
	}
	if strings.Count(string(out2), "model_provider =") != 1 {
		t.Fatalf("top-level key duplicated: %s", string(out2))
	}
}

func TestUpsertTOMLSectionStopsAtArrayTableHeader(t *testing.T) {
	raw := []byte("[model_providers.polywire]\nname = \"Polywire\"\n\n[[profiles]]\nname = \"p1\"\n")
	out, _, err := UpsertTOMLSection(raw, "model_providers.polywire", "base_url", "http://127.0.0.1:4141/v1")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "base_url = \"http://127.0.0.1:4141/v1\"\n\n[[profiles]]") {
		t.Fatalf("key inserted into wrong section: %s", s)
	}
}
