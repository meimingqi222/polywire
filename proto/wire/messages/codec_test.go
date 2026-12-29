package messages_test

import (
	"encoding/json"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
	"github.com/meimingqi222/polywire/proto/wire/messages"
)

func TestChatToMessagesAndBackRoundtrip(t *testing.T) {
	chatReq := []byte(`{
		"model": "claude-sonnet-4",
		"messages": [
			{"role": "system", "content": "You are concise."},
			{"role": "user", "content": "Find weather in Tokyo"},
			{"role": "assistant", "content": null, "reasoning_content": "unsigned thought", "tool_calls": [
				{"id": "call:1", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"Tokyo\"}"}}
			]},
			{"role": "tool", "tool_call_id": "call:1", "content": "Sunny 22C"}
		],
		"tools": [{"type": "function", "function": {"name": "get_weather", "parameters": {"type": "object"}}}]
	}`)

	reqIR, err := chat.DecodeRequest(chatReq, wire.RequestDecodeOptions{})
	if err != nil {
		t.Fatalf("chat decode failed: %v", err)
	}
	plan := ir.PlanTranslation(reqIR, ir.TargetProfile{Wire: ir.WireMessages})
	if !plan.Accepted {
		t.Fatalf("expected accepted plan, got losses: %+v", plan.Losses)
	}

	msgRaw, err := messages.EncodeRequest(reqIR, wire.RequestEncodeOptions{Stream: ir.BoolPtr(true)})
	if err != nil {
		t.Fatalf("messages encode failed: %v", err)
	}
	var msgPayload messages.MessagesPayload
	if err := json.Unmarshal(msgRaw, &msgPayload); err != nil {
		t.Fatalf("unmarshal messages payload failed: %v", err)
	}
	if len(msgPayload.Messages) != 3 {
		t.Fatalf("expected 3 messages (user, assistant, user tool_result), got %d", len(msgPayload.Messages))
	}
	// Unsigned thinking must be stripped while tool_use stays with sanitized id
	var assistantBlocks []map[string]any
	if err := json.Unmarshal(msgPayload.Messages[1].Content, &assistantBlocks); err != nil {
		t.Fatalf("unmarshal assistant blocks: %v", err)
	}
	if len(assistantBlocks) != 1 || assistantBlocks[0]["type"] != "tool_use" {
		t.Fatalf("expected only tool_use after stripping unsigned thinking, got %+v", assistantBlocks)
	}
	if assistantBlocks[0]["id"] == "call:1" {
		t.Fatalf("expected tool_use id sanitized away from ':'")
	}
}

func TestAnthropicUsageConservation(t *testing.T) {
	// Anthropic NET input = 100, cache_read = 500, cache_creation = 200 -> IR inclusive = 800
	msgResp := []byte(`{
		"id": "msg_1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4",
		"content": [{"type": "text", "text": "hello"}],
		"stop_reason": "end_turn",
		"stop_sequence": null,
		"usage": {
			"input_tokens": 100,
			"output_tokens": 50,
			"cache_read_input_tokens": 500,
			"cache_creation_input_tokens": 200
		}
	}`)
	resIR, err := messages.DecodeResult(msgResp, wire.ResultDecodeOptions{})
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if resIR.Usage == nil || *resIR.Usage.InputTokens != 800 {
		t.Fatalf("expected inclusive input tokens 800, got %+v", resIR.Usage)
	}
	// Encode to Chat -> prompt_tokens = 800
	chatRaw, err := chat.EncodeResult(resIR, wire.ResultEncodeOptions{})
	if err != nil {
		t.Fatalf("chat encode failed: %v", err)
	}
	var chatResp chat.ChatCompletionResponse
	if err := json.Unmarshal(chatRaw, &chatResp); err != nil {
		t.Fatalf("unmarshal chat resp: %v", err)
	}
	if chatResp.Usage == nil || chatResp.Usage.PromptTokens != 800 {
		t.Fatalf("expected chat prompt_tokens 800, got %+v", chatResp.Usage)
	}
	// Encode back to Messages -> NET input_tokens = 100
	backRaw, err := messages.EncodeResult(resIR, wire.ResultEncodeOptions{})
	if err != nil {
		t.Fatalf("messages encode failed: %v", err)
	}
	var back messages.MessagesResponse
	_ = json.Unmarshal(backRaw, &back)
	if back.Usage.InputTokens != 100 || *back.Usage.CacheReadInputTokens != 500 || *back.Usage.CacheCreationInputTokens != 200 {
		t.Fatalf("usage conservation broken: %+v", back.Usage)
	}
}

func TestMessagesStreamSequentialToolCalls(t *testing.T) {
	// Interleaved tool calls from Chat must serialize sequentially in Anthropic SSE
	chatFrames := []wire.SSEFrame{
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"a","arguments":"{\"x\":"}},{"index":1,"id":"c1","type":"function","function":{"name":"b","arguments":"{\"y\":"}}]},"finish_reason":null}]}`)},
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`)},
		{Data: []byte(`[DONE]`)},
	}

	dec := chat.NewStreamDecoder(wire.ResultDecodeOptions{Model: "gpt-5"})
	enc := messages.NewStreamEncoder(wire.StreamEncodeOptions{Model: "gpt-5", EstimatedInputTokens: 10})

	var outFrames []wire.SSEFrame
	for _, f := range chatFrames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("decode feed err: %v", err)
		}
		for _, ev := range evs {
			ef, err := enc.Encode(ev)
			if err != nil {
				t.Fatalf("encode err: %v", err)
			}
			outFrames = append(outFrames, ef...)
		}
	}

	// Verify blocks never overlap: each content_block_start must be followed by content_block_stop before next start
	openIdx := -1
	startedBlocks := 0
	for _, f := range outFrames {
		var p map[string]any
		if err := json.Unmarshal(f.Data, &p); err != nil {
			t.Fatalf("invalid json frame %s: %v", string(f.Data), err)
		}
		switch p["type"] {
		case "content_block_start":
			if openIdx != -1 {
				t.Fatalf("overlapping content_block_start while block %d still open", openIdx)
			}
			openIdx = int(p["index"].(float64))
			startedBlocks++
		case "content_block_stop":
			idx := int(p["index"].(float64))
			if idx != openIdx {
				t.Fatalf("mismatched stop %d for open %d", idx, openIdx)
			}
			openIdx = -1
		}
	}
	if startedBlocks != 2 || openIdx != -1 {
		t.Fatalf("expected 2 cleanly closed sequential blocks, got started=%d open=%d", startedBlocks, openIdx)
	}
}

func TestMessagesEncodeRequestAlternationWebSearchThinkingAndParallelOff(t *testing.T) {
	req := &ir.RequestIR{
		Model: "claude-sonnet-4-6",
		Turns: []ir.Turn{
			{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "first"}}},
			{Role: ir.RoleUser, Parts: []ir.Part{ir.TextPart{Text: "second"}}},
			{Role: ir.RoleAssistant, Parts: []ir.Part{
				ir.ServerToolUsePart{ID: "srv_1", Name: "web_search", Input: `{"query":"go"}`},
				ir.WebSearchResultPart{ToolUseID: "srv_1", Results: []ir.WebSearchResult{{URL: "https://go.dev", Title: "Go"}}},
				ir.TextPart{Text: "Done."},
			}},
		},
		Tools: []ir.Tool{{Name: "read", Parameters: map[string]any{"type": "object"}}},
		Generation: &ir.GenerationOptions{
			ParallelToolCalls: ir.BoolPtr(false),
			Reasoning:         &ir.ReasoningOptions{Mode: "enabled", BudgetTokens: ir.IntPtr(4096)},
		},
	}
	raw, err := messages.EncodeRequest(req, wire.RequestEncodeOptions{})
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	msgs := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected consecutive user turns merged into 2 messages, got %d: %s", len(msgs), string(raw))
	}
	// Assistant turn must retain web_search_tool_result alongside server_tool_use
	asstBlocks := msgs[1].(map[string]any)["content"].([]any)
	sawResult := false
	for _, blk := range asstBlocks {
		if blk.(map[string]any)["type"] == "web_search_tool_result" {
			sawResult = true
		}
	}
	if !sawResult {
		t.Fatalf("expected web_search_tool_result in assistant blocks, got %+v", asstBlocks)
	}
	// Budget-based thinking preserved
	thinking := out["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(4096) {
		t.Fatalf("expected enabled thinking with budget 4096, got %+v", thinking)
	}
	// ParallelToolCalls: false without ToolChoice generates auto + disable_parallel_tool_use: true
	tc := out["tool_choice"].(map[string]any)
	if tc["type"] != "auto" || tc["disable_parallel_tool_use"] != true {
		t.Fatalf("expected disable_parallel_tool_use on auto tool_choice, got %+v", tc)
	}
}

func TestMessagesStreamDecoderClosesOpenBlocksAndEncoderEmitsErrors(t *testing.T) {
	// StreamDecoder closes still-open block on Flush()
	dec := messages.NewStreamDecoder(wire.ResultDecodeOptions{Model: "claude"})
	_, _ = dec.Feed(wire.SSEFrame{Data: []byte(`{"type":"message_start","message":{"id":"m1","model":"claude"}}`)})
	_, _ = dec.Feed(wire.SSEFrame{Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"exec","input":{}}}`)})
	tail, err := dec.Flush()
	if err != nil {
		t.Fatal(err)
	}
	sawPartEnd := false
	for _, ev := range tail {
		if ev.Type == ir.EventPartEnd && ev.PartID == "messages_0" {
			sawPartEnd = true
		}
	}
	if !sawPartEnd {
		t.Fatalf("expected Flush() to close open block with EventPartEnd, got %+v", tail)
	}

	// StreamEncoder emits SSE error on incomplete disconnect (not end_turn + message_stop)
	enc := messages.NewStreamEncoder(wire.StreamEncodeOptions{Model: "claude"})
	_, _ = enc.Encode(ir.StreamEvent{Type: ir.EventMessageStart, ID: "m1", Model: "claude"})
	frames, err := enc.Encode(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopIncomplete}, Status: ir.StatusIncomplete})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) == 0 || frames[len(frames)-1].Event != "error" {
		t.Fatalf("expected SSE error event on incomplete stream, got %+v", frames)
	}

	// StreamEncoder emits SSE error on ImagePart instead of returning raw Go error
	enc2 := messages.NewStreamEncoder(wire.StreamEncodeOptions{Model: "claude"})
	_, _ = enc2.Encode(ir.StreamEvent{Type: ir.EventMessageStart, ID: "m2", Model: "claude"})
	imgFrames, err := enc2.Encode(ir.StreamEvent{Type: ir.EventPartStart, PartID: "img0", Part: ir.ImagePart{Source: ir.ImageSource{Type: ir.ImageSourceURL, URL: "https://example.com/a.png"}}})
	if err != nil || len(imgFrames) == 0 || imgFrames[len(imgFrames)-1].Event != "error" {
		t.Fatalf("expected SSE error frame for ImagePart, got err=%v frames=%+v", err, imgFrames)
	}
}
