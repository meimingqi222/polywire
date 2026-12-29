package pipeline

import (
	"context"
	"fmt"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/dialect/anthropic"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline/replay"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/chat"
	"github.com/meimingqi222/polywire/proto/wire/gemini"
	"github.com/meimingqi222/polywire/proto/wire/messages"
	"github.com/meimingqi222/polywire/proto/wire/responses"
)

// Translator orchestrates end-to-end cross-wire request, response, and streaming translation
// across registered WireCodecs, capability preflight, optional Dialect transforms, and ProvenanceStore.
type Translator struct {
	codecs     map[ir.Wire]wire.WireCodec
	provenance ir.ProvenanceStore
	replay     ReplayStore
}

// NewDefaultTranslator returns a Translator pre-registered with Chat, Messages, and Responses codecs.
func NewDefaultTranslator(provenance ir.ProvenanceStore, replay ReplayStore) *Translator {
	if provenance == nil {
		provenance = ir.NewMemoryProvenanceStore(0, 0)
	}
	if replay == nil {
		replay = NewMemoryReplayStore(0, 0)
	}
	t := &Translator{
		codecs:     make(map[ir.Wire]wire.WireCodec),
		provenance: provenance,
		replay:     replay,
	}
	t.RegisterCodec(chat.NewCodec())
	t.RegisterCodec(messages.NewCodec())
	t.RegisterCodec(responses.NewCodec())
	t.RegisterCodec(gemini.NewCodec())
	return t
}

// RegisterCodec adds or replaces a WireCodec (e.g. Gemini or custom public wires).
func (t *Translator) RegisterCodec(codec wire.WireCodec) {
	t.codecs[codec.Wire()] = codec
}

// Codec looks up a registered WireCodec.
func (t *Translator) Codec(w ir.Wire) (wire.WireCodec, bool) {
	c, ok := t.codecs[w]
	return c, ok
}

// TranslateRequestParams configures one cross-wire request translation.
type TranslateRequestParams struct {
	Source                 ir.Wire
	Target                 ir.Wire
	RawPayload             []byte
	Stream                 *bool
	TargetProfile          ir.TargetProfile
	Dialect                dialect.Dialect
	DialectContext         dialect.Context
	PreserveHistorical     *bool
	DisableAutoPromptCache bool
	// ReplayScope, when non-empty, enables stateful cross-wire replay bridges
	// (Gemini thoughtSignature replay and Responses encrypted reasoning tool-call replay)
	// scoped to the caller/connection identity.
	ReplayScope string
}

// TranslatedRequest holds the preflight plan, canonical RequestIR, encoded target wire JSON,
// and opaque dialect/replay state needed to decode/transform the upstream response.
type TranslatedRequest struct {
	ResponseID           string // Optional downstream ID assigned by the gateway.
	Plan                 ir.ConversionPlan
	RequestIR            *ir.RequestIR
	EncodedPayload       []byte
	DialectState         dialect.State
	EstimatedInputTokens int

	geminiReplay    *replay.GeminiSignatureReplay
	responsesReplay *replay.ResponsesToolReplay
}

// TranslateRequest decodes Source -> RequestIR, enforces PlanTranslation preflight,
// encodes into Target wire, and applies any target Dialect transformation.
func (t *Translator) TranslateRequest(params TranslateRequestParams) (*TranslatedRequest, error) {
	srcCodec, ok := t.codecs[params.Source]
	if !ok {
		return nil, fmt.Errorf("unsupported source wire: %s", params.Source)
	}
	dstCodec, ok := t.codecs[params.Target]
	if !ok {
		return nil, fmt.Errorf("unsupported target wire: %s", params.Target)
	}

	reqIR, err := srcCodec.DecodeRequest(params.RawPayload, wire.RequestDecodeOptions{
		Provenance: t.provenance,
	})
	if err != nil {
		return nil, err
	}

	var geminiReplay *replay.GeminiSignatureReplay
	if params.ReplayScope != "" && params.Target == ir.WireGemini && params.Source != ir.WireGemini && t.replay != nil {
		geminiReplay = replay.NewGeminiSignatureReplay(t.replay, params.ReplayScope)
		reqIR = geminiReplay.RestoreRequest(context.Background(), reqIR)
	}

	var traits dialect.TranslationTraits
	if params.Dialect != nil {
		traits = params.Dialect.Traits()
	}

	profile := params.TargetProfile
	profile.Wire = params.Target
	if traits.PreservesReasoningEffort {
		profile.PreserveReasoningEffort = true
	}
	if traits.AcceptsFiles {
		if profile.Supports == nil {
			profile.Supports = &ir.WireCapabilitiesMask{}
		}
		profile.Supports.Files = ir.BoolPtr(true)
	}
	if params.Source == ir.WireChat && params.Target == ir.WireMessages && profile.CacheControlPolicy == "" {
		if traits.OwnsPromptCache {
			profile.CacheControlPolicy = ir.CacheControlTarget
		} else {
			profile.CacheControlPolicy = ir.CacheControlCaller
		}
	}

	plan := ir.PlanTranslation(reqIR, profile)
	if !plan.Accepted {
		return nil, &wire.ErrPayloadUnsupported{
			Reason: wire.FormatRejectionMessage(plan),
			Losses: plan.Losses.Records,
		}
	}

	preserveHist := !traits.RejectsHistoricalReasoning
	if params.PreserveHistorical != nil {
		preserveHist = *params.PreserveHistorical
	}

	encoded, err := dstCodec.EncodeRequest(reqIR, wire.RequestEncodeOptions{
		Stream:                      params.Stream,
		Issuer:                      profile.Issuer,
		PreserveHistoricalReasoning: preserveHist,
		PreserveReasoningOrder:      traits.PreservesReasoningOrder,
		PreserveReasoningEffort:     traits.PreservesReasoningEffort,
		ReplayReasoningText:         profile.ReplayReasoningText,
		Provenance:                  t.provenance,
	})
	if err != nil {
		return nil, err
	}

	// Default chat -> messages prompt-cache breakpoint injection unless target owns cache or disabled
	if params.Source == ir.WireChat && params.Target == ir.WireMessages && !traits.OwnsPromptCache && !params.DisableAutoPromptCache {
		pc := anthropic.NewPromptCacheDialect()
		encoded, _, err = pc.TransformRequest(params.DialectContext, ir.WireMessages, encoded)
		if err != nil {
			return nil, err
		}
	}

	var responsesReplay *replay.ResponsesToolReplay
	if params.ReplayScope != "" && params.Target == ir.WireResponses && params.Source != ir.WireResponses && t.replay != nil {
		responsesReplay = replay.NewResponsesToolReplay(t.replay, params.ReplayScope)
		encoded, err = responsesReplay.RestoreRequest(context.Background(), encoded)
		if err != nil {
			return nil, err
		}
	}

	var dState dialect.State
	if params.Dialect != nil {
		encoded, dState, err = params.Dialect.TransformRequest(params.DialectContext, params.Target, encoded)
		if err != nil {
			return nil, err
		}
	}

	return &TranslatedRequest{
		Plan:                 plan,
		RequestIR:            reqIR,
		EncodedPayload:       encoded,
		DialectState:         dState,
		EstimatedInputTokens: wire.EstimateIRTokens(reqIR),
		geminiReplay:         geminiReplay,
		responsesReplay:      responsesReplay,
	}, nil
}

// TranslateResult translates a non-streaming Target wire response back to Source wire.
func (t *Translator) TranslateResult(
	source, target ir.Wire,
	rawUpstream []byte,
	tr *TranslatedRequest,
	targetDialect dialect.Dialect,
	issuer string,
) ([]byte, *ir.ResultIR, error) {
	srcCodec, ok := t.codecs[source]
	if !ok {
		return nil, nil, fmt.Errorf("unsupported source wire: %s", source)
	}
	dstCodec, ok := t.codecs[target]
	if !ok {
		return nil, nil, fmt.Errorf("unsupported target wire: %s", target)
	}

	body := rawUpstream
	if targetDialect != nil {
		var dState dialect.State
		if tr != nil {
			dState = tr.DialectState
		}
		var err error
		body, err = targetDialect.TransformResult(dState, target, body)
		if err != nil {
			return nil, nil, err
		}
	}

	if tr != nil && tr.responsesReplay != nil {
		var err error
		body, err = tr.responsesReplay.WrapResult(context.Background(), body)
		if err != nil {
			return nil, nil, err
		}
	}

	var reqIR *ir.RequestIR
	model := ""
	if tr != nil && tr.RequestIR != nil {
		reqIR = tr.RequestIR
		model = tr.RequestIR.Model
	}

	resIR, err := dstCodec.DecodeResult(body, wire.ResultDecodeOptions{
		Model:      model,
		Request:    reqIR,
		Issuer:     issuer,
		Provenance: t.provenance,
	})
	if err != nil {
		return nil, nil, err
	}
	if tr != nil && tr.geminiReplay != nil {
		tr.geminiReplay.ObserveResult(context.Background(), resIR)
	}
	if tr != nil && tr.ResponseID != "" {
		resIR.ID = tr.ResponseID
	}
	encoded, err := srcCodec.EncodeResult(resIR, wire.ResultEncodeOptions{
		Model:   model,
		Request: reqIR,
		Issuer:  issuer,
	})
	if err != nil {
		return nil, resIR, err
	}
	return encoded, resIR, nil
}

// StreamTranslator is a synchronous, goroutine-free cross-wire SSE pipeline:
// Upstream Frame -> Dialect Transformer -> Replay Interceptor -> Target Decoder -> Replay Observer -> Source Encoder -> Downstream Frames.
type StreamTranslator struct {
	dialectTx       wire.StreamFrameTransformer
	responsesReplay *replay.ResponsesToolReplay
	geminiReplay    *replay.GeminiSignatureReplay
	decoder         wire.StreamDecoder
	encoder         wire.StreamEncoder
}

// NewStreamTranslator constructs a synchronous cross-wire stream translator.
func (t *Translator) NewStreamTranslator(
	source, target ir.Wire,
	tr *TranslatedRequest,
	targetDialect dialect.Dialect,
	issuer string,
) (*StreamTranslator, error) {
	srcCodec, ok := t.codecs[source]
	if !ok {
		return nil, fmt.Errorf("unsupported source wire: %s", source)
	}
	dstCodec, ok := t.codecs[target]
	if !ok {
		return nil, fmt.Errorf("unsupported target wire: %s", target)
	}

	var reqIR *ir.RequestIR
	model := ""
	estTokens := 0
	var dState dialect.State
	if tr != nil {
		reqIR = tr.RequestIR
		if reqIR != nil {
			model = reqIR.Model
		}
		estTokens = tr.EstimatedInputTokens
		dState = tr.DialectState
	}

	var tx wire.StreamFrameTransformer
	if targetDialect != nil {
		tx = targetDialect.WrapStream(dState, target)
	}

	var responseID string
	var rr *replay.ResponsesToolReplay
	var gr *replay.GeminiSignatureReplay
	if tr != nil {
		if tr.ResponseID != "" {
			responseID = tr.ResponseID
		}
		rr = tr.responsesReplay
		gr = tr.geminiReplay
	}
	return &StreamTranslator{
		dialectTx:       tx,
		responsesReplay: rr,
		geminiReplay:    gr,
		decoder: dstCodec.NewStreamDecoder(wire.ResultDecodeOptions{
			Model:      model,
			Request:    reqIR,
			Issuer:     issuer,
			Provenance: t.provenance,
		}),
		encoder: srcCodec.NewStreamEncoder(wire.StreamEncodeOptions{
			ResponseID:           responseID,
			Model:                model,
			Request:              reqIR,
			Issuer:               issuer,
			EstimatedInputTokens: estTokens,
		}),
	}, nil
}

// Feed consumes one upstream SSEFrame and returns all resulting downstream SSEFrames.
func (s *StreamTranslator) Feed(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	frames := []wire.SSEFrame{frame}
	if s.dialectTx != nil {
		var err error
		frames, err = s.dialectTx.Transform(frame)
		if err != nil {
			return nil, err
		}
	}
	var out []wire.SSEFrame
	for _, f := range frames {
		if s.responsesReplay != nil {
			var err error
			f, err = s.responsesReplay.TransformFrame(context.Background(), f)
			if err != nil {
				return nil, err
			}
		}
		evs, err := s.decoder.Feed(f)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			if s.geminiReplay != nil {
				s.geminiReplay.ObserveEvent(context.Background(), ev)
			}
			encoded, err := s.encoder.Encode(ev)
			if err != nil {
				return nil, err
			}
			out = append(out, encoded...)
		}
	}
	return out, nil
}

// Flush finalizes all stages when the upstream stream ends.
func (s *StreamTranslator) Flush() ([]wire.SSEFrame, error) {
	var out []wire.SSEFrame
	if s.dialectTx != nil {
		txFrames, err := s.dialectTx.Flush()
		if err != nil {
			return nil, err
		}
		for _, f := range txFrames {
			if s.responsesReplay != nil {
				var err error
				f, err = s.responsesReplay.TransformFrame(context.Background(), f)
				if err != nil {
					return nil, err
				}
			}
			evs, err := s.decoder.Feed(f)
			if err != nil {
				return nil, err
			}
			for _, ev := range evs {
				if s.geminiReplay != nil {
					s.geminiReplay.ObserveEvent(context.Background(), ev)
				}
				encoded, err := s.encoder.Encode(ev)
				if err != nil {
					return nil, err
				}
				out = append(out, encoded...)
			}
		}
	}
	evs, err := s.decoder.Flush()
	if err != nil {
		return nil, err
	}
	for _, ev := range evs {
		if s.geminiReplay != nil {
			s.geminiReplay.ObserveEvent(context.Background(), ev)
		}
		encoded, err := s.encoder.Encode(ev)
		if err != nil {
			return nil, err
		}
		out = append(out, encoded...)
	}
	tail, err := s.encoder.Flush()
	if err != nil {
		return nil, err
	}
	out = append(out, tail...)
	return out, nil
}
