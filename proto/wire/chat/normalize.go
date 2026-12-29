package chat

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/meimingqi222/polywire/proto/wire"
)

// NormalizeChunkJSON maps non-standard reasoning aliases (reasoning_text, reasoning, thinking,
// and content-part reasoning blocks) to canonical reasoning_content and strips duplicate source keys.
// Returns the input slice untouched when no change is required.
func NormalizeChunkJSON(raw []byte) ([]byte, error) {
	var chunk map[string]any
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return raw, nil
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) == 0 {
		return raw, nil
	}
	changed := false
	for _, c := range choices {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		delta, ok := cm["delta"].(map[string]any)
		if !ok {
			continue
		}
		if normalizeReasoningMap(delta) {
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(chunk)
}

// NormalizeResponseJSON maps non-standard reasoning aliases on non-streaming ChatCompletionResponse
// messages to canonical reasoning_content and removes duplicate source alias keys.
func NormalizeResponseJSON(raw []byte) ([]byte, error) {
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return raw, nil
	}
	choices, ok := resp["choices"].([]any)
	if !ok || len(choices) == 0 {
		return raw, nil
	}
	changed := false
	for _, c := range choices {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		msg, ok := cm["message"].(map[string]any)
		if !ok {
			continue
		}
		if normalizeReasoningMap(msg) {
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(resp)
}

func normalizeReasoningMap(m map[string]any) bool {
	_, hasRT := m["reasoning_text"]
	_, hasR := m["reasoning"]
	_, hasT := m["thinking"]
	hasAliasKey := hasRT || hasR || hasT

	canonical, _ := m["reasoning_content"].(string)
	rt, _ := m["reasoning_text"].(string)
	r, _ := m["reasoning"].(string)
	th, _ := m["thinking"].(string)

	var reasoningParts []map[string]any
	var visibleParts []any
	var partsText strings.Builder
	contentArr, isArr := m["content"].([]any)
	if isArr {
		for _, item := range contentArr {
			pm, ok := item.(map[string]any)
			if ok && (pm["type"] == "reasoning" || pm["type"] == "thinking") {
				reasoningParts = append(reasoningParts, pm)
				if b, err := json.Marshal(pm); err == nil {
					var cp ContentPart
					if json.Unmarshal(b, &cp) == nil {
						partsText.WriteString(ExtractReasoningBlockText(cp))
					}
				}
			} else {
				visibleParts = append(visibleParts, item)
			}
		}
	}

	resolved := canonical
	if resolved == "" {
		resolved = ExtractReasoningTextAlias(rt, canonical, r, th)
	}
	if resolved == "" {
		resolved = partsText.String()
	}

	if resolved == "" && len(reasoningParts) == 0 {
		return false
	}
	if !hasAliasKey && canonical == resolved && len(reasoningParts) == 0 {
		return false
	}

	if resolved != "" {
		m["reasoning_content"] = resolved
	}
	if len(reasoningParts) > 0 && isArr {
		// Flatten visible text-only content arrays back to string (or null if empty)
		allText := true
		var visBuf strings.Builder
		for _, vp := range visibleParts {
			vm, ok := vp.(map[string]any)
			if !ok || (vm["type"] != "text" && vm["type"] != "output_text") {
				allText = false
				break
			}
			if s, ok := vm["text"].(string); ok {
				visBuf.WriteString(s)
			}
		}
		if allText {
			if visBuf.Len() == 0 {
				m["content"] = nil
			} else {
				m["content"] = visBuf.String()
			}
		} else {
			m["content"] = visibleParts
		}

		// Preserve multi-block or signed reasoning in reasoning_details when absent
		existingDetails, _ := m["reasoning_details"].([]any)
		hasSigned := false
		for _, rp := range reasoningParts {
			if sig, _ := rp["signature"].(string); sig != "" {
				hasSigned = true
				break
			}
		}
		if len(existingDetails) == 0 && (len(reasoningParts) > 1 || hasSigned) {
			details := make([]map[string]any, 0, len(reasoningParts))
			for _, rp := range reasoningParts {
				var cp ContentPart
				if b, err := json.Marshal(rp); err == nil {
					_ = json.Unmarshal(b, &cp)
				}
				entry := map[string]any{
					"type": "reasoning.text",
					"text": ExtractReasoningBlockText(cp),
				}
				if sig, _ := rp["signature"].(string); sig != "" {
					entry["signature"] = sig
				}
				details = append(details, entry)
			}
			m["reasoning_details"] = details
		}
	}
	delete(m, "reasoning_text")
	delete(m, "reasoning")
	delete(m, "thinking")
	return true
}

// StreamNormalizer wraps Chat SSE chunks to normalize reasoning aliases synchronously.
type StreamNormalizer struct{}

func NewStreamNormalizer() StreamNormalizer { return StreamNormalizer{} }

func (StreamNormalizer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return []wire.SSEFrame{frame}, nil
	}
	norm, err := NormalizeChunkJSON(frame.Data)
	if err != nil {
		return []wire.SSEFrame{frame}, err
	}
	return []wire.SSEFrame{{Event: frame.Event, Data: norm, ID: frame.ID}}, nil
}

func (StreamNormalizer) Flush() ([]wire.SSEFrame, error) { return nil, nil }
