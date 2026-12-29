package codex

import (
	"encoding/json"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

var unsupportedCodexFields = []string{
	"previous_response_id",
	"prompt_cache_retention",
	"prompt_cache_options",
	"safety_identifier",
	"max_output_tokens",
	"max_completion_tokens",
	"temperature",
	"top_p",
	"truncation",
	"user",
	"context_management",
}

// Dialect implements OpenAI Codex /responses outbound body normalization:
//   - strips unsupported parameters
//   - forces stream: true and store: false
//   - preserves client include[] and appends "reasoning.encrypted_content"
//   - enforces Responses Lite parallel_tool_calls rules
//   - normalizes system -> developer in input[]
//   - normalizes service_tier ("fast" -> "priority", keeps priority/flex/ultrafast)
type Dialect struct{}

func New() Dialect { return Dialect{} }

func (Dialect) Name() string { return "codex" }

func (Dialect) Traits() dialect.TranslationTraits {
	return dialect.TranslationTraits{StripPreviousResponseID: true}
}

func resolveServiceTier(v string) string {
	if v == "fast" {
		return "priority"
	}
	switch v {
	case "priority", "flex", "ultrafast":
		return v
	default:
		return ""
	}
}

func (Dialect) TransformRequest(ctx dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireResponses {
		return raw, nil, nil
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw, nil, err
	}
	if ctx.Model != "" {
		body["model"] = ctx.Model
	}
	body["stream"] = true
	body["store"] = false

	if _, ok := body["instructions"].(string); !ok {
		body["instructions"] = ""
	}

	// Ensure include carries reasoning.encrypted_content without dropping client items
	var inc []string
	hasEnc := false
	if rawInc, ok := body["include"].([]any); ok {
		for _, v := range rawInc {
			if s, ok := v.(string); ok {
				inc = append(inc, s)
				if s == "reasoning.encrypted_content" {
					hasEnc = true
				}
			}
		}
	}
	if !hasEnc {
		inc = append(inc, "reasoning.encrypted_content")
	}
	body["include"] = inc

	// parallel_tool_calls resolution
	tools, _ := body["tools"].([]any)
	if ctx.ResponsesLite {
		body["parallel_tool_calls"] = false
	} else if len(tools) == 0 {
		delete(body, "parallel_tool_calls")
	} else if _, ok := body["parallel_tool_calls"].(bool); !ok {
		body["parallel_tool_calls"] = true
	}

	// Default reasoning summary to "auto" when reasoning object is present without summary
	if r, ok := body["reasoning"].(map[string]any); ok {
		if _, hasSummary := r["summary"]; !hasSummary {
			r["summary"] = "auto"
		}
	}

	// Strip unsupported fields
	for _, k := range unsupportedCodexFields {
		delete(body, k)
	}

	// Normalize service_tier
	tierSrc := ctx.ServiceTier
	if existing, ok := body["service_tier"].(string); ok && existing != "" {
		tierSrc = existing
	}
	if tier := resolveServiceTier(tierSrc); tier != "" {
		body["service_tier"] = tier
	} else {
		delete(body, "service_tier")
	}

	// Normalize role "system" -> "developer" in input array
	if items, ok := body["input"].([]any); ok {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok && m["role"] == "system" {
				m["role"] = "developer"
			}
		}
	}

	out, err := json.Marshal(body)
	return out, nil, err
}

func (Dialect) TransformResult(_ dialect.State, _ ir.Wire, raw []byte) ([]byte, error) {
	return raw, nil
}

func (Dialect) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return dialect.PassThroughStreamTransformer{}
}
