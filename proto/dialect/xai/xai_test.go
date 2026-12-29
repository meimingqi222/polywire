package xai_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/geminischema"
	"github.com/meimingqi222/polywire/proto/dialect/xai"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

func TestXAIDialectNamespaceAndEncryptedReasoning(t *testing.T) {
	// Generate a high-entropy valid encrypted blob (64 random bytes -> unpadded base64)
	rnd := make([]byte, 64)
	_, _ = rand.Read(rnd)
	validEnc := base64.RawStdEncoding.EncodeToString(rnd)

	if !xai.IsValidEncryptedContent(validEnc) {
		t.Fatalf("expected random 64-byte raw base64 to pass validation")
	}
	if xai.IsValidEncryptedContent("gAAAAABk_fernet_token_not_xai_blob_000000000000000") {
		t.Fatalf("expected Fernet prefix rejected")
	}
	if xai.IsValidEncryptedContent("claude#cached_blob_00000000000000000000000000000000") {
		t.Fatalf("expected foreign cache prefix rejected")
	}

	d := xai.Dialect{SupportsReasoningEffort: func(string) bool { return false }}
	raw := []byte(`{
		"model": "grok-4",
		"stop": ["END"],
		"reasoning": {"effort": "high"},
		"tools": [
			{"type": "namespace", "name": "git", "tools": [{"type": "function", "name": "status", "parameters": {"type": "object"}}]}
		],
		"tool_choice": {"type": "function", "namespace": "git", "name": "status"},
		"input": [
			{"type": "reasoning", "summary": [{"type": "summary_text", "text": "a"}], "encrypted_content": "bad_low_entropy"},
			{"type": "reasoning", "summary": [{"type": "summary_text", "text": "b"}]},
			{"type": "function_call", "call_id": "c1", "namespace": "git", "name": "status", "arguments": "{}"}
		]
	}`)

	out, st, err := d.TransformRequest(dialect.Context{Model: "grok-4"}, ir.WireResponses, raw)
	if err != nil {
		t.Fatalf("transform request failed: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if _, hasStop := m["stop"]; hasStop {
		t.Fatalf("stop must be stripped")
	}
	if _, hasReasoning := m["reasoning"]; hasReasoning {
		t.Fatalf("unsupported reasoning.effort should drop empty reasoning object")
	}
	tools := m["tools"].([]any)
	if tools[0].(map[string]any)["name"] != "git__status" {
		t.Fatalf("expected flattened tool name git__status, got %+v", tools[0])
	}
	// Adjacent reasoning items should be merged and invalid encrypted_content stripped
	input := m["input"].([]any)
	if len(input) != 2 {
		t.Fatalf("expected 2 input items after merging adjacent reasoning summaries, got %d", len(input))
	}
	r0 := input[0].(map[string]any)
	if _, hasEnc := r0["encrypted_content"]; hasEnc {
		t.Fatalf("invalid encrypted_content should be stripped")
	}
	if len(r0["summary"].([]any)) != 2 {
		t.Fatalf("expected merged summary length 2, got %+v", r0["summary"])
	}

	// Stream restoration brings git__status back to namespace:"git", name:"status"
	tx := d.WrapStream(st, ir.WireResponses)
	frames, err := tx.Transform(wire.SSEFrame{
		Data: []byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"c2","name":"git__status","arguments":"{}"}}`),
	})
	if err != nil {
		t.Fatalf("stream restore failed: %v", err)
	}
	var restored map[string]any
	_ = json.Unmarshal(frames[0].Data, &restored)
	item := restored["item"].(map[string]any)
	if item["namespace"] != "git" || item["name"] != "status" {
		t.Fatalf("namespace restore failed: %+v", item)
	}

	// Custom tool inside namespace flattens and restores too
	customRaw := []byte(`{
		"model": "grok-4",
		"tools": [{"type": "namespace", "name": "code", "tools": [{"type": "custom", "name": "exec"}]}],
		"tool_choice": {"type": "custom", "namespace": "code", "name": "exec"},
		"input": [{"type": "custom_tool_call", "call_id": "c3", "namespace": "code", "name": "exec", "input": "1+1"}]
	}`)
	cOut, cSt, err := d.TransformRequest(dialect.Context{Model: "grok-4"}, ir.WireResponses, customRaw)
	if err != nil {
		t.Fatal(err)
	}
	var cm map[string]any
	_ = json.Unmarshal(cOut, &cm)
	if cm["tool_choice"].(map[string]any)["name"] != "code__exec" || cm["input"].([]any)[0].(map[string]any)["name"] != "code__exec" {
		t.Fatalf("xai custom tool namespace flattening failed: %s", string(cOut))
	}
	cFrames, err := d.WrapStream(cSt, ir.WireResponses).Transform(wire.SSEFrame{
		Data: []byte(`{"type":"response.output_item.done","item":{"type":"custom_tool_call","call_id":"c4","name":"code__exec","input":"2+2"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var cRestored map[string]any
	_ = json.Unmarshal(cFrames[0].Data, &cRestored)
	cItem := cRestored["item"].(map[string]any)
	if cItem["namespace"] != "code" || cItem["name"] != "exec" {
		t.Fatalf("xai custom_tool_call namespace restore failed: %+v", cItem)
	}
}

func TestGeminiSchemaCleaner(t *testing.T) {
	schema := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$defs": map[string]any{
			"Tag": map[string]any{"type": "string", "minLength": 2},
		},
		"type": "object",
		"properties": map[string]any{
			"mode": map[string]any{"const": "fast"},
			"tag":  map[string]any{"$ref": "#/$defs/Tag"},
			"opt":  map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			"list": map[string]any{"type": "array"},
		},
		"required":             []any{"mode", "ghost_missing_prop"},
		"additionalProperties": false,
		"x-internal":           true,
	}
	cleaned := geminischema.Clean(schema, geminischema.DefaultGeminiOptions())
	if _, has := cleaned["$schema"]; has {
		t.Fatalf("$schema must be stripped")
	}
	if _, has := cleaned["x-internal"]; has {
		t.Fatalf("x-* keys must be stripped")
	}
	props := cleaned["properties"].(map[string]any)
	mode := props["mode"].(map[string]any)
	if len(mode["enum"].([]any)) != 1 || mode["enum"].([]any)[0] != "fast" {
		t.Fatalf("const not converted to enum: %+v", mode)
	}
	tag := props["tag"].(map[string]any)
	if tag["type"] != "string" || tag["description"] == nil {
		t.Fatalf("$ref not inlined with constraint hint: %+v", tag)
	}
	opt := props["opt"].(map[string]any)
	if opt["type"] != "string" || opt["nullable"] != true {
		t.Fatalf("anyOf nullable not flattened: %+v", opt)
	}
	list := props["list"].(map[string]any)
	if list["items"] == nil {
		t.Fatalf("missing array items not added")
	}
	req := cleaned["required"].([]any)
	if len(req) != 1 || req[0] != "mode" {
		t.Fatalf("ghost required field not cleaned: %+v", req)
	}
}
