package dialect

import (
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

// TranslationTraits declares provider-level semantic traits that steer cross-wire translation
// without hard-coding provider names inside the protocol core.
type TranslationTraits struct {
	StripPreviousResponseID    bool
	OwnsPromptCache            bool
	RejectsHistoricalReasoning bool
	PreservesReasoningOrder    bool
	PreservesReasoningEffort   bool
	PromptsForJsonObject       bool
	AcceptsFiles               bool
}

// Context carries per-request metadata into a Dialect transform.
type Context struct {
	Model         string
	Issuer        string
	ResponsesLite bool
	ServiceTier   string
}

// State is opaque per-request state passed from TransformRequest to TransformResult / WrapStream.
type State any

// Dialect performs pure protocol-level request/response normalization on top of a public wire.
type Dialect interface {
	Name() string
	Traits() TranslationTraits
	TransformRequest(ctx Context, w ir.Wire, raw []byte) ([]byte, State, error)
	TransformResult(state State, w ir.Wire, raw []byte) ([]byte, error)
	WrapStream(state State, w ir.Wire) wire.StreamFrameTransformer
}

// PassThroughStreamTransformer returns frames untouched.
type PassThroughStreamTransformer struct{}

func (PassThroughStreamTransformer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	return []wire.SSEFrame{frame}, nil
}

func (PassThroughStreamTransformer) Flush() ([]wire.SSEFrame, error) { return nil, nil }
