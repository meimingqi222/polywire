package copilot

import (
	"encoding/json"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

// Dialect handles GitHub Copilot-specific Chat Completions parameter sanitization.
type Dialect struct{}

func New() Dialect { return Dialect{} }

func (Dialect) Name() string { return "copilot" }

func (Dialect) Traits() dialect.TranslationTraits { return dialect.TranslationTraits{} }

// SanitizeReasoningEffort strips intermediate "none"/"auto" values and clamps "max" -> "xhigh".
func SanitizeReasoningEffort(effort string) string {
	switch effort {
	case "none", "auto":
		return ""
	case "max":
		return "xhigh"
	default:
		return effort
	}
}

func (Dialect) TransformRequest(_ dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireChat {
		return raw, nil, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, nil, err
	}
	effort, ok := payload["reasoning_effort"].(string)
	if !ok {
		return raw, nil, nil
	}
	sanitized := SanitizeReasoningEffort(effort)
	if sanitized == effort {
		return raw, nil, nil
	}
	if sanitized == "" {
		delete(payload, "reasoning_effort")
	} else {
		payload["reasoning_effort"] = sanitized
	}
	out, err := json.Marshal(payload)
	return out, nil, err
}

func (Dialect) TransformResult(_ dialect.State, _ ir.Wire, raw []byte) ([]byte, error) {
	return raw, nil
}

func (Dialect) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return dialect.PassThroughStreamTransformer{}
}
