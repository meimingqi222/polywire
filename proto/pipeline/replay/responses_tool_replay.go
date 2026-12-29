package replay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	responsesToolNamespace = "responses-tool-replay-v1"
	responsesToolTTL       = time.Hour
	maxReplayBatchBytes    = 120 * 1024
)

var replayCallIDRe = regexp.MustCompile(`^call_rp_([a-f0-9]{32})_(\d+)$`)

type replayBatchItem struct {
	Index int            `json:"index"`
	Item  map[string]any `json:"item"`
}

type replayBatch struct {
	Items []replayBatchItem `json:"items"`
}

// ResponsesToolReplay transparently carries a Responses upstream's encrypted reasoning items
// across stateless Chat/Messages tool-call loops by encoding a scoped lookup token into call_id
// (`call_rp_<token>_<index>`) and restoring the original reasoning + call_id on the next turn.
type ResponsesToolReplay struct {
	store        Store
	scope        string
	token        string
	items        map[int]map[string]any
	itemIndices  map[string]int
	carried      map[int]bool
	nextIndex    int
	hasReasoning bool
}

// NewResponsesToolReplay constructs a per-turn ResponsesToolReplay bridge bound to scope.
func NewResponsesToolReplay(store Store, scope string) *ResponsesToolReplay {
	var rnd [16]byte
	_, _ = rand.Read(rnd[:])
	return &ResponsesToolReplay{
		store:       store,
		scope:       scope,
		token:       hex.EncodeToString(rnd[:]),
		items:       make(map[int]map[string]any),
		itemIndices: make(map[string]int),
		carried:     make(map[int]bool),
	}
}

func (r *ResponsesToolReplay) cacheKey(token string) string {
	return hashKey(r.scope, token)
}

func sameToolCall(left, right map[string]any) bool {
	if strVal(left["name"]) != strVal(right["name"]) || strVal(left["namespace"]) != strVal(right["namespace"]) {
		return false
	}
	la, lok := left["arguments"].(string)
	ra, rok := right["arguments"].(string)
	if !lok || !rok {
		return false
	}
	if la == ra {
		return true
	}
	var lv, rv any
	if json.Unmarshal([]byte(la), &lv) != nil || json.Unmarshal([]byte(ra), &rv) != nil {
		return false
	}
	return reflect.DeepEqual(lv, rv)
}

// RestoreRequest scans a Responses request payload for carried `call_rp_` IDs,
// verifies unmodified tool calls, reinserts the original encrypted reasoning items,
// restores original call_ids on both function_call and function_call_output,
// and ensures "reasoning.encrypted_content" is requested in `include`.
func (r *ResponsesToolReplay) RestoreRequest(ctx context.Context, raw []byte) ([]byte, error) {
	if r.store == nil {
		return raw, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, err
	}
	rawInput, ok := payload["input"].([]any)
	if !ok {
		return raw, nil
	}

	clientCalls := make(map[string]map[string]any)
	for _, v := range rawInput {
		if m, ok := v.(map[string]any); ok && m["type"] == "function_call" {
			if cid := strVal(m["call_id"]); cid != "" {
				clientCalls[cid] = m
			}
		}
	}

	batches := make(map[string]*replayBatch)
	restored := make(map[string]bool)
	callIDs := make(map[string]string)

	out := make([]any, 0, len(rawInput))
	stepStart := 0

	for _, v := range rawInput {
		item, ok := v.(map[string]any)
		if !ok {
			out = append(out, v)
			continue
		}
		if item["type"] == "function_call" {
			clientID := strVal(item["call_id"])
			if m := replayCallIDRe.FindStringSubmatch(clientID); len(m) == 3 {
				token := m[1]
				idx, _ := strconv.Atoi(m[2])
				batch, loaded := batches[token]
				if !loaded {
					if data, hit := r.store.Get(ctx, responsesToolNamespace, r.cacheKey(token)); hit {
						var b replayBatch
						if json.Unmarshal(data, &b) == nil {
							tampered := false
							for _, part := range b.Items {
								if part.Item["type"] == "function_call" {
									cid := fmt.Sprintf("call_rp_%s_%d", token, part.Index)
									if client, present := clientCalls[cid]; present && !sameToolCall(client, part.Item) {
										tampered = true
										break
									}
								}
							}
							if !tampered {
								batch = &b
							}
						}
					}
					batches[token] = batch
				}

				var origCall map[string]any
				if batch != nil {
					for _, part := range batch.Items {
						if part.Index == idx {
							origCall = part.Item
							break
						}
					}
				}
				if origCall != nil && origCall["type"] == "function_call" && sameToolCall(item, origCall) {
					var toInsert []any
					for _, part := range batch.Items {
						if part.Index < idx && part.Item["type"] == "reasoning" {
							rk := fmt.Sprintf("%s:%d", token, part.Index)
							if !restored[rk] {
								restored[rk] = true
								toInsert = append(toInsert, cloneMap(part.Item))
							}
						}
					}
					if len(toInsert) > 0 {
						// Insert reasoning items at stepStart
						out = append(out, make([]any, len(toInsert))...)
						copy(out[stepStart+len(toInsert):], out[stepStart:])
						copy(out[stepStart:], toInsert)
					}
					origID := strVal(origCall["call_id"])
					if origID == "" {
						origID = clientID
					}
					callIDs[clientID] = origID
					out = append(out, cloneMap(origCall))
					stepStart = len(out)
					continue
				}
			}
		}

		if item["type"] == "function_call_output" {
			cp := cloneMap(item)
			if orig, ok := callIDs[strVal(item["call_id"])]; ok {
				cp["call_id"] = orig
			}
			out = append(out, cp)
		} else {
			out = append(out, item)
		}

		if item["type"] == "function_call" || (item["type"] != "reasoning" && item["role"] != "assistant") {
			stepStart = len(out)
		}
	}

	payload["input"] = out
	// Ensure reasoning.encrypted_content is included
	var inc []any
	hasEnc := false
	if existing, ok := payload["include"].([]any); ok {
		inc = append(inc, existing...)
		for _, v := range existing {
			if v == "reasoning.encrypted_content" {
				hasEnc = true
			}
		}
	}
	if !hasEnc {
		inc = append(inc, "reasoning.encrypted_content")
	}
	payload["include"] = inc
	return json.Marshal(payload)
}

func (r *ResponsesToolReplay) observe(item map[string]any, hint *int) int {
	id := strVal(item["id"])
	if id == "" {
		id = strVal(item["call_id"])
	}
	idx := -1
	if hint != nil {
		idx = *hint
	} else if id != "" {
		if prev, ok := r.itemIndices[id]; ok {
			idx = prev
		}
	}
	if idx < 0 {
		idx = r.nextIndex
		r.nextIndex++
	}
	if idx+1 > r.nextIndex {
		r.nextIndex = idx + 1
	}
	if id != "" {
		r.itemIndices[id] = idx
	}
	if item["type"] == "reasoning" {
		r.hasReasoning = true
	}
	if prev, ok := r.items[idx]; ok &&
		item["type"] == "reasoning" && prev["type"] == "reasoning" &&
		strVal(prev["id"]) == strVal(item["id"]) &&
		strVal(prev["encrypted_content"]) != "" && strVal(item["encrypted_content"]) == "" {
		return idx
	}
	if item["type"] == "reasoning" || item["type"] == "function_call" {
		r.items[idx] = cloneMap(item)
	}
	return idx
}

func (r *ResponsesToolReplay) carry(item map[string]any, idx int) map[string]any {
	if item["type"] != "function_call" {
		return item
	}
	r.carried[idx] = true
	cp := cloneMap(item)
	cp["call_id"] = fmt.Sprintf("call_rp_%s_%d", r.token, idx)
	return cp
}

func (r *ResponsesToolReplay) rewriteResponseMap(ctx context.Context, resp map[string]any) bool {
	output, ok := resp["output"].([]any)
	if !ok {
		return false
	}
	for i, v := range output {
		if item, ok := v.(map[string]any); ok {
			idx := i
			r.observe(item, &idx)
		}
	}
	if !r.hasReasoning && len(r.carried) == 0 {
		return false
	}
	rewritten := make([]any, len(output))
	for i, v := range output {
		if item, ok := v.(map[string]any); ok {
			rewritten[i] = r.carry(item, i)
		} else {
			rewritten[i] = v
		}
	}
	if r.hasReasoning && len(r.carried) > 0 && resp["status"] == "completed" && r.store != nil {
		indices := make([]int, 0, len(r.items))
		for k := range r.items {
			indices = append(indices, k)
		}
		sort.Ints(indices)
		batch := replayBatch{Items: make([]replayBatchItem, 0, len(indices))}
		for _, idx := range indices {
			batch.Items = append(batch.Items, replayBatchItem{Index: idx, Item: r.items[idx]})
		}
		if b, err := json.Marshal(batch); err == nil && len(b) <= maxReplayBatchBytes {
			r.store.Set(ctx, responsesToolNamespace, r.cacheKey(r.token), b, responsesToolTTL)
		}
	}
	resp["output"] = rewritten
	return true
}

// WrapResult rewrites a non-streaming Responses JSON body and stores its replay batch.
func (r *ResponsesToolReplay) WrapResult(ctx context.Context, raw []byte) ([]byte, error) {
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return raw, err
	}
	if !r.rewriteResponseMap(ctx, resp) {
		return raw, nil
	}
	return json.Marshal(resp)
}

// TransformFrame synchronously intercepts Responses SSE frames without goroutines.
func (r *ResponsesToolReplay) TransformFrame(ctx context.Context, frame wire.SSEFrame) (wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return frame, nil
	}
	if !bytes.Contains(trimmed, []byte("response.output_item.")) &&
		!bytes.Contains(trimmed, []byte("response.completed")) &&
		!bytes.Contains(trimmed, []byte("response.incomplete")) {
		return frame, nil
	}
	var packet map[string]any
	if err := json.Unmarshal(trimmed, &packet); err != nil {
		return frame, nil
	}
	typ := strVal(packet["type"])
	changed := false
	switch typ {
	case "response.output_item.added", "response.output_item.done":
		if item, ok := packet["item"].(map[string]any); ok {
			var hint *int
			if f, ok := packet["output_index"].(float64); ok {
				i := int(f)
				hint = &i
			}
			idx := r.observe(item, hint)
			carried := r.carry(item, idx)
			packet["item"] = carried
			changed = true
		}
	case "response.completed", "response.incomplete":
		if resp, ok := packet["response"].(map[string]any); ok {
			if r.rewriteResponseMap(ctx, resp) {
				changed = true
			}
		}
	}
	if !changed {
		return frame, nil
	}
	b, err := json.Marshal(packet)
	if err != nil {
		return frame, err
	}
	return wire.SSEFrame{Event: frame.Event, Data: b, ID: frame.ID}, nil
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func cloneMap(m map[string]any) map[string]any {
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var cp map[string]any
	_ = json.Unmarshal(b, &cp)
	return cp
}
