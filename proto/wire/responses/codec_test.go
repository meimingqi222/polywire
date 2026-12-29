package responses_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
	"github.com/meimingqi222/polywire/proto/wire/messages"
	"github.com/meimingqi222/polywire/proto/wire/responses"
)

func TestResponsesNamespaceAndCustomToolsRoundtrip(t *testing.T) {
	raw := []byte(`{
		"model": "gpt-5.4",
		"instructions": "Be helpful.",
		"input": [
			{"role": "user", "content": [{"type": "input_text", "text": "Run query"}]}
		],
		"tools": [
			{
				"type": "namespace",
				"name": "db",
				"tools": [
					{"type": "function", "name": "query", "parameters": {"type": "object"}}
				]
			},
			{"type": "custom", "name": "apply_patch", "description": "Apply a diff patch"}
		],
		"tool_choice": {"type": "allowed_tools", "mode": "required", "tools": [{"type": "function", "namespace": "db", "name": "query"}]}
	}`)

	reqIR, err := responses.DecodeRequest(raw, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatalf("decode responses request failed: %v", err)
	}
	if len(reqIR.Tools) != 2 || reqIR.Tools[0].Name != "db__query" || reqIR.Tools[1].ResponsesType != ir.ResponsesToolCustom {
		t.Fatalf("unexpected decoded tools: %+v", reqIR.Tools)
	}

	// Translate Responses -> Chat: allowed_tools filters down to db__query only
	chatBytes, err := chat.EncodeRequest(reqIR, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatalf("encode chat failed: %v", err)
	}
	var chatPayload chat.ChatCompletionsPayload
	if err := json.Unmarshal(chatBytes, &chatPayload); err != nil {
		t.Fatalf("unmarshal chat: %v", err)
	}
	if len(chatPayload.Tools) != 1 || chatPayload.Tools[0].Function.Name != "db__query" {
		t.Fatalf("expected allowed_tools to filter to db__query, got %+v", chatPayload.Tools)
	}

	// Simulate Chat tool call response -> Encode back to Responses restores namespace & original name!
	chatResp := []byte(`{
		"id": "chatcmpl-1",
		"object": "chat.completion",
		"created": 123,
		"model": "gpt-5.4",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"content": null,
				"tool_calls": [
					{"id": "call_1", "type": "function", "function": {"name": "db__query", "arguments": "{\"sql\":\"SELECT 1\"}"}},
					{"id": "call_2", "type": "function", "function": {"name": "apply_patch", "arguments": "{\"input\":\"--- a\\n+++ b\"}"}}
				]
			},
			"finish_reason": "tool_calls"
		}]
	}`)
	resIR, err := chat.DecodeResult(chatResp, wire.ResultDecodeOptions{})
	if err != nil {
		t.Fatalf("chat decode result: %v", err)
	}
	respBytes, err := responses.EncodeResult(resIR, wire.ResultEncodeOptions{Request: reqIR})
	if err != nil {
		t.Fatalf("responses encode result: %v", err)
	}
	var respObj map[string]any
	_ = json.Unmarshal(respBytes, &respObj)
	output := respObj["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("expected 2 output items, got %d", len(output))
	}
	fc := output[0].(map[string]any)
	if fc["type"] != "function_call" || fc["namespace"] != "db" || fc["name"] != "query" {
		t.Fatalf("namespace restore failed: %+v", fc)
	}
	ctc := output[1].(map[string]any)
	if ctc["type"] != "custom_tool_call" || ctc["input"] != "--- a\n+++ b" {
		t.Fatalf("custom_tool_call restore failed: %+v", ctc)
	}
}

func TestResponsesStreamNormalizerHydratesIDsAndTail(t *testing.T) {
	norm := responses.NewStreamNormalizer()
	frames := []wire.SSEFrame{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_99","model":"gpt-5"}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant","content":[]}}`)},
		{Data: []byte(`{"type":"response.output_text.delta","output_index":0,"delta":"hi"}`)},
		{Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_99","model":"gpt-5","status":"completed","output":[]}}`)},
	}
	var out []wire.SSEFrame
	for _, f := range frames {
		res, err := norm.Transform(f)
		if err != nil {
			t.Fatalf("transform error: %v", err)
		}
		out = append(out, res...)
	}

	// Delta must have backfilled item_id and content_index=0
	var delta map[string]any
	_ = json.Unmarshal(out[2].Data, &delta)
	if delta["item_id"] != "item_resp_99_0" || delta["content_index"] != float64(0) {
		t.Fatalf("expected backfilled item_id and content_index=0, got %+v", delta)
	}

	// Completed response must have hydrated output item from output_item.done
	var comp map[string]any
	_ = json.Unmarshal(out[4].Data, &comp)
	resp := comp["response"].(map[string]any)
	items := resp["output"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected hydrated output item in response.completed, got %+v", items)
	}
}

func TestMessagesToResponsesStreaming(t *testing.T) {
	// Messages SSE -> IR -> Responses SSE
	msgFrames := []wire.SSEFrame{
		{Event: "message_start", Data: []byte(`{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4","usage":{"input_tokens":10,"output_tokens":0}}}`)},
		{Event: "content_block_start", Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)},
		{Event: "content_block_delta", Data: []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`)},
		{Event: "content_block_delta", Data: []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Polywire"}}`)},
		{Event: "content_block_stop", Data: []byte(`{"type":"content_block_stop","index":0}`)},
		{Event: "message_delta", Data: []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)},
		{Event: "message_stop", Data: []byte(`{"type":"message_stop"}`)},
	}

	dec := messages.NewStreamDecoder(wire.ResultDecodeOptions{Model: "claude-sonnet-4"})
	enc := responses.NewStreamEncoder(wire.StreamEncodeOptions{Model: "claude-sonnet-4"})

	var out []wire.SSEFrame
	for _, f := range msgFrames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		for _, ev := range evs {
			ef, err := enc.Encode(ev)
			if err != nil {
				t.Fatalf("encode failed: %v", err)
			}
			out = append(out, ef...)
		}
	}

	var sawCompleted bool
	for _, f := range out {
		if f.Event == "response.completed" {
			sawCompleted = true
			var m map[string]any
			_ = json.Unmarshal(f.Data, &m)
			resp := m["response"].(map[string]any)
			items := resp["output"].([]any)
			msg := items[0].(map[string]any)
			content := msg["content"].([]any)[0].(map[string]any)
			if content["text"] != "Hello Polywire" {
				t.Fatalf("unexpected final text: %v", content["text"])
			}
		}
	}
	if !sawCompleted {
		t.Fatalf("missing response.completed frame")
	}
}

func TestChatToResponsesStreamingCustomToolConsistency(t *testing.T) {
	// Reproduces Maka / CodeBuddy Request #12/#15:
	// Responses request declares a `custom` tool `exec`, translated to Chat, and upstream
	// streams reasoning + text + chunked `{"input": "..."}` arguments.
	reqRaw := []byte(`{
		"model": "hy4.1-flash",
		"input": [{"role": "user", "content": [{"type": "input_text", "text": "你有哪些能力?"}]}],
		"tools": [
			{"type": "custom", "name": "exec", "description": "Run JS orchestrator"},
			{"type": "function", "name": "wait", "parameters": {"type": "object"}}
		]
	}`)
	reqIR, err := responses.DecodeRequest(reqRaw, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeRequest failed: %v", err)
	}

	chatFrames := []wire.SSEFrame{
		{Data: []byte(`{"id":"chatcmpl-12","object":"chat.completion.chunk","created":1798532584,"model":"hy4.1-flash-free","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"先查一下工具列表"},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"chatcmpl-12","object":"chat.completion.chunk","created":1798532584,"model":"hy4.1-flash-free","choices":[{"index":0,"delta":{"content":"我来看看。"},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"chatcmpl-12","object":"chat.completion.chunk","created":1798532584,"model":"hy4.1-flash-free","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"chatcmpl-tool-b03aff399bbab855","type":"function","function":{"name":"exec","arguments":"{\"input\": \"const names = Object.keys(tools.ALL_TOOLS || {}).sort();\\"}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"chatcmpl-12","object":"chat.completion.chunk","created":1798532584,"model":"hy4.1-flash-free","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ntext(names.join('\\n'));\"}"}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"chatcmpl-12","object":"chat.completion.chunk","created":1798532584,"model":"hy4.1-flash-free","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)},
		{Data: []byte(`[DONE]`)},
	}

	dec := chat.NewStreamDecoder(wire.ResultDecodeOptions{Model: "hy4.1-flash"})
	enc := responses.NewStreamEncoder(wire.StreamEncodeOptions{
		Model:      "hy4.1-flash",
		Request:    reqIR,
		ResponseID: "resp_FIXED123",
	})

	var out []wire.SSEFrame
	for _, f := range chatFrames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("chat decode error: %v", err)
		}
		for _, ev := range evs {
			ef, err := enc.Encode(ev)
			if err != nil {
				t.Fatalf("responses encode error: %v", err)
			}
			out = append(out, ef...)
		}
	}
	if tail, err := dec.Flush(); err == nil {
		for _, ev := range tail {
			ef, err := enc.Encode(ev)
			if err != nil {
				t.Fatalf("responses encode tail error: %v", err)
			}
			out = append(out, ef...)
		}
	}

	wantInput := "const names = Object.keys(tools.ALL_TOOLS || {}).sort();\ntext(names.join('\n'));"
	var addedID, doneID, completedID string
	var inputDeltas strings.Builder
	var sawInputDone bool
	var createdAtStart, createdAtEnd float64

	for _, f := range out {
		var ev map[string]any
		if err := json.Unmarshal(f.Data, &ev); err != nil {
			t.Fatalf("invalid JSON frame %s: %v", f.Event, err)
		}
		typ, _ := ev["type"].(string)
		switch typ {
		case "response.created":
			createdAtStart = ev["response"].(map[string]any)["created_at"].(float64)
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			t.Fatalf("unexpected function_call arguments event for custom tool: %s", string(f.Data))
		case "response.output_item.added":
			item := ev["item"].(map[string]any)
			if item["name"] == "exec" {
				if item["type"] != "custom_tool_call" {
					t.Fatalf("output_item.added must emit custom_tool_call, got %+v", item)
				}
				addedID = item["id"].(string)
				if !strings.HasPrefix(addedID, "ctc_") {
					t.Fatalf("expected ctc_ id prefix, got %q", addedID)
				}
			}
		case "response.custom_tool_call_input.delta":
			if ev["item_id"] != addedID {
				t.Fatalf("delta item_id %v != addedID %v", ev["item_id"], addedID)
			}
			inputDeltas.WriteString(ev["delta"].(string))
		case "response.custom_tool_call_input.done":
			sawInputDone = true
			if ev["item_id"] != addedID || ev["input"] != wantInput {
				t.Fatalf("unexpected custom_tool_call_input.done: %+v", ev)
			}
		case "response.output_item.done":
			item := ev["item"].(map[string]any)
			if item["name"] == "exec" {
				if item["type"] != "custom_tool_call" {
					t.Fatalf("output_item.done must emit custom_tool_call, got %+v", item)
				}
				doneID = item["id"].(string)
				if item["input"] != wantInput {
					t.Fatalf("output_item.done input mismatch: got %q want %q", item["input"], wantInput)
				}
			}
		case "response.completed":
			resp := ev["response"].(map[string]any)
			createdAtEnd = resp["created_at"].(float64)
			outs := resp["output"].([]any)
			if len(outs) != 3 {
				t.Fatalf("expected 3 output items (reasoning, message, custom_tool_call), got %d: %+v", len(outs), outs)
			}
			toolOut := outs[2].(map[string]any)
			if toolOut["type"] != "custom_tool_call" || toolOut["call_id"] != "chatcmpl-tool-b03aff399bbab855" || toolOut["input"] != wantInput {
				t.Fatalf("unexpected completed custom_tool_call: %+v", toolOut)
			}
			completedID = toolOut["id"].(string)
		}
	}

	if addedID == "" || addedID != doneID || doneID != completedID {
		t.Fatalf("item ID mismatch across lifecycle: added=%q done=%q completed=%q", addedID, doneID, completedID)
	}
	if !sawInputDone {
		t.Fatalf("missing response.custom_tool_call_input.done")
	}
	if inputDeltas.String() != wantInput {
		t.Fatalf("streamed custom_tool_call_input.delta mismatch:\ngot:  %q\nwant: %q", inputDeltas.String(), wantInput)
	}
	if createdAtStart == 0 || createdAtStart != createdAtEnd {
		t.Fatalf("created_at mismatch: start=%v end=%v", createdAtStart, createdAtEnd)
	}
}

func TestCustomToolInputDecoderEdgeCases(t *testing.T) {
	// Whitespace around tokens + split escapes + split UTF-16 surrogate pair emoji (😀 = \uD83D\uDE00) + CJK \u4e2d
	chunks := []string{
		"  { \n \"input\"",
		" \t : \r\n \"line1\\",
		"n\\\"quoted\\\" \\u4e",
		"2d \\uD8",
		"3D\\u",
		"DE00 end\" } ",
	}
	dec := responses.NewCustomToolInputDecoder("input")
	var streamed strings.Builder
	for _, c := range chunks {
		if d, ok := dec.Push(c); ok {
			streamed.WriteString(d)
		}
	}
	want := "line1\n\"quoted\" 中 😀 end"
	if streamed.String() != want || dec.Value() != want {
		t.Fatalf("decoder mismatch: streamed=%q value=%q want=%q", streamed.String(), dec.Value(), want)
	}

	// Truncated/malformed tail in StreamEncoder keeps already-streamed prefix instead of contradicting it
	reqIR := &ir.RequestIR{
		Model: "gpt-5",
		Tools: []ir.Tool{{Name: "exec", OriginalName: "exec", ResponsesType: ir.ResponsesToolCustom}},
	}
	enc := responses.NewStreamEncoder(wire.StreamEncodeOptions{Model: "gpt-5", Request: reqIR, ResponseID: "resp_TRUNC"})
	var frames []wire.SSEFrame
	feed := func(ev ir.StreamEvent) {
		f, err := enc.Encode(ev)
		if err != nil {
			t.Fatalf("encode %s failed: %v", ev.Type, err)
		}
		frames = append(frames, f...)
	}
	feed(ir.StreamEvent{Type: ir.EventPartStart, PartID: "t0", Index: 0, Part: ir.ToolCallPart{ID: "call_1", Name: "exec"}})
	feed(ir.StreamEvent{Type: ir.EventPartDelta, PartID: "t0", Index: 0, Delta: &ir.PartDelta{Type: ir.DeltaToolArguments, Text: `{"input": "partial ok`}})
	// Stream ends abruptly without closing quote/brace
	feed(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopIncomplete}, Status: ir.StatusIncomplete})

	var sawDoneInput string
	for _, f := range frames {
		if f.Event == "response.custom_tool_call_input.done" {
			var m map[string]any
			_ = json.Unmarshal(f.Data, &m)
			sawDoneInput, _ = m["input"].(string)
		}
	}
	if sawDoneInput != "partial ok" {
		t.Fatalf("expected truncated stream to preserve streamed prefix %q, got %q", "partial ok", sawDoneInput)
	}
}

func TestResponsesStreamDecoderCustomToolRoundtrip(t *testing.T) {
	inFrames := []wire.SSEFrame{
		{Event: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_c1","model":"gpt-5"}}`)},
		{Event: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"call_exec_1","name":"exec","input":""}}`)},
		{Event: "response.custom_tool_call_input.delta", Data: []byte(`{"type":"response.custom_tool_call_input.delta","output_index":0,"item_id":"ctc_1","delta":"const a = \"hi\";\n"}`)},
		{Event: "response.custom_tool_call_input.delta", Data: []byte(`{"type":"response.custom_tool_call_input.delta","output_index":0,"item_id":"ctc_1","delta":"if (a < b) text(a);"}`)},
		{Event: "response.custom_tool_call_input.done", Data: []byte(`{"type":"response.custom_tool_call_input.done","output_index":0,"item_id":"ctc_1","input":"const a = \"hi\";\nif (a < b) text(a);"}`)},
		{Event: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"call_exec_1","name":"exec","input":"const a = \"hi\";\nif (a < b) text(a);"}}`)},
		{Event: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_c1","model":"gpt-5","status":"completed","output":[{"type":"custom_tool_call","id":"ctc_1","call_id":"call_exec_1","name":"exec","input":"const a = \"hi\";\nif (a < b) text(a);"}]}}`)},
	}

	dec := responses.NewStreamDecoder(wire.ResultDecodeOptions{Model: "gpt-5"})
	var argsBuf strings.Builder
	var gotStop ir.StopReason
	var gotCallID, gotName string
	for _, f := range inFrames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		for _, ev := range evs {
			switch ev.Type {
			case ir.EventPartStart:
				if tc, ok := ev.Part.(ir.ToolCallPart); ok {
					gotCallID = tc.ID
					gotName = tc.Name
					argsBuf.WriteString(tc.Arguments)
				}
			case ir.EventPartDelta:
				if ev.Delta != nil && ev.Delta.Type == ir.DeltaToolArguments {
					argsBuf.WriteString(ev.Delta.Text)
				}
			case ir.EventMessageEnd:
				if ev.Stop != nil {
					gotStop = ev.Stop.Reason
				}
			}
		}
	}

	if gotCallID != "call_exec_1" || gotName != "exec" {
		t.Fatalf("unexpected decoded tool metadata: id=%q name=%q", gotCallID, gotName)
	}
	if gotStop != ir.StopToolCalls {
		t.Fatalf("expected StopToolCalls for custom_tool_call response, got %q", gotStop)
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(argsBuf.String()), &parsed); err != nil {
		t.Fatalf("decoded custom tool arguments not valid JSON (%q): %v", argsBuf.String(), err)
	}
	want := "const a = \"hi\";\nif (a < b) text(a);"
	if parsed["input"] != want {
		t.Fatalf("decoded custom tool input mismatch: got %q want %q", parsed["input"], want)
	}
}

func TestResponsesEncodeRequestPreservesCustomToolRoundtrip(t *testing.T) {
	raw := []byte(`{
		"model": "gpt-5",
		"input": [
			{"role": "user", "content": [{"type": "input_text", "text": "run"}]},
			{"type": "custom_tool_call", "call_id": "call_1", "name": "exec", "input": "text(1)"},
			{"type": "custom_tool_call_output", "call_id": "call_1", "output": "1"}
		],
		"tools": [
			{"type": "custom", "name": "exec", "description": "JS runner"}
		],
		"tool_choice": {"type": "custom", "name": "exec"}
	}`)
	reqIR, err := responses.DecodeRequest(raw, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeRequest failed: %v", err)
	}
	encoded, err := responses.EncodeRequest(reqIR, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal(err)
	}
	items := out["input"].([]any)
	if items[1].(map[string]any)["type"] != "custom_tool_call" || items[1].(map[string]any)["input"] != "text(1)" {
		t.Fatalf("expected custom_tool_call in input[1], got %+v", items[1])
	}
	if items[2].(map[string]any)["type"] != "custom_tool_call_output" {
		t.Fatalf("expected custom_tool_call_output in input[2], got %+v", items[2])
	}
	tools := out["tools"].([]any)
	if tools[0].(map[string]any)["type"] != "custom" {
		t.Fatalf("expected custom tool declaration, got %+v", tools[0])
	}
	if out["tool_choice"].(map[string]any)["type"] != "custom" {
		t.Fatalf("expected custom tool_choice, got %+v", out["tool_choice"])
	}
}

func TestResponsesCodexItemsAndTextFormatNormalization(t *testing.T) {
	// 1. compaction_trigger must be rejected with ErrPayloadUnsupported
	_, err := responses.DecodeRequest([]byte(`{"model":"gpt-5","input":[{"type":"compaction_trigger"}]}`), wire.RequestDecodeOptions{})
	if err == nil || !wire.IsPayloadUnsupported(err) {
		t.Fatalf("expected ErrPayloadUnsupported for compaction_trigger, got %v", err)
	}

	// 2. additional_tools + tool_search + tool_search_call/output + configuration_update + agent_message
	codexReq := []byte(`{
		"model": "gpt-5",
		"tools": [
			{"type": "tool_search", "execution": "client", "description": "Search tools"}
		],
		"input": [
			{"type": "additional_tools", "tools": [{"type": "namespace", "name": "functions", "tools": [{"type": "function", "name": "shell", "parameters": {"type": "object"}}]}]},
			{"type": "configuration_update", "reasoning": {"effort": "high"}},
			{"type": "agent_message", "content": [{"type": "input_text", "text": "check repo"}]},
			{"type": "tool_search_call", "call_id": "ts_1", "arguments": {"query": "git"}},
			{"type": "tool_search_output", "call_id": "ts_1", "tools": [{"type": "function", "name": "git_status", "parameters": {"type": "object"}}]}
		]
	}`)
	reqIR, err := responses.DecodeRequest(codexReq, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeRequest codex failed: %v", err)
	}
	if reqIR.Generation.Reasoning == nil || reqIR.Generation.Reasoning.Effort != "high" {
		t.Fatalf("expected configuration_update effort high, got %+v", reqIR.Generation.Reasoning)
	}
	toolNames := map[string]ir.ResponsesToolType{}
	for _, tl := range reqIR.Tools {
		toolNames[tl.Name] = tl.ResponsesType
	}
	if _, ok := toolNames["shell"]; !ok {
		t.Fatalf("expected lifted additional_tools 'shell', got %+v", toolNames)
	}
	if _, ok := toolNames["git_status"]; !ok {
		t.Fatalf("expected lifted tool_search_output 'git_status', got %+v", toolNames)
	}
	if toolNames["tool_search"] != ir.ResponsesToolToolSearch {
		t.Fatalf("expected client tool_search tool, got %+v", toolNames)
	}
	if len(reqIR.Turns) != 3 || reqIR.Turns[0].Role != ir.RoleUser || reqIR.Turns[1].Role != ir.RoleAssistant || reqIR.Turns[2].Role != ir.RoleTool {
		t.Fatalf("unexpected codex turns: %+v", reqIR.Turns)
	}

	// 3. EncodeRequest normalizes Messages/Gemini json_schema with name:"response"
	enc, err := responses.EncodeRequest(&ir.RequestIR{
		Model: "gpt-5",
		Turns: []ir.Turn{{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "hi"}}}},
		Generation: &ir.GenerationOptions{
			TextFormat: &ir.TextFormat{
				Type:       ir.TextFormatJSONSchema,
				JSONSchema: map[string]any{"schema": map[string]any{"type": "object"}},
			},
		},
	}, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(enc, &out)
	fmtObj := out["text"].(map[string]any)["format"].(map[string]any)
	if fmtObj["name"] != "response" || fmtObj["schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("expected normalized responses text.format json_schema, got %+v", fmtObj)
	}
}
