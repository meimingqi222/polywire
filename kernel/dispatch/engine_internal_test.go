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
