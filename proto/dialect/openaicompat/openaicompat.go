package openaicompat

import (
	"encoding/json"
	"strings"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

// Dialect applies semantically lossless normalization required by strict OpenAI-compatible
// backends (such as DeepSeek / CodeBuddy / LobsterAI):
//   - role "developer" -> "system"
//   - object tool_choice -> string (and deletes tools when "none")
//   - max_completion_tokens -> max_tokens (when max_tokens is absent and value > 0)
//   - string image_url -> {"url": "..."}
//   - assistant content: null (without tool_calls) -> ""
//   - repacks non-tool messages interleaved between assistant.tool_calls and tool results,
//     and drops orphan tool results / unmatched tool_calls.
type Dialect struct{}

func New() Dialect { return Dialect{} }

func (Dialect) Name() string { return "openai-compat-strict" }

func (Dialect) Traits() dialect.TranslationTraits { return dialect.TranslationTraits{} }

func (Dialect) TransformRequest(_ dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireChat {
		return raw, nil, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, nil, err
	}
	NormalizePayloadMap(payload)
	out, err := json.Marshal(payload)
	return out, nil, err
}

func (Dialect) TransformResult(_ dialect.State, _ ir.Wire, raw []byte) ([]byte, error) {
	return raw, nil
}

func (Dialect) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return dialect.PassThroughStreamTransformer{}
}

// NormalizePayloadMap mutates a decoded Chat Completions payload map in place.
func NormalizePayloadMap(payload map[string]any) {
	translateMaxCompletionTokens(payload)
	normalizeToolChoice(payload)

	rawMsgs, ok := payload["messages"].([]any)
	if !ok {
		return
	}
	msgs := make([]map[string]any, 0, len(rawMsgs))
	for _, m := range rawMsgs {
		if mm, ok := m.(map[string]any); ok {
			msgs = append(msgs, mm)
		}
	}
	for _, msg := range msgs {
		if role, _ := msg["role"].(string); role == "developer" {
			msg["role"] = "system"
		}
		normalizeImageURLs(msg)
		fillNullAssistantContent(msg)
	}
	msgs = mergeConsecutiveAssistantToolCalls(msgs)
	msgs = repackToolResults(msgs)
	msgs = pruneOrphanTools(msgs)
	// Second pass: pruning orphan tool_calls can leave an assistant message with
	// `content: null` and no tool_calls, which strict backends reject.
	for _, msg := range msgs {
		fillNullAssistantContent(msg)
	}

	normalized := make([]any, len(msgs))
	for i, m := range msgs {
		normalized[i] = m
	}
	payload["messages"] = normalized
}

func translateMaxCompletionTokens(payload map[string]any) {
	alias, exists := payload["max_completion_tokens"]
	if !exists {
		return
	}
	delete(payload, "max_completion_tokens")
	if payload["max_tokens"] != nil {
		return
	}
	if f, ok := alias.(float64); ok && f > 0 && f == float64(int(f)) {
		payload["max_tokens"] = int(f)
	}
}

func normalizeToolChoice(payload map[string]any) {
	tc, exists := payload["tool_choice"]
	if !exists {
		return
	}
	suppressTools := func() {
		delete(payload, "tools")
		delete(payload, "functions")
	}
	if s, ok := tc.(string); ok {
		if strings.EqualFold(strings.TrimSpace(s), "none") {
			delete(payload, "tool_choice")
			suppressTools()
		}
		return
	}
	if m, ok := tc.(map[string]any); ok {
		typ := strings.ToLower(strings.TrimSpace(strVal(m["type"])))
		switch typ {
		case "none":
			delete(payload, "tool_choice")
			suppressTools()
		case "auto", "required":
			payload["tool_choice"] = typ
		case "function":
			name := ""
			if fn, ok := m["function"].(map[string]any); ok {
				name = strings.TrimSpace(strVal(fn["name"]))
			}
			if name == "" {
				name = strings.TrimSpace(strVal(m["name"]))
			}
			if name == "" {
				name = "auto"
			}
			payload["tool_choice"] = name
		default:
			delete(payload, "tool_choice")
		}
		return
	}
	delete(payload, "tool_choice")
}

func normalizeImageURLs(msg map[string]any) {
	parts, ok := msg["content"].([]any)
	if !ok {
		return
	}
	for _, p := range parts {
		pm, ok := p.(map[string]any)
		if !ok || pm["type"] != "image_url" {
			continue
		}
		if s, ok := pm["image_url"].(string); ok && s != "" {
			pm["image_url"] = map[string]any{"url": s}
		}
	}
}

func fillNullAssistantContent(msg map[string]any) {
	if msg["role"] != "assistant" {
		return
	}
	if content, exists := msg["content"]; !exists || content != nil {
		return
	}
	if calls, ok := msg["tool_calls"].([]any); ok && len(calls) > 0 {
		return
	}
	msg["content"] = ""
}

func toolCallIDs(msg map[string]any) map[string]bool {
	calls, ok := msg["tool_calls"].([]any)
	if !ok || len(calls) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(calls))
	for _, c := range calls {
		if cm, ok := c.(map[string]any); ok {
			if id := strVal(cm["id"]); id != "" {
				ids[id] = true
			}
		}
	}
	return ids
}

func mergeConsecutiveAssistantToolCalls(msgs []map[string]any) []map[string]any {
	if len(msgs) < 2 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		if len(out) > 0 {
			prev := out[len(out)-1]
			prevCalls, prevHas := prev["tool_calls"].([]any)
			curCalls, curHas := m["tool_calls"].([]any)
			if strVal(prev["role"]) == "assistant" && prevHas && len(prevCalls) > 0 &&
				strVal(m["role"]) == "assistant" && curHas && len(curCalls) > 0 {
				seen := toolCallIDs(prev)
				if seen == nil {
					seen = make(map[string]bool)
				}
				merged := append([]any(nil), prevCalls...)
				for _, rawCall := range curCalls {
					cm, ok := rawCall.(map[string]any)
					if ok {
						id := strVal(cm["id"])
						if id != "" {
							if seen[id] {
								continue
							}
							seen[id] = true
						}
					}
					merged = append(merged, rawCall)
				}
				prev["tool_calls"] = merged

				if curText, ok := m["content"].(string); ok && curText != "" {
					if prevText, ok := prev["content"].(string); ok && prevText != "" {
						prev["content"] = prevText + "\n\n" + curText
					} else if prev["content"] == nil || prev["content"] == "" {
						prev["content"] = curText
					}
				}
				if curReasoning, ok := m["reasoning_content"].(string); ok && curReasoning != "" {
					if prevReasoning, ok := prev["reasoning_content"].(string); ok && prevReasoning != "" {
						prev["reasoning_content"] = prevReasoning + "\n\n" + curReasoning
					} else {
						prev["reasoning_content"] = curReasoning
					}
				}
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

func repackToolResults(msgs []map[string]any) []map[string]any {
	if len(msgs) < 3 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		if strVal(m["role"]) != "assistant" {
			out = append(out, m)
			i++
			continue
		}
		expected := toolCallIDs(m)
		out = append(out, m)
		i++
		if len(expected) == 0 {
			continue
		}

		var results []map[string]any
		var between []map[string]any
		found := make(map[string]bool, len(expected))
		j := i
		for j < len(msgs) && len(found) < len(expected) {
			next := msgs[j]
			role := strVal(next["role"])
			if role == "assistant" {
				break
			}
			if role == "tool" {
				tid := strVal(next["tool_call_id"])
				if tid != "" && expected[tid] && !found[tid] {
					results = append(results, next)
					found[tid] = true
					j++
					continue
				}
			}
			between = append(between, next)
			j++
		}
		if len(results) > 0 && len(between) > 0 {
			out = append(out, results...)
			out = append(out, between...)
			i = j
		}
	}
	return out
}

// pruneOrphanTools enforces strict adjacency-scoped, symmetric bidirectional pairing between each
// assistant.tool_calls message and its immediately following contiguous role="tool" messages:
//   - Drops tool messages not immediately preceded by a matching assistant call (even if the ID exists elsewhere)
//   - Deduplicates repeated role="tool" messages for the same tool_call_id
//   - Symmetrically removes unmatched or duplicate calls from assistant.tool_calls (deleting tool_calls if empty)
func pruneOrphanTools(msgs []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		role := strVal(m["role"])
		if role == "tool" {
			// Orphan tool message not immediately preceded by a matching assistant.tool_calls
			i++
			continue
		}
		calls, hasCalls := m["tool_calls"].([]any)
		if role != "assistant" || !hasCalls || len(calls) == 0 {
			out = append(out, m)
			i++
			continue
		}

		want := toolCallIDs(m)
		var matchedResults []map[string]any
		matchedIDs := make(map[string]bool, len(want))
		j := i + 1
		for j < len(msgs) && strVal(msgs[j]["role"]) == "tool" {
			tm := msgs[j]
			tid := strVal(tm["tool_call_id"])
			if tid != "" && want[tid] && !matchedIDs[tid] {
				matchedIDs[tid] = true
				matchedResults = append(matchedResults, tm)
			}
			j++
		}

		seenCalls := make(map[string]bool, len(matchedIDs))
		keptCalls := make([]any, 0, len(matchedIDs))
		for _, rawCall := range calls {
			cm, ok := rawCall.(map[string]any)
			if !ok {
				continue
			}
			id := strVal(cm["id"])
			if id == "" || !matchedIDs[id] || seenCalls[id] {
				continue
			}
			seenCalls[id] = true
			keptCalls = append(keptCalls, rawCall)
		}
		if len(keptCalls) == 0 {
			delete(m, "tool_calls")
		} else {
			m["tool_calls"] = keptCalls
		}

		out = append(out, m)
		out = append(out, matchedResults...)
		i = j
	}
	return out
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}
