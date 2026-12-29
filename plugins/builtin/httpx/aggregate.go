package httpx

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
	"github.com/meimingqi222/polywire/proto/wire/messages"
	"github.com/meimingqi222/polywire/proto/wire/responses"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

// AggregateSSEToJSON drains an upstream SSE stream for wireType ("chat" | "messages" | "responses")
// and folds it synchronously into a single non-streaming JSON response using polywire/proto's
// StreamAggregator (zero goroutines). Used by upstreams that force stream=true even for non-streaming clients.
func AggregateSSEToJSON(src io.ReadCloser, wireType ir.Wire, fallbackModel string) ([]byte, error) {
	defer src.Close()

	var codec wire.WireCodec
	switch wireType {
	case ir.WireChat:
		codec = chat.NewCodec()
	case ir.WireMessages:
		codec = messages.NewCodec()
	case ir.WireResponses:
		codec = responses.NewCodec()
	default:
		return nil, errors.New("unsupported wire for SSE aggregation: " + string(wireType))
	}

	dec := codec.NewStreamDecoder(wire.ResultDecodeOptions{Model: fallbackModel})
	agg := pipeline.NewStreamAggregator()
	parser := sse.NewParser()
	buf := make([]byte, 16*1024)

	feedFrame := func(f wire.SSEFrame) error {
		evs, err := dec.Feed(f)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			agg.Consume(ev)
		}
		return nil
	}

	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			for _, f := range parser.Feed(buf[:n]) {
				if err := feedFrame(f); err != nil {
					return nil, err
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				for _, f := range parser.Flush() {
					if err := feedFrame(f); err != nil {
						return nil, err
					}
				}
				tail, err := dec.Flush()
				if err != nil {
					return nil, err
				}
				for _, ev := range tail {
					agg.Consume(ev)
				}
				break
			}
			return nil, rerr
		}
	}

	resIR := agg.Result()
	if resIR.Model == "" {
		resIR.Model = fallbackModel
	}
	return codec.EncodeResult(resIR, wire.ResultEncodeOptions{Model: fallbackModel})
}

// ForceStreamTrue mutates top-level "stream": true in a JSON request body without full AST decode.
func ForceStreamTrue(body []byte) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, err
	}
	top["stream"] = json.RawMessage("true")
	return json.Marshal(top)
}
