package dispatch

import (
	"bytes"
	"testing"

	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

func TestResponseIDExtractionFromBody(t *testing.T) {
	body := []byte(`{"id":"resp_body","object":"response","status":"completed","output":[]}`)
	if got := responseIDFromBody(body); got != "resp_body" {
		t.Fatalf("body response id = %q", got)
	}
}

func TestSSEScanWriterReadsMultilineFramesAndPreservesBytes(t *testing.T) {
	input := []byte(": heartbeat\n\n" +
		"event: response.created\n" +
		"data: {\"type\":\"response.created\",\"response\":\n" +
		"data: {\"id\":\"resp_stream\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n")
	var out bytes.Buffer
	var responseID string
	scanner := &sseScanWriter{
		w:      &out,
		parser: sse.NewParser(),
		onFrame: func(frame wire.SSEFrame) {
			if id := responseIDFromBody(frame.Data); id != "" {
				responseID = id
			}
		},
	}
	if _, err := scanner.Write(input); err != nil {
		t.Fatal(err)
	}
	scanner.Flush()
	if responseID != "resp_stream" {
		t.Fatalf("stream response id = %q", responseID)
	}
	if !bytes.Equal(out.Bytes(), input) {
		t.Fatalf("scan writer must pass bytes through unchanged\n got: %q\nwant: %q", out.Bytes(), input)
	}
}

func TestFrameHasContentToken(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		data     string
		want     bool
	}{
		{"chat content", "chat", `{"choices":[{"delta":{"content":"hello"}}]}`, true},
		{"chat reasoning", "chat", `{"choices":[{"delta":{"reasoning_content":"think"}}]}`, true},
		{"chat role metadata", "chat", `{"choices":[{"delta":{"role":"assistant"}}]}`, false},
		{"messages text delta", "messages", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}`, true},
		{"messages metadata", "messages", `{"type":"message_start","message":{}}`, false},
		{"responses text delta", "responses", `{"type":"response.output_text.delta","delta":"hello"}`, true},
		{"responses created", "responses", `{"type":"response.created","response":{"id":"r1"}}`, false},
		{"gemini text", "gemini", `{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`, true},
		{"gemini metadata", "gemini", `{"candidates":[{"content":{"parts":[]}}]}`, false},
		{"done", "chat", `[DONE]`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := frameHasContentToken([]byte(tt.data), tt.endpoint); got != tt.want {
				t.Fatalf("frameHasContentToken() = %v, want %v", got, tt.want)
			}
		})
	}
}
