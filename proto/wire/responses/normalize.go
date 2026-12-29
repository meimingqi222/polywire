package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/meimingqi222/polywire/proto/wire"
)

var (
	contentIndexEvents = map[string]bool{
		"response.content_part.added":               true,
		"response.content_part.done":                true,
		"response.output_text.delta":                true,
		"response.output_text.done":                 true,
		"response.output_text.annotation.added":     true,
		"response.refusal.delta":                    true,
		"response.refusal.done":                     true,
		"response.reasoning_text.delta":             true,
		"response.reasoning_text.done":              true,
		"response.audio.delta":                      true,
		"response.audio.done":                       true,
		"response.audio.transcript.delta":           true,
		"response.audio.transcript.done":            true,
		"response.code_interpreter_call_code.delta": true,
		"response.code_interpreter_call_code.done":  true,
	}
	summaryIndexEvents = map[string]bool{
		"response.reasoning_summary_part.added": true,
		"response.reasoning_summary_part.done":  true,
		"response.reasoning_summary_text.delta": true,
		"response.reasoning_summary_text.done":  true,
	}
)

type normalizedOutputState struct {
	itemID string
	callID string
}

// StreamNormalizer repairs upstream OpenAI Responses streams that omit item_id,
// content_index, summary_index, or drop tail items from response.completed.output.
// Completely synchronous and goroutine-free.
type StreamNormalizer struct {
	responseID           string
	outputs              map[int]*normalizedOutputState
	completedItemsByIdx  map[int]map[string]any
	completedItemsUnsort []map[string]any
}

func NewStreamNormalizer() *StreamNormalizer {
	return &StreamNormalizer{
		outputs:             make(map[int]*normalizedOutputState),
		completedItemsByIdx: make(map[int]map[string]any),
	}
}

func (n *StreamNormalizer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return []wire.SSEFrame{frame}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return []wire.SSEFrame{frame}, nil
	}

	changed := false
	typ := asString(parsed["type"])

	if resp := asMap(parsed["response"]); resp != nil {
		if id := asString(resp["id"]); id != "" {
			n.responseID = id
		}
	}

	if typ == "response.output_item.added" || typ == "response.output_item.done" {
		if item := asMap(parsed["item"]); item != nil {
			outIdx := asIntPtr(parsed["output_index"])
			var st *normalizedOutputState
			if outIdx != nil {
				st = n.outputs[*outIdx]
				if st == nil {
					st = &normalizedOutputState{}
					n.outputs[*outIdx] = st
				}
			}
			itemID := asString(item["id"])
			callID := asString(item["call_id"])
			if itemID == "" {
				if st != nil && st.itemID != "" {
					itemID = st.itemID
				} else if callID != "" {
					itemID = callID
				} else if outIdx != nil {
					prefix := n.responseID
					if prefix == "" {
						prefix = "resp"
					}
					itemID = fmt.Sprintf("item_%s_%d", prefix, *outIdx)
				}
				if itemID != "" {
					item["id"] = itemID
					changed = true
				}
			}
			if st != nil {
				if itemID != "" {
					st.itemID = itemID
				}
				if callID != "" {
					st.callID = callID
				}
			}
			if typ == "response.output_item.done" {
				cp := cloneShallow(item)
				if outIdx != nil {
					n.completedItemsByIdx[*outIdx] = cp
				} else {
					n.completedItemsUnsort = append(n.completedItemsUnsort, cp)
				}
			}
		}
	} else {
		// Per-item delta/part events: backfill item_id, content_index, summary_index
		if outIdx := asIntPtr(parsed["output_index"]); outIdx != nil {
			if st := n.outputs[*outIdx]; st != nil && st.itemID != "" && asString(parsed["item_id"]) == "" {
				parsed["item_id"] = st.itemID
				changed = true
			}
		}
		if contentIndexEvents[typ] && parsed["content_index"] == nil {
			parsed["content_index"] = 0
			changed = true
		}
		if summaryIndexEvents[typ] && parsed["summary_index"] == nil {
			parsed["summary_index"] = 0
			changed = true
		}
	}

	// Hydrate missing IDs or missing tail items in response.completed / response.incomplete
	if typ == "response.completed" || typ == "response.incomplete" {
		if resp := asMap(parsed["response"]); resp != nil {
			if n.hydrateCompletedOutput(resp) {
				changed = true
			}
		}
	}

	if !changed {
		return []wire.SSEFrame{frame}, nil
	}
	b, err := json.Marshal(parsed)
	if err != nil {
		return []wire.SSEFrame{frame}, err
	}
	return []wire.SSEFrame{{Event: frame.Event, Data: b, ID: frame.ID}}, nil
}

func (n *StreamNormalizer) hydrateCompletedOutput(resp map[string]any) bool {
	changed := false
	output := asSlice(resp["output"])
	if len(output) > 0 {
		for idx, val := range output {
			item := asMap(val)
			if item == nil || asString(item["id"]) != "" {
				continue
			}
			if done, ok := n.completedItemsByIdx[idx]; ok && asString(done["id"]) != "" {
				item["id"] = done["id"]
				changed = true
			}
		}
		indices := make([]int, 0, len(n.completedItemsByIdx))
		for k := range n.completedItemsByIdx {
			indices = append(indices, k)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			item := n.completedItemsByIdx[idx]
			if idx >= len(output) && !hasOutputItem(output, item) {
				output = append(output, item)
				changed = true
			}
		}
		for _, item := range n.completedItemsUnsort {
			if itemIdentity(item) != "" && !hasOutputItem(output, item) {
				output = append(output, item)
				changed = true
			}
		}
		if changed {
			resp["output"] = output
		}
		return changed
	}

	if len(n.completedItemsByIdx) == 0 && len(n.completedItemsUnsort) == 0 {
		return false
	}
	indices := make([]int, 0, len(n.completedItemsByIdx))
	for k := range n.completedItemsByIdx {
		indices = append(indices, k)
	}
	sort.Ints(indices)
	hydrated := make([]any, 0, len(indices)+len(n.completedItemsUnsort))
	for _, idx := range indices {
		hydrated = append(hydrated, n.completedItemsByIdx[idx])
	}
	for _, item := range n.completedItemsUnsort {
		hydrated = append(hydrated, item)
	}
	resp["output"] = hydrated
	return true
}

func itemIdentity(item map[string]any) string {
	if id := asString(item["id"]); id != "" {
		return "id:" + id
	}
	if callID := asString(item["call_id"]); callID != "" {
		return "call:" + callID
	}
	return ""
}

func hasOutputItem(list []any, target map[string]any) bool {
	key := itemIdentity(target)
	if key == "" {
		return false
	}
	for _, v := range list {
		if m := asMap(v); m != nil && itemIdentity(m) == key {
			return true
		}
	}
	return false
}

func cloneShallow(m map[string]any) map[string]any {
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func (n *StreamNormalizer) Flush() ([]wire.SSEFrame, error) { return nil, nil }
