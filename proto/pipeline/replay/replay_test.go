package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline/replay"
	"github.com/meimingqi222/polywire/proto/wire"
)

func TestResponsesToolReplayEndToEndAndTamperCheck(t *testing.T) {
	ctx := context.Background()
	store := replay.NewMemoryStore(64, 1024*1024)
	scope := "user1|conn1|gpt-5"

	// Turn 1: upstream Responses emits encrypted reasoning + function_call
	turn1 := replay.NewResponsesToolReplay(store, scope)
	upstreamResp := []byte(`{
		"id": "resp_1",
		"status": "completed",
		"output": [
			{"type": "reasoning", "id": "rs_1", "encrypted_content": "enc_secret_blob", "summary": [{"type": "summary_text", "text": "thinking"}]},
			{"type": "function_call", "id": "fc_1", "call_id": "call_orig_99", "name": "lookup", "arguments": "{\"q\":\"polywire\"}"}
		]
	}`)
	carriedBytes, err := turn1.WrapResult(ctx, upstreamResp)
	if err != nil {
		t.Fatalf("wrap result failed: %v", err)
	}
	var carried map[string]any
	_ = json.Unmarshal(carriedBytes, &carried)
	fc := carried["output"].([]any)[1].(map[string]any)
	carriedID := fc["call_id"].(string)
	if carriedID == "call_orig_99" {
		t.Fatalf("expected rewritten call_rp_ id, got %q", carriedID)
	}

	// Turn 2: Chat/Messages client echoes back only function_call + function_call_output (without reasoning!)
	turn2 := replay.NewResponsesToolReplay(store, scope)
	nextReq, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"type": "function_call", "call_id": carriedID, "name": "lookup", "arguments": `{"q": "polywire"}`},
			map[string]any{"type": "function_call_output", "call_id": carriedID, "output": "found"},
		},
	})
	restoredBytes, err := turn2.RestoreRequest(ctx, nextReq)
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	var restored map[string]any
	_ = json.Unmarshal(restoredBytes, &restored)
	inp := restored["input"].([]any)
	if len(inp) != 4 {
		t.Fatalf("expected reasoning reinserted (4 items), got %d: %+v", len(inp), inp)
	}
	if inp[1].(map[string]any)["type"] != "reasoning" || inp[1].(map[string]any)["encrypted_content"] != "enc_secret_blob" {
		t.Fatalf("reasoning item not restored at index 1: %+v", inp[1])
	}
	if inp[2].(map[string]any)["call_id"] != "call_orig_99" || inp[3].(map[string]any)["call_id"] != "call_orig_99" {
		t.Fatalf("original call_id not restored: %+v / %+v", inp[2], inp[3])
	}

	// Tampered arguments must NOT restore encrypted reasoning
	tamperedReq, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{"type": "function_call", "call_id": carriedID, "name": "lookup", "arguments": `{"q": "TAMPERED"}`},
		},
	})
	tamperedOut, _ := turn2.RestoreRequest(ctx, tamperedReq)
	var tm map[string]any
	_ = json.Unmarshal(tamperedOut, &tm)
	if len(tm["input"].([]any)) != 1 {
		t.Fatalf("tampered call must not restore reasoning batch")
	}
}

func TestGeminiSignatureReplayStreamAndRestore(t *testing.T) {
	ctx := context.Background()
	store := replay.NewMemoryStore(64, 1024*1024)
	r := replay.NewGeminiSignatureReplay(store, "scope_a")

	r.ObserveEvent(ctx, ir.StreamEvent{
		Type:   ir.EventPartStart,
		PartID: "p1",
		Part: ir.ToolCallPart{
			ID:        "call:1",
			Name:      "search",
			Signature: &ir.PartSignature{Value: "gem_sig_tool", By: ir.WireGemini, Issuer: "conn_g"},
		},
	})
	r.ObserveEvent(ctx, ir.StreamEvent{Type: ir.EventPartEnd, PartID: "p1"})
	r.ObserveEvent(ctx, ir.StreamEvent{Type: ir.EventPartStart, PartID: "p2", Part: ir.ThinkingPart{Source: ir.Source{Wire: ir.WireGemini}}})
	r.ObserveEvent(ctx, ir.StreamEvent{Type: ir.EventPartDelta, PartID: "p2", Delta: &ir.PartDelta{Type: ir.DeltaThinking, Text: "deep thought"}})
	r.ObserveEvent(ctx, ir.StreamEvent{Type: ir.EventPartDelta, PartID: "p2", Delta: &ir.PartDelta{Type: ir.DeltaSignature, Text: "gem_sig_think", By: ir.WireGemini, Issuer: "conn_g"}})
	r.ObserveEvent(ctx, ir.StreamEvent{Type: ir.EventPartEnd, PartID: "p2"})

	req := &ir.RequestIR{
		Model:  "gemini-3-pro",
		Source: ir.Source{Wire: ir.WireChat},
		Turns: []ir.Turn{{
			Role: ir.RoleAssistant,
			Parts: []ir.Part{
				ir.ThinkingPart{Text: "deep thought", Source: ir.Source{Wire: ir.WireChat}},
				ir.ToolCallPart{ID: "call:1", Name: "search", Arguments: "{}"},
			},
		}},
	}
	restored := r.RestoreRequest(ctx, req)
	th := restored.Turns[0].Parts[0].(ir.ThinkingPart)
	tc := restored.Turns[0].Parts[1].(ir.ToolCallPart)
	if th.Signature != "gem_sig_think" || th.Source.Wire != ir.WireGemini {
		t.Fatalf("thinking signature not restored: %+v", th)
	}
	if tc.Signature == nil || tc.Signature.Value != "gem_sig_tool" {
		t.Fatalf("tool call signature not restored: %+v", tc)
	}
}

func TestStatelessTranscriptContinuationAndScopeIsolation(t *testing.T) {
	ctx := context.Background()
	store := replay.NewMemoryStore(64, 1024*1024)
	t1 := replay.NewStatelessTranscript(store, "socket_1")

	_, turn1, _, err := t1.ExpandRequest(ctx, []byte(`{"model":"gpt-5","instructions":"Rules","input":"Hello"}`))
	if err != nil {
		t.Fatalf("turn1 expand failed: %v", err)
	}
	t1.SnoopFrame(ctx, wire.SSEFrame{
		Data: []byte(`{"type":"response.completed","response":{"id":"resp_A","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi!"}]}]}}`),
	}, turn1)

	// Continuation on same socket expands full history and clears previous_response_id
	expanded, _, _, err := t1.ExpandRequest(ctx, []byte(`{"model":"gpt-5","previous_response_id":"resp_A","input":"Next question"}`))
	if err != nil {
		t.Fatalf("turn2 expand failed: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(expanded, &m)
	if _, hasPrev := m["previous_response_id"]; hasPrev {
		t.Fatalf("previous_response_id must be stripped after expansion")
	}
	if m["instructions"] != "Rules" {
		t.Fatalf("instructions should inherit from cached turn, got %v", m["instructions"])
	}
	if len(m["input"].([]any)) != 3 {
		t.Fatalf("expected 3 items (user1, assistant1, user2), got %d", len(m["input"].([]any)))
	}

	// Different socket scope must NOT see socket_1's response_id
	t2 := replay.NewStatelessTranscript(store, "socket_2")
	_, _, _, err = t2.ExpandRequest(ctx, []byte(`{"model":"gpt-5","previous_response_id":"resp_A","input":"Steal?"}`))
	if !errors.Is(err, replay.ErrPreviousResponseNotFound) {
		t.Fatalf("expected ErrPreviousResponseNotFound on isolated scope, got %v", err)
	}
}

func TestTranscriptRejectsUnfinishedOrMissingOutput(t *testing.T) {
	ctx := t.Context()
	h := replay.NewStatelessTranscript(replay.NewMemoryStore(0, 0), "caller")
	_, turn, _, err := h.ExpandRequest(ctx, []byte(`{"input":"start"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"status":"failed","id":"r","output":[]}`,
		`{"status":"in_progress","id":"r","output":[]}`,
		`{"status":"cancelled","id":"r","output":[]}`,
		`{"status":"completed","id":"r"}`,
	} {
		h.RecordResult(ctx, []byte(body), turn)
		if _, _, _, err := h.ExpandRequest(ctx, []byte(`{"previous_response_id":"r","input":"next"}`)); !errors.Is(err, replay.ErrPreviousResponseNotFound) {
			t.Fatalf("accepted %s: %v", body, err)
		}
	}
	h.SnoopFrame(ctx, wire.SSEFrame{Event: "response.incomplete", Data: []byte(`{"response":{"id":"r","status":"incomplete","output":[]}}`)}, turn)
	if _, _, _, err := h.ExpandRequest(ctx, []byte(`{"previous_response_id":"r","input":"next"}`)); err != nil {
		t.Fatal(err)
	}
}
