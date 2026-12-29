package gemini_test

import (
	"encoding/json"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
	"github.com/meimingqi222/polywire/proto/wire/gemini"
)

func TestGeminiParallelSameNameToolCallsAndSignatures(t *testing.T) {
	raw := []byte(`{
		"model": "gemini-3-pro",
		"systemInstruction": {"parts": [{"text": "Be precise"}]},
		"contents": [
			{"role": "user", "parts": [{"text": "Check Tokyo and Osaka"}]},
			{"role": "model", "parts": [
				{"text": "thinking...", "thought": true, "thoughtSignature": "gem_sig_1"},
				{"functionCall": {"name": "weather", "args": {"city": "Tokyo"}}, "thoughtSignature": "gem_sig_call"},
				{"functionCall": {"name": "weather", "args": {"city": "Osaka"}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "weather", "response": {"temp": 20}}},
				{"functionResponse": {"name": "weather", "response": {"temp": 22}}}
			]}
		],
		"tools": [{"functionDeclarations": [{"name": "weather", "parameters": {"type": "object"}}]}, {"google_search": {}}],
		"generationConfig": {"responseMimeType": "application/json", "thinkingConfig": {"thinkingLevel": "high"}}
	}`)

	reqIR, err := gemini.DecodeRequest(raw, wire.RequestDecodeOptions{Issuer: "conn_gem"})
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if len(reqIR.Turns) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(reqIR.Turns))
	}
	// Parallel same-name calls must get distinct deterministic IDs and pair with functionResponses in FIFO order
	c1 := reqIR.Turns[1].Parts[1].(ir.ToolCallPart)
	c2 := reqIR.Turns[1].Parts[2].(ir.ToolCallPart)
	r1 := reqIR.Turns[2].Parts[0].(ir.ToolResultPart)
	r2 := reqIR.Turns[2].Parts[1].(ir.ToolResultPart)
	if c1.ID != "weather" || c2.ID != "weather_2" {
		t.Fatalf("expected weather / weather_2, got %q / %q", c1.ID, c2.ID)
	}
	if r1.CallID != c1.ID || r2.CallID != c2.ID {
		t.Fatalf("tool result pairing broken: %q/%q vs %q/%q", r1.CallID, r2.CallID, c1.ID, c2.ID)
	}

	// Same issuer preserves Gemini thoughtSignature; different issuer drops it
	encSame, err := gemini.EncodeRequest(reqIR, wire.RequestEncodeOptions{Issuer: "conn_gem"})
	if err != nil {
		t.Fatalf("encode same issuer: %v", err)
	}
	if !containsStr(string(encSame), `"thoughtSignature":"gem_sig_call"`) {
		t.Fatalf("expected same-issuer thoughtSignature preserved, got %s", string(encSame))
	}
	encOther, err := gemini.EncodeRequest(reqIR, wire.RequestEncodeOptions{Issuer: "conn_other"})
	if err != nil {
		t.Fatalf("encode other issuer: %v", err)
	}
	if containsStr(string(encOther), `"gem_sig_call"`) || containsStr(string(encOther), `"gem_sig_1"`) {
		t.Fatalf("expected cross-issuer signatures dropped, got %s", string(encOther))
	}
}

func TestGeminiStreamToChat(t *testing.T) {
	frames := []wire.SSEFrame{
		{Data: []byte(`{"responseId":"g1","modelVersion":"gemini-3-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hmm","thought":true,"thoughtSignature":"sigA"}]}}]}`)},
		{Data: []byte(`{"responseId":"g1","modelVersion":"gemini-3-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hello!"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4,"totalTokenCount":16,"thoughtsTokenCount":2}}`)},
	}
	dec := gemini.NewStreamDecoder(wire.ResultDecodeOptions{Model: "gemini-3-pro", Issuer: "conn_g"})
	enc := chat.NewStreamEncoder(wire.StreamEncodeOptions{Model: "gemini-3-pro"})

	var out []wire.SSEFrame
	for _, f := range frames {
		evs, err := dec.Feed(f)
		if err != nil {
			t.Fatalf("feed err: %v", err)
		}
		for _, ev := range evs {
			ef, err := enc.Encode(ev)
			if err != nil {
				t.Fatalf("encode err: %v", err)
			}
			out = append(out, ef...)
		}
	}
	evs, _ := dec.Flush()
	for _, ev := range evs {
		ef, _ := enc.Encode(ev)
		out = append(out, ef...)
	}

	var sawText, sawThinking, sawDone bool
	for _, f := range out {
		if string(f.Data) == "[DONE]" {
			sawDone = true
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(f.Data, &m)
		if choices, ok := m["choices"].([]any); ok && len(choices) > 0 {
			delta := choices[0].(map[string]any)["delta"].(map[string]any)
			if delta["content"] == "Hello!" {
				sawText = true
			}
			if delta["reasoning_content"] == "hmm" {
				sawThinking = true
			}
			if _, hasSig := delta["signature"]; hasSig {
				t.Fatalf("gemini thoughtSignature must NOT leak into Chat delta.signature")
			}
		}
	}
	if !sawText || !sawThinking || !sawDone {
		t.Fatalf("expected thinking + text + [DONE], got thinking=%v text=%v done=%v", sawThinking, sawText, sawDone)
	}
}

func containsStr(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexStr(haystack, needle) >= 0)
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestGeminiStreamDecoderEmptyFlushAndEncoderFlushesPendingTools(t *testing.T) {
	// Empty stream Flush() must emit nothing
	dec := gemini.NewStreamDecoder(wire.ResultDecodeOptions{Model: "gemini-2.5-pro"})
	if evs, err := dec.Flush(); err != nil || len(evs) != 0 {
		t.Fatalf("expected empty Flush() on unstarted stream, got err=%v evs=%+v", err, evs)
	}

	// StreamEncoder must flush pending tool calls on EventMessageEnd even without EventPartEnd
	enc := gemini.NewStreamEncoder(wire.StreamEncodeOptions{Model: "gemini-2.5-pro"})
	_, _ = enc.Encode(ir.StreamEvent{Type: ir.EventMessageStart, ID: "g1", Model: "gemini-2.5-pro"})
	_, _ = enc.Encode(ir.StreamEvent{Type: ir.EventPartStart, PartID: "t0", Part: ir.ToolCallPart{ID: "call_1", Name: "lookup", Arguments: `{"q":"a"}`}})
	frames, err := enc.Encode(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopToolCalls}, Status: ir.StatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	sawFunc := false
	for _, f := range frames {
		if containsStr(string(f.Data), `"functionCall"`) && containsStr(string(f.Data), `"lookup"`) {
			sawFunc = true
		}
	}
	if !sawFunc {
		t.Fatalf("expected EventMessageEnd to flush pending FunctionCall, got %+v", frames)
	}
}
