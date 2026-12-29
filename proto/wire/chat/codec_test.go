package chat_test

import (
	"encoding/json"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
)

func TestEncodeRequestCoalescesConsecutiveAssistantTurnsAndDedupsToolCalls(t *testing.T) {
	req := &ir.RequestIR{
		Model: "deepseek-v3",
		Turns: []ir.Turn{
			{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "check both"}}},
			{Role: ir.RoleAssistant, Parts: []ir.Part{ir.TextPart{Text: "Sure"}}},
			{Role: ir.RoleAssistant, Parts: []ir.Part{ir.ToolCallPart{ID: "c1", Name: "f1", Arguments: "{}"}}},
			{Role: ir.RoleAssistant, Parts: []ir.Part{
				ir.ToolCallPart{ID: "c1", Name: "f1", Arguments: "{}"}, // duplicate ID
				ir.ToolCallPart{ID: "c2", Name: "f2", Arguments: `{"x":1}`},
			}},
			{Role: ir.RoleTool, Parts: []ir.Part{ir.ToolResultPart{CallID: "c1", Content: []ir.ToolResultContent{ir.TextPart{Text: "r1"}}}}},
			{Role: ir.RoleTool, Parts: []ir.Part{ir.ToolResultPart{CallID: "c2", Content: []ir.ToolResultContent{ir.TextPart{Text: "r2"}}}}},
		},
	}

	raw, err := chat.EncodeRequest(req, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var out struct {
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	// Expected: [user, single coalesced assistant(c1,c2), tool(c1), tool(c2)]
	if len(out.Messages) != 4 {
		t.Fatalf("expected 4 messages, got %d: %s", len(out.Messages), string(raw))
	}
	if out.Messages[1].Role != "assistant" || len(out.Messages[1].ToolCalls) != 2 {
		t.Fatalf("expected 1 assistant with 2 deduplicated tool_calls, got: %s", string(raw))
	}
	if out.Messages[1].ToolCalls[0].ID != "c1" || out.Messages[1].ToolCalls[1].ID != "c2" {
		t.Fatalf("unexpected tool_calls order/ids: %+v", out.Messages[1].ToolCalls)
	}
	if out.Messages[2].Role != "tool" || out.Messages[2].ToolCallID != "c1" ||
		out.Messages[3].Role != "tool" || out.Messages[3].ToolCallID != "c2" {
		t.Fatalf("tool results not contiguous: %s", string(raw))
	}
}

func TestEncodeRequestDefersToolResultImagesAfterAllContiguousToolResults(t *testing.T) {
	imgPart := ir.ImagePart{Source: ir.ImageSource{Type: ir.ImageSourceURL, URL: "https://example.com/a.png"}}

	// Case A: Multiple RoleTool turns (as decoded from Responses function_call_output) where first carries an image
	req := &ir.RequestIR{
		Model: "deepseek-v3",
		Turns: []ir.Turn{
			{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "inspect"}}},
			{Role: ir.RoleAssistant, Parts: []ir.Part{
				ir.ToolCallPart{ID: "c1", Name: "snap", Arguments: "{}"},
				ir.ToolCallPart{ID: "c2", Name: "stat", Arguments: "{}"},
			}},
			{Role: ir.RoleTool, Parts: []ir.Part{
				ir.ToolResultPart{CallID: "c1", Content: []ir.ToolResultContent{ir.TextPart{Text: "img attached"}, imgPart}},
			}},
			{Role: ir.RoleTool, Parts: []ir.Part{
				ir.ToolResultPart{CallID: "c2", Content: []ir.ToolResultContent{ir.TextPart{Text: "ok"}}},
			}},
		},
	}

	raw, err := chat.EncodeRequest(req, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var out struct {
		Messages []struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	// Must be [user, assistant(c1,c2), tool(c1), tool(c2), user(image)] — NEVER user(image) between tool(c1) and tool(c2)!
	if len(out.Messages) != 5 {
		t.Fatalf("expected 5 messages, got %d: %s", len(out.Messages), string(raw))
	}
	if out.Messages[2].Role != "tool" || out.Messages[2].ToolCallID != "c1" ||
		out.Messages[3].Role != "tool" || out.Messages[3].ToolCallID != "c2" ||
		out.Messages[4].Role != "user" {
		t.Fatalf("image user message broke tool_result adjacency: %s", string(raw))
	}
}

func TestStreamDecoderSkipsEmptyToolCallPlaceholdersAndSanitizesID(t *testing.T) {
	dec := chat.NewStreamDecoder(wire.ResultDecodeOptions{Model: "hy4.1-flash"})
	frames := []wire.SSEFrame{
		// Empty placeholder tool_call (no id, no name) must NOT open a phantom ToolCallPart
		{Data: []byte(`{"id":"c1","model":"hy4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":""}}]},"finish_reason":null}]}`)},
		// Real tool_call with invalid chars in id
		{Data: []byte(`{"id":"c1","model":"hy4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call/bad:id","type":"function","function":{"name":"exec","arguments":"{\"input\":\"ok\"}"}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"c1","model":"hy4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)},
		{Data: []byte(`[DONE]`)},
	}

	var starts []ir.ToolCallPart
	for _, f := range frames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		for _, ev := range evs {
			if ev.Type == ir.EventPartStart {
				if tc, ok := ev.Part.(ir.ToolCallPart); ok {
					starts = append(starts, tc)
				}
			}
		}
	}
	if len(starts) != 1 {
		t.Fatalf("expected exactly 1 ToolCallPart, got %d: %+v", len(starts), starts)
	}
	if starts[0].Name != "exec" || starts[0].ID != ir.SanitizeID("call/bad:id") {
		t.Fatalf("unexpected ToolCallPart: %+v", starts[0])
	}
}

func TestChatTextFormatNormalizationStrictPointerAndSplitToolName(t *testing.T) {
	// 1. DecodeRequest preserves strict: nil instead of rewriting to false
	reqRaw := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f1","parameters":{"type":"object"}}},{"type":"function","function":{"name":"f2","strict":true,"parameters":{"type":"object"}}}]}`)
	reqIR, err := chat.DecodeRequest(reqRaw, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if reqIR.Tools[0].Strict != nil {
		t.Fatalf("expected Tools[0].Strict to stay nil, got %v", *reqIR.Tools[0].Strict)
	}
	if reqIR.Tools[1].Strict == nil || !*reqIR.Tools[1].Strict {
		t.Fatalf("expected Tools[1].Strict == true")
	}

	// 2. EncodeRequest normalizes bare Gemini/Messages json_schema with name:"response" and schema wrapper
	encoded, err := chat.EncodeRequest(&ir.RequestIR{
		Model: "gpt-5",
		Turns: []ir.Turn{{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "hi"}}}},
		Generation: &ir.GenerationOptions{
			TextFormat: &ir.TextFormat{
				Type:       ir.TextFormatJSONSchema,
				JSONSchema: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
			},
		},
	}, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	rf := out["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if js["name"] != "response" || js["schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("expected normalized json_schema with name and schema, got %+v", js)
	}

	// 3. StreamDecoder defers PartStart when chunk 1 has id but empty name, using real name from chunk 2
	dec := chat.NewStreamDecoder(wire.ResultDecodeOptions{Model: "gpt-5"})
	frames := []wire.SSEFrame{
		{Data: []byte(`{"id":"c1","model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_split","function":{"name":"","arguments":""}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"c1","model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"exec","arguments":"{\"input\":\"ok\"}"}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"c1","model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)},
		{Data: []byte(`[DONE]`)},
	}
	var starts []ir.ToolCallPart
	for _, f := range frames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.Type == ir.EventPartStart {
				if tc, ok := ev.Part.(ir.ToolCallPart); ok {
					starts = append(starts, tc)
				}
			}
		}
	}
	if len(starts) != 1 || starts[0].ID != "call_split" || starts[0].Name != "exec" || starts[0].Arguments != `{"input":"ok"}` {
		t.Fatalf("split id/name tool call failed: %+v", starts)
	}
}
