package anthropic

import (
	"encoding/json"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

const maxCacheBreakpoints = 4

// PromptCacheDialect injects Anthropic ephemeral prompt-cache breakpoints (up to 4)
// on Messages payloads when the upstream does not place its own breakpoints,
// while preserving any caller-supplied breakpoints.
type PromptCacheDialect struct {
	TTL string // "" (default 5m) or "1h"
}

func NewPromptCacheDialect() PromptCacheDialect { return PromptCacheDialect{} }

func (PromptCacheDialect) Name() string { return "anthropic-prompt-cache" }

func (PromptCacheDialect) Traits() dialect.TranslationTraits { return dialect.TranslationTraits{} }

func (d PromptCacheDialect) TransformRequest(_ dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireMessages {
		return raw, nil, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, nil, err
	}
	ApplyPromptCaching(payload, d.TTL)
	out, err := json.Marshal(payload)
	return out, nil, err
}

func (PromptCacheDialect) TransformResult(_ dialect.State, _ ir.Wire, raw []byte) ([]byte, error) {
	return raw, nil
}

func (PromptCacheDialect) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return dialect.PassThroughStreamTransformer{}
}

// ApplyPromptCaching places up to 4 ephemeral cache breakpoints across tools, system,
// and the trailing user message, respecting any caller-supplied cache_control breakpoints.
func ApplyPromptCaching(payload map[string]any, ttl string) {
	// Promote string system to a single text block so it can carry cache_control.
	if sysStr, ok := payload["system"].(string); ok && sysStr != "" {
		payload["system"] = []any{map[string]any{"type": "text", "text": sysStr}}
	}

	remaining := maxCacheBreakpoints - countExistingBreakpoints(payload)
	if remaining <= 0 {
		return
	}

	cc := map[string]any{"type": "ephemeral"}
	if ttl != "" {
		cc["ttl"] = ttl
	}

	// 1. Last tool definition
	if tools, ok := payload["tools"].([]any); ok && len(tools) > 0 && remaining > 0 {
		if last, ok := tools[len(tools)-1].(map[string]any); ok && last["cache_control"] == nil {
			last["cache_control"] = cc
			remaining--
		}
	}

	// 2. Last system block
	if sysBlocks, ok := payload["system"].([]any); ok && len(sysBlocks) > 0 && remaining > 0 {
		if last, ok := sysBlocks[len(sysBlocks)-1].(map[string]any); ok && last["cache_control"] == nil {
			last["cache_control"] = cc
			remaining--
		}
	}

	// 3. Last user message's final content block
	if msgs, ok := payload["messages"].([]any); ok && len(msgs) > 0 && remaining > 0 {
		for i := len(msgs) - 1; i >= 0; i-- {
			msg, ok := msgs[i].(map[string]any)
			if !ok || msg["role"] != "user" {
				continue
			}
			if str, ok := msg["content"].(string); ok && str != "" {
				msg["content"] = []any{map[string]any{"type": "text", "text": str, "cache_control": cc}}
				remaining--
				break
			}
			if blocks, ok := msg["content"].([]any); ok && len(blocks) > 0 {
				if last, ok := blocks[len(blocks)-1].(map[string]any); ok && last["cache_control"] == nil {
					last["cache_control"] = cc
					remaining--
				}
				break
			}
		}
	}
}

func countExistingBreakpoints(payload map[string]any) int {
	count := 0
	if tools, ok := payload["tools"].([]any); ok {
		for _, t := range tools {
			if tm, ok := t.(map[string]any); ok && tm["cache_control"] != nil {
				count++
			}
		}
	}
	if sysBlocks, ok := payload["system"].([]any); ok {
		for _, s := range sysBlocks {
			if sm, ok := s.(map[string]any); ok && sm["cache_control"] != nil {
				count++
			}
		}
	}
	if msgs, ok := payload["messages"].([]any); ok {
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if blocks, ok := mm["content"].([]any); ok {
				for _, b := range blocks {
					if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
						count++
					}
				}
			}
		}
	}
	return count
}
