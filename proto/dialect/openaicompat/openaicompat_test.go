package openaicompat_test

import (
	"encoding/json"
	"testing"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/openaicompat"
	"github.com/meimingqi222/polywire/proto/ir"
)

func transform(t *testing.T, input map[string]any) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	outBytes, _, err := openaicompat.New().TransformRequest(dialect.Context{}, ir.WireChat, raw)
	if err != nil {
		t.Fatalf("TransformRequest failed: %v", err)
	}
	var out struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(outBytes, &out); err != nil {
		t.Fatal(err)
	}
	return out.Messages
}

func TestNormalizeMergesConsecutiveAssistantToolCalls(t *testing.T) {
	msgs := transform(t, map[string]any{
		"model": "deepseek-v3",
		"messages": []any{
			map[string]any{"role": "user", "content": "run"},
			map[string]any{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a", "arguments": "{}"}}},
			},
			map[string]any{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "b", "arguments": "{}"}}},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
			map[string]any{"role": "tool", "tool_call_id": "c2", "content": "r2"},
		},
	})
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages after assistant merge, got %d: %+v", len(msgs), msgs)
	}
	tcs, _ := msgs[1]["tool_calls"].([]any)
	if len(tcs) != 2 {
		t.Fatalf("expected 2 merged tool_calls, got %+v", msgs[1])
	}
}

func TestNormalizeRepacksInterleavedUserBeforeFirstToolAndOrphanBeforeValidTool(t *testing.T) {
	msgs := transform(t, map[string]any{
		"model": "deepseek-v3",
		"messages": []any{
			map[string]any{"role": "user", "content": "go"},
			map[string]any{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a", "arguments": "{}"}}},
			},
			map[string]any{"role": "user", "content": "interleaved notice before first tool"},
			map[string]any{"role": "tool", "tool_call_id": "orphan_id", "content": "stray"},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "duplicate r1"},
		},
	})
	// Expected: [user("go"), assistant(c1), tool(c1), user("interleaved...")] — orphan & duplicate both pruned!
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[2]["role"] != "tool" || msgs[2]["tool_call_id"] != "c1" || msgs[2]["content"] != "r1" {
		t.Fatalf("expected repacked single tool(c1) right after assistant, got: %+v", msgs[2])
	}
	if msgs[3]["role"] != "user" {
		t.Fatalf("expected interleaved user moved after tool group, got: %+v", msgs[3])
	}
}

func TestNormalizeBidirectionalSymmetricPruneAndPostPruneNullFill(t *testing.T) {
	// Case 1: assistant calls [c1, c2] but only tool(c1) exists -> c2 MUST be pruned from assistant.tool_calls
	// Case 2: assistant2 calls [orphan_only] with content: null -> tool_calls deleted AND content becomes "" (not null!)
	// Case 3: reused ID "c1" in turn 2 with NO matching tool result -> turn 2's c1 MUST be pruned even though turn 1 had tool(c1)
	msgs := transform(t, map[string]any{
		"model": "deepseek-v3",
		"messages": []any{
			map[string]any{"role": "user", "content": "turn 1"},
			map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{
					map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a", "arguments": "{}"}},
					map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "b", "arguments": "{}"}},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
			map[string]any{"role": "user", "content": "turn 2"},
			map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{
					map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a", "arguments": "{}"}},
					map[string]any{"id": "orphan_only", "type": "function", "function": map[string]any{"name": "x", "arguments": "{}"}},
				},
			},
			map[string]any{"role": "user", "content": "turn 3"},
		},
	})

	if len(msgs) != 6 {
		t.Fatalf("expected 6 messages, got %d: %+v", len(msgs), msgs)
	}
	// Turn 1 assistant keeps ONLY c1
	t1Calls, _ := msgs[1]["tool_calls"].([]any)
	if len(t1Calls) != 1 || t1Calls[0].(map[string]any)["id"] != "c1" {
		t.Fatalf("turn 1 assistant should have symmetrically pruned unmatched c2, got: %+v", msgs[1])
	}
	// Turn 2 assistant had ALL tool_calls pruned (even reused "c1"), tool_calls deleted, and content filled to ""!
	if _, stillHas := msgs[4]["tool_calls"]; stillHas {
		t.Fatalf("turn 2 assistant should have deleted unmatched tool_calls, got: %+v", msgs[4])
	}
	if msgs[4]["content"] != "" {
		t.Fatalf("turn 2 assistant content should be filled to \"\" after pruning all tool_calls, got: %#v", msgs[4]["content"])
	}
}
