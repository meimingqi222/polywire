package wire

import (
	"errors"
	"fmt"
	"math"

	"github.com/meimingqi222/polywire/proto/ir"
)

// ErrPayloadUnsupported indicates a semantic incompatibility between the request/response
// and target wire. Gateways must treat this as a semantic failover signal and MUST NOT
// penalize or cool down healthy upstream credentials.
type ErrPayloadUnsupported struct {
	Reason string
	Losses []ir.LossRecord
}

func (e *ErrPayloadUnsupported) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return "payload cannot be represented by target wire"
}

// IsPayloadUnsupported reports whether err wraps ErrPayloadUnsupported.
func IsPayloadUnsupported(err error) bool {
	var target *ErrPayloadUnsupported
	return errors.As(err, &target)
}

// SSEFrame represents a single Server-Sent Event frame in wire transport.
type SSEFrame struct {
	Event string
	Data  []byte
	ID    string
}

// RequestDecodeOptions configures source wire request decoding.
type RequestDecodeOptions struct {
	Issuer     string
	Provenance ir.ProvenanceStore
}

// RequestEncodeOptions configures target wire request encoding.
type RequestEncodeOptions struct {
	Stream                      *bool
	Issuer                      string
	PreserveHistoricalReasoning bool
	PreserveReasoningOrder      bool
	PreserveReasoningEffort     bool
	ReplayReasoningText         bool
	Provenance                  ir.ProvenanceStore
}

// ResultDecodeOptions configures upstream response decoding.
type ResultDecodeOptions struct {
	Model      string
	Request    *ir.RequestIR
	Issuer     string
	Provenance ir.ProvenanceStore
}

// ResultEncodeOptions configures downstream response encoding.
type ResultEncodeOptions struct {
	Model   string
	Request *ir.RequestIR
	Issuer  string
}

// StreamEncodeOptions configures downstream SSE stream encoding.
type StreamEncodeOptions struct {
	ResponseID           string // Gateway-assigned Responses ID, stable across all events.
	Model                string
	Request              *ir.RequestIR
	Issuer               string
	EstimatedInputTokens int
}

// StreamDecoder is a synchronous, goroutine-free push state machine turning wire SSE frames into IR events.
type StreamDecoder interface {
	Feed(frame SSEFrame) ([]ir.StreamEvent, error)
	Flush() ([]ir.StreamEvent, error)
}

// StreamEncoder is a synchronous, goroutine-free push state machine turning IR events into wire SSE frames.
type StreamEncoder interface {
	Encode(ev ir.StreamEvent) ([]SSEFrame, error)
	Flush() ([]SSEFrame, error)
}

// StreamFrameTransformer transforms wire SSE frames in-place (used by normalizers and dialects)
// without spawning goroutines.
type StreamFrameTransformer interface {
	Transform(frame SSEFrame) ([]SSEFrame, error)
	Flush() ([]SSEFrame, error)
}

// WireCodec defines the bidirectional contract for a public wire protocol.
type WireCodec interface {
	Wire() ir.Wire
	DecodeRequest(raw []byte, opts RequestDecodeOptions) (*ir.RequestIR, error)
	EncodeRequest(req *ir.RequestIR, opts RequestEncodeOptions) ([]byte, error)
	DecodeResult(raw []byte, opts ResultDecodeOptions) (*ir.ResultIR, error)
	EncodeResult(res *ir.ResultIR, opts ResultEncodeOptions) ([]byte, error)
	NewStreamDecoder(opts ResultDecodeOptions) StreamDecoder
	NewStreamEncoder(opts StreamEncodeOptions) StreamEncoder
}

// EstimateIRTokens computes the wire-agnostic char/4 token estimate over RequestIR.
func EstimateIRTokens(req *ir.RequestIR) int {
	if req == nil {
		return 0
	}
	chars := 0
	for _, inst := range req.Instructions {
		for _, p := range inst.Parts {
			chars += len(p.Text)
		}
	}
	for _, turn := range req.Turns {
		for _, p := range turn.Parts {
			switch part := p.(type) {
			case ir.TextPart:
				chars += len(part.Text)
			case ir.ToolCallPart:
				chars += len(part.Arguments)
			}
		}
	}
	return int(math.Ceil(float64(chars) / 4.0))
}

// MessagesImageOutputError matches copilot-api's explicit rejection text for generated images on Messages.
const MessagesImageOutputError = "Anthropic Messages cannot represent generated images; use /v1/images, /v1/responses, or a Chat/Gemini endpoint instead."

// FormatRejectionMessage builds a semicolon-joined error string from rejected LossRecords.
func FormatRejectionMessage(plan ir.ConversionPlan) string {
	msg := ""
	for _, r := range plan.Losses.Records {
		if r.Action != ir.LossReject {
			continue
		}
		if msg != "" {
			msg += "; "
		}
		msg += string(r.Reason)
	}
	if msg == "" {
		return fmt.Sprintf("%s target cannot preserve the request", plan.Target)
	}
	return msg
}
