package sse

import (
	"bytes"
	"testing"

	"github.com/meimingqi222/polywire/proto/wire"
)

func TestParserSplitChunksAndCRLF(t *testing.T) {
	p := NewParser()
	raw := ": keepalive\r\nevent: message_start\r\ndata: {\"a\":1}\r\n\r\ndata: line1\ndata: line2\n\ndata: [DONE]\n\n"
	var got []wire.SSEFrame
	// Feed byte-by-byte to stress chunk boundaries
	for i := 0; i < len(raw); i++ {
		got = append(got, p.Feed([]byte{raw[i]})...)
	}
	got = append(got, p.Flush()...)

	if len(got) != 3 {
		t.Fatalf("expected 3 frames, got %d: %+v", len(got), got)
	}
	if got[0].Event != "message_start" || string(got[0].Data) != `{"a":1}` {
		t.Fatalf("frame 0 mismatch: %+v", got[0])
	}
	if string(got[1].Data) != "line1\nline2" {
		t.Fatalf("frame 1 mismatch: %q", string(got[1].Data))
	}
	if string(got[2].Data) != "[DONE]" {
		t.Fatalf("frame 2 mismatch: %q", string(got[2].Data))
	}

	var out bytes.Buffer
	if err := FormatFrame(&out, got[0]); err != nil {
		t.Fatalf("format failed: %v", err)
	}
	want := "event: message_start\ndata: {\"a\":1}\n\n"
	if out.String() != want {
		t.Fatalf("formatted mismatch:\ngot:  %q\nwant: %q", out.String(), want)
	}
}
