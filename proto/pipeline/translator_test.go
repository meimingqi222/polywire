package pipeline_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/codex"
	"github.com/meimingqi222/polywire/proto/dialect/copilot"
	"github.com/meimingqi222/polywire/proto/dialect/openaicompat"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/proto/wire"
)

func TestTranslatorChatToMessagesAutoPromptCache(t *testing.T) {
	tr := pipeline.NewDefaultTranslator(nil, nil)
	raw := []byte(`{
		"model": "claude-sonnet-4",
		"messages": [
			{"role": "system", "content": "System prompt"},
			{"role": "user", "content": "Hi"}
		],
		"tools": [{"type":"function","function":{"name":"ping","parameters":{"type":"object"}}}]
	}`)

	res, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:        ir.WireChat,
		Target:        ir.WireMessages,
		RawPayload:    raw,
		Stream:        ir.BoolPtr(true),
		TargetProfile: ir.TargetProfile{Wire: ir.WireMessages, Issuer: "conn_anthropic"},
	})
	if err != nil {
		t.Fatalf("translate request failed: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.EncodedPayload, &out); err != nil {
		t.Fatalf("unmarshal encoded: %v", err)
	}
	// System must be promoted to array with cache_control
	sysBlocks, ok := out["system"].([]any)
	if !ok || len(sysBlocks) != 1 {
		t.Fatalf("expected promoted system blocks, got %#v", out["system"])
	}
	if sysBlocks[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control on system block")
	}
}

func TestTranslatorWithCodexAndCopilotDialects(t *testing.T) {
	tr := pipeline.NewDefaultTranslator(nil, nil)

	// Messages -> Responses + Codex dialect
	msgRaw := []byte(`{
		"model": "gpt-5.4",
		"max_tokens": 1024,
		"temperature": 0.5,
		"system": "Be brief",
		"messages": [{"role":"user","content":"Hello"}]
	}`)
	codexRes, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:         ir.WireMessages,
		Target:         ir.WireResponses,
		RawPayload:     msgRaw,
		TargetProfile:  ir.TargetProfile{Wire: ir.WireResponses, Issuer: "conn_codex"},
		Dialect:        codex.New(),
		DialectContext: dialect.Context{Model: "gpt-5.4", ServiceTier: "fast"},
	})
	if err != nil {
		t.Fatalf("codex translate failed: %v", err)
	}
	var codexBody map[string]any
	_ = json.Unmarshal(codexRes.EncodedPayload, &codexBody)
	if codexBody["stream"] != true || codexBody["store"] != false {
		t.Fatalf("codex must force stream:true store:false, got %+v", codexBody)
	}
	if _, hasTemp := codexBody["temperature"]; hasTemp {
		t.Fatalf("codex dialect must strip temperature")
	}
	if codexBody["service_tier"] != "priority" {
		t.Fatalf("codex fast tier must map to priority, got %v", codexBody["service_tier"])
	}

	// Responses -> Chat + Copilot dialect (effort max -> xhigh)
	respRaw := []byte(`{
		"model": "gpt-5.4",
		"input": "Hi",
		"reasoning": {"effort": "max"}
	}`)
	copRes, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:        ir.WireResponses,
		Target:        ir.WireChat,
		RawPayload:    respRaw,
		TargetProfile: ir.TargetProfile{Wire: ir.WireChat, Issuer: "conn_copilot"},
		Dialect:       copilot.New(),
	})
	if err != nil {
		t.Fatalf("copilot translate failed: %v", err)
	}
	var copBody map[string]any
	_ = json.Unmarshal(copRes.EncodedPayload, &copBody)
	if copBody["reasoning_effort"] != "xhigh" {
		t.Fatalf("copilot dialect should clamp max -> xhigh, got %v", copBody["reasoning_effort"])
	}
}

func TestOpenAICompatStrictDialectRepackAndCleanup(t *testing.T) {
	d := openaicompat.New()
	raw := []byte(`{
		"model": "deepseek-chat",
		"max_completion_tokens": 512,
		"tool_choice": {"type": "function", "function": {"name": "search"}},
		"messages": [
			{"role": "developer", "content": "rules"},
			{"role": "assistant", "content": null},
			{"role": "assistant", "content": null, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "search", "arguments": "{}"}}]},
			{"role": "user", "content": "interleaved notice"},
			{"role": "tool", "tool_call_id": "c1", "content": "result1"},
			{"role": "tool", "tool_call_id": "orphan_99", "content": "should be dropped"}
		]
	}`)
	out, _, err := d.TransformRequest(dialect.Context{}, ir.WireChat, raw)
	if err != nil {
		t.Fatalf("transform failed: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["max_tokens"] != float64(512) || m["max_completion_tokens"] != nil {
		t.Fatalf("max_completion_tokens translation failed: %+v", m)
	}
	if m["tool_choice"] != "search" {
		t.Fatalf("tool_choice normalization failed: %v", m["tool_choice"])
	}
	msgs := m["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages after dropping orphan tool, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("developer role not normalized to system")
	}
	if msgs[1].(map[string]any)["content"] != "" {
		t.Fatalf("null assistant content without tool_calls not filled")
	}
	// tool result c1 must now immediately follow assistant tool_calls (index 3), before interleaved user (index 4)
	if msgs[3].(map[string]any)["role"] != "tool" || msgs[4].(map[string]any)["role"] != "user" {
		t.Fatalf("tool results not repacked before interleaved user message: %+v", msgs)
	}
}

func TestStreamTranslatorEndToEndAndReplayStore(t *testing.T) {
	store := pipeline.NewMemoryReplayStore(16, 4096)
	ctx := context.Background()
	store.Set(ctx, "ns", "k1", []byte("val1"), time.Minute)
	got, ok := store.Get(ctx, "ns", "k1")
	if !ok || string(got) != "val1" {
		t.Fatalf("replay store get failed: %q %v", string(got), ok)
	}

	tr := pipeline.NewDefaultTranslator(nil, store)
	reqRes, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:        ir.WireChat,
		Target:        ir.WireResponses,
		RawPayload:    []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		Stream:        ir.BoolPtr(true),
		TargetProfile: ir.TargetProfile{Wire: ir.WireResponses, Issuer: "conn_1"},
	})
	if err != nil {
		t.Fatalf("translate request failed: %v", err)
	}

	st, err := tr.NewStreamTranslator(ir.WireChat, ir.WireResponses, reqRes, nil, "conn_1")
	if err != nil {
		t.Fatalf("new stream translator failed: %v", err)
	}

	upstream := []wire.SSEFrame{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_1","model":"gpt-5"}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`)},
		{Data: []byte(`{"type":"response.output_text.delta","output_index":0,"item_id":"m1","delta":"Hello"}`)},
		{Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5","status":"completed","output":[{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}`)},
	}

	var downstream []wire.SSEFrame
	for _, f := range upstream {
		out, err := st.Feed(f)
		if err != nil {
			t.Fatalf("stream feed failed: %v", err)
		}
		downstream = append(downstream, out...)
	}
	tail, err := st.Flush()
	if err != nil {
		t.Fatalf("stream flush failed: %v", err)
	}
	downstream = append(downstream, tail...)

	if len(downstream) == 0 || string(downstream[len(downstream)-1].Data) != "[DONE]" {
		t.Fatalf("expected chat stream ending in [DONE], got %d frames", len(downstream))
	}
}

func TestTranslatorWiresGeminiSignatureReplayAndResponsesToolReplay(t *testing.T) {
	replayStore := pipeline.NewMemoryReplayStore(64, 1<<20)
	tr := pipeline.NewDefaultTranslator(nil, replayStore)
	scope := "conn_1:user_1"

	// 1. Chat -> Gemini: Turn 1 observes Gemini thoughtSignature; Turn 2 restores it!
	t1Req, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:        ir.WireChat,
		Target:        ir.WireGemini,
		RawPayload:    []byte(`{"model":"gemini-2.5-pro","messages":[{"role":"user","content":"run tool"}]}`),
		Stream:        ir.BoolPtr(false),
		ReplayScope:   scope,
		TargetProfile: ir.TargetProfile{Wire: ir.WireGemini, Issuer: "conn_1"},
	})
	if err != nil {
		t.Fatalf("turn1 gemini req failed: %v", err)
	}
	gemResp := []byte(`{"responseId":"g1","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call_g1","name":"exec","args":{"x":1}},"thoughtSignature":"SIG_GEMINI_SECRET"}]},"finishReason":"STOP"}]}`)
	if _, _, err := tr.TranslateResult(ir.WireChat, ir.WireGemini, gemResp, t1Req, nil, "conn_1"); err != nil {
		t.Fatalf("turn1 gemini result failed: %v", err)
	}
	t2Req, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source: ir.WireChat,
		Target: ir.WireGemini,
		RawPayload: []byte(`{"model":"gemini-2.5-pro","messages":[
			{"role":"user","content":"run tool"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_g1","type":"function","function":{"name":"exec","arguments":"{\"x\":1}"}}]},
			{"role":"tool","tool_call_id":"call_g1","content":"ok"}
		]}`),
		Stream:        ir.BoolPtr(false),
		ReplayScope:   scope,
		TargetProfile: ir.TargetProfile{Wire: ir.WireGemini, Issuer: "conn_1"},
	})
	if err != nil {
		t.Fatalf("turn2 gemini req failed: %v", err)
	}
	if !json.Valid(t2Req.EncodedPayload) || string(t2Req.EncodedPayload) == "" || !containsBytes(t2Req.EncodedPayload, "SIG_GEMINI_SECRET") {
		t.Fatalf("expected GeminiSignatureReplay to restore thoughtSignature in Turn 2 payload: %s", string(t2Req.EncodedPayload))
	}

	// 2. Chat -> Responses: Turn 1 wraps call_id -> call_rp_...; Turn 2 restores reasoning + orig call_id!
	r1Req, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source:        ir.WireChat,
		Target:        ir.WireResponses,
		RawPayload:    []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"calc"}]}`),
		Stream:        ir.BoolPtr(false),
		ReplayScope:   scope,
		TargetProfile: ir.TargetProfile{Wire: ir.WireResponses, Issuer: "conn_1"},
	})
	if err != nil {
		t.Fatalf("turn1 responses req failed: %v", err)
	}
	respUpstream := []byte(`{"id":"resp_1","object":"response","model":"gpt-5","status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"ENC_BLOB_123","summary":[]},{"type":"function_call","id":"fc_1","call_id":"orig_call_9","name":"calc","arguments":"{\"n\":2}"}]}`)
	chatOut, _, err := tr.TranslateResult(ir.WireChat, ir.WireResponses, respUpstream, r1Req, nil, "conn_1")
	if err != nil {
		t.Fatalf("turn1 responses result failed: %v", err)
	}
	var chatMap map[string]any
	_ = json.Unmarshal(chatOut, &chatMap)
	carriedID := chatMap["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["id"].(string)
	if carriedID == "orig_call_9" {
		t.Fatalf("expected ResponsesToolReplay to rewrite call_id to call_rp_..., got %q", carriedID)
	}

	r2Req, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
		Source: ir.WireChat,
		Target: ir.WireResponses,
		RawPayload: []byte(`{"model":"gpt-5","messages":[
			{"role":"user","content":"calc"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"` + carriedID + `","type":"function","function":{"name":"calc","arguments":"{\"n\":2}"}}]},
			{"role":"tool","tool_call_id":"` + carriedID + `","content":"4"}
		]}`),
		Stream:        ir.BoolPtr(false),
		ReplayScope:   scope,
		TargetProfile: ir.TargetProfile{Wire: ir.WireResponses, Issuer: "conn_1"},
	})
	if err != nil {
		t.Fatalf("turn2 responses req failed: %v", err)
	}
	if !containsBytes(r2Req.EncodedPayload, "ENC_BLOB_123") || !containsBytes(r2Req.EncodedPayload, "orig_call_9") {
		t.Fatalf("expected ResponsesToolReplay to restore encrypted_content and orig_call_9: %s", string(r2Req.EncodedPayload))
	}
}

func containsBytes(b []byte, sub string) bool {
	return len(sub) == 0 || (len(b) >= len(sub) && indexStrBytes(string(b), sub) >= 0)
}

func indexStrBytes(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func BenchmarkChatToMessagesRequest(b *testing.B) {
	tr := pipeline.NewDefaultTranslator(nil, nil)
	raw := []byte(`{"model":"claude-sonnet-4","messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"Explain Go memory allocation in 3 bullet points."}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)
	stream := true
	params := pipeline.TranslateRequestParams{
		Source:        ir.WireChat,
		Target:        ir.WireMessages,
		RawPayload:    raw,
		Stream:        &stream,
		TargetProfile: ir.TargetProfile{Wire: ir.WireMessages, Issuer: "conn_1"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := tr.TranslateRequest(params); err != nil {
			b.Fatal(err)
		}
	}
}
