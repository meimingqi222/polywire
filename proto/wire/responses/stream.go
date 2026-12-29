package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

func jsonEscapeInner(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		return string(b[1 : len(b)-1])
	}
	return ""
}

type streamPartState struct {
	id           string
	itemID       string
	kind         ir.PartKind
	text         string
	args         string
	isCustom     bool
	customInput  string
	customClosed bool
	sealed       *ir.SealedReasoning
	closed       bool
}

// StreamDecoder decodes OpenAI Responses SSE frames into IR StreamEvents without goroutines.
type StreamDecoder struct {
	opts      wire.ResultDecodeOptions
	started   bool
	ended     bool
	respID    string
	model     string
	parts     map[int]*streamPartState
	byItemID  map[string]int
	populated map[int]bool
	nextIdx   int
}

func NewStreamDecoder(opts wire.ResultDecodeOptions) *StreamDecoder {
	return &StreamDecoder{
		opts:      opts,
		model:     opts.Model,
		parts:     make(map[int]*streamPartState),
		byItemID:  make(map[string]int),
		populated: make(map[int]bool),
	}
}

func (d *StreamDecoder) resolveOutputIndex(ev map[string]any) int {
	if idx := asIntPtr(ev["output_index"]); idx != nil {
		return *idx
	}
	if itemID := asString(ev["item_id"]); itemID != "" {
		if idx, ok := d.byItemID[itemID]; ok {
			return idx
		}
	}
	return d.nextIdx
}

func (d *StreamDecoder) ensureStarted(ev map[string]any, out *[]ir.StreamEvent) {
	if d.started {
		return
	}
	d.started = true
	if resp := asMap(ev["response"]); resp != nil {
		if id := asString(resp["id"]); id != "" {
			d.respID = id
		}
		if m := asString(resp["model"]); m != "" {
			d.model = m
		}
	}
	*out = append(*out, ir.StreamEvent{
		Type:   ir.EventMessageStart,
		ID:     d.respID,
		Model:  d.model,
		Source: &ir.Source{Wire: ir.WireResponses, Model: d.model, Issuer: d.opts.Issuer},
	})
}

func (d *StreamDecoder) finishCustomInput(st *streamPartState, idx int, finalInput string, out *[]ir.StreamEvent) {
	if !st.isCustom || st.customClosed {
		return
	}
	if finalInput != "" && strings.HasPrefix(finalInput, st.customInput) && len(finalInput) > len(st.customInput) {
		suffix := finalInput[len(st.customInput):]
		st.customInput = finalInput
		escaped := jsonEscapeInner(suffix)
		st.args += escaped
		if escaped != "" {
			*out = append(*out, ir.StreamEvent{
				Type:   ir.EventPartDelta,
				PartID: st.id,
				Index:  idx,
				Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: escaped},
			})
		}
	}
	st.customClosed = true
	st.args += `"}`
	*out = append(*out, ir.StreamEvent{
		Type:   ir.EventPartDelta,
		PartID: st.id,
		Index:  idx,
		Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: `"}`},
	})
}

func (d *StreamDecoder) closeOpenParts(out *[]ir.StreamEvent) {
	indices := make([]int, 0, len(d.parts))
	for idx, st := range d.parts {
		if !st.closed {
			indices = append(indices, idx)
		}
	}
	sort.Ints(indices)
	for _, idx := range indices {
		st := d.parts[idx]
		if st.isCustom && !st.customClosed {
			d.finishCustomInput(st, idx, "", out)
		}
		st.closed = true
		*out = append(*out, ir.StreamEvent{Type: ir.EventPartEnd, PartID: st.id, Index: idx})
	}
}

func (d *StreamDecoder) Feed(frame wire.SSEFrame) ([]ir.StreamEvent, error) {
	data := bytes.TrimSpace(frame.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil, nil
	}
	var ev map[string]any
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, nil
	}
	typ := asString(ev["type"])
	src := ir.Source{Wire: ir.WireResponses, Model: d.model, Issuer: d.opts.Issuer}
	var out []ir.StreamEvent

	switch typ {
	case "response.created", "response.in_progress":
		d.ensureStarted(ev, &out)
		return out, nil

	case "response.output_item.added":
		d.ensureStarted(ev, &out)
		item := asMap(ev["item"])
		if item == nil {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		if idx >= d.nextIdx {
			d.nextIdx = idx + 1
		}
		itemID := asString(item["id"])
		if itemID != "" {
			d.byItemID[itemID] = idx
		}
		partID := itemID
		if partID == "" {
			partID = fmt.Sprintf("resp_item_%d", idx)
		}

		switch asString(item["type"]) {
		case "message":
			d.parts[idx] = &streamPartState{id: partID, itemID: itemID, kind: ir.PartKindText}
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{Type: ir.EventPartStart, PartID: partID, Index: idx, Part: ir.TextPart{}})

		case "reasoning":
			var sealed *ir.SealedReasoning
			if enc := asString(item["encrypted_content"]); enc != "" {
				b, _ := json.Marshal(item)
				sealed = ir.WithSealedIssuer(d.opts.Provenance, &ir.SealedReasoning{
					By:      ir.WireResponses,
					Issuer:  d.opts.Issuer,
					Payload: b,
				})
				if d.opts.Provenance != nil && sealed.Issuer != "" {
					d.opts.Provenance.RememberSealedOrigin(sealed)
				}
			}
			d.parts[idx] = &streamPartState{id: partID, itemID: itemID, kind: ir.PartKindThinking, sealed: sealed}
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartStart,
				PartID: partID,
				Index:  idx,
				Part:   ir.ThinkingPart{ID: itemID, Sealed: sealed, Source: src},
			})

		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = itemID
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", idx)
			}
			ns := asString(item["namespace"])
			name := asString(item["name"])
			if name == "" {
				name = "unknown_function"
			}
			args := asString(item["arguments"])
			d.parts[idx] = &streamPartState{id: partID, itemID: itemID, kind: ir.PartKindToolCall, args: args}
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartStart,
				PartID: partID,
				Index:  idx,
				Part: ir.ToolCallPart{
					ID:           callID,
					Name:         flatToolName(ns, name),
					Arguments:    args,
					Namespace:    ns,
					OriginalName: name,
				},
			})

		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = itemID
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", idx)
			}
			ns := asString(item["namespace"])
			name := asString(item["name"])
			if name == "" {
				name = "unknown_function"
			}
			initialInput := asString(item["input"])
			argsPrefix := `{"input":"` + jsonEscapeInner(initialInput)
			d.parts[idx] = &streamPartState{
				id:          partID,
				itemID:      itemID,
				kind:        ir.PartKindToolCall,
				args:        argsPrefix,
				isCustom:    true,
				customInput: initialInput,
			}
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartStart,
				PartID: partID,
				Index:  idx,
				Part: ir.ToolCallPart{
					ID:            callID,
					Name:          flatToolName(ns, name),
					Arguments:     argsPrefix,
					Namespace:     ns,
					OriginalName:  name,
					ResponsesType: ir.ResponsesToolCustom,
				},
			})
		}
		return out, nil

	case "response.output_text.delta", "response.refusal.delta":
		d.ensureStarted(ev, &out)
		delta := asString(ev["delta"])
		if delta == "" {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok {
			if idx >= d.nextIdx {
				d.nextIdx = idx + 1
			}
			partID := asString(ev["item_id"])
			if partID == "" {
				partID = fmt.Sprintf("text_%d", idx)
			}
			st = &streamPartState{id: partID, itemID: asString(ev["item_id"]), kind: ir.PartKindText}
			d.parts[idx] = st
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{Type: ir.EventPartStart, PartID: st.id, Index: idx, Part: ir.TextPart{}})
		}
		st.text += delta
		out = append(out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: st.id,
			Index:  idx,
			Delta:  &ir.PartDelta{Type: ir.DeltaText, Text: delta},
		})
		return out, nil

	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		d.ensureStarted(ev, &out)
		delta := asString(ev["delta"])
		if delta == "" {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok {
			if idx >= d.nextIdx {
				d.nextIdx = idx + 1
			}
			partID := asString(ev["item_id"])
			if partID == "" {
				partID = fmt.Sprintf("reasoning_%d", idx)
			}
			st = &streamPartState{id: partID, itemID: asString(ev["item_id"]), kind: ir.PartKindThinking}
			d.parts[idx] = st
			d.populated[idx] = true
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartStart,
				PartID: st.id,
				Index:  idx,
				Part:   ir.ThinkingPart{ID: st.itemID, Source: src},
			})
		}
		st.text += delta
		out = append(out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: st.id,
			Index:  idx,
			Delta:  &ir.PartDelta{Type: ir.DeltaThinking, Text: delta},
		})
		return out, nil

	case "response.function_call_arguments.delta":
		d.ensureStarted(ev, &out)
		delta := asString(ev["delta"])
		if delta == "" {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok || st.kind != ir.PartKindToolCall || st.isCustom {
			return out, nil
		}
		st.args += delta
		out = append(out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: st.id,
			Index:  idx,
			Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: delta},
		})
		return out, nil

	case "response.function_call_arguments.done":
		d.ensureStarted(ev, &out)
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok || st.kind != ir.PartKindToolCall || st.isCustom || st.closed {
			return out, nil
		}
		finalArgs := asString(ev["arguments"])
		if finalArgs != "" && strings.HasPrefix(finalArgs, st.args) && len(finalArgs) > len(st.args) {
			suffix := finalArgs[len(st.args):]
			st.args = finalArgs
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartDelta,
				PartID: st.id,
				Index:  idx,
				Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: suffix},
			})
		}
		return out, nil

	case "response.custom_tool_call_input.delta":
		d.ensureStarted(ev, &out)
		delta := asString(ev["delta"])
		if delta == "" {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok || !st.isCustom || st.customClosed {
			return out, nil
		}
		st.customInput += delta
		escaped := jsonEscapeInner(delta)
		if escaped == "" {
			return out, nil
		}
		st.args += escaped
		out = append(out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: st.id,
			Index:  idx,
			Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: escaped},
		})
		return out, nil

	case "response.custom_tool_call_input.done":
		d.ensureStarted(ev, &out)
		idx := d.resolveOutputIndex(ev)
		st, ok := d.parts[idx]
		if !ok || !st.isCustom || st.closed {
			return out, nil
		}
		d.finishCustomInput(st, idx, asString(ev["input"]), &out)
		return out, nil

	case "response.output_item.done":
		d.ensureStarted(ev, &out)
		item := asMap(ev["item"])
		if item == nil {
			return out, nil
		}
		idx := d.resolveOutputIndex(ev)
		itemType := asString(item["type"])

		if itemType == "image_generation_call" {
			if !d.populated[idx] {
				if img, ok := imagePartFromGenerationCall(item); ok {
					d.populated[idx] = true
					partID := img.ID
					if partID == "" {
						partID = fmt.Sprintf("img_%d", idx)
					}
					out = append(out,
						ir.StreamEvent{Type: ir.EventPartStart, PartID: partID, Index: idx, Part: img},
						ir.StreamEvent{Type: ir.EventPartEnd, PartID: partID, Index: idx},
					)
				}
			}
			return out, nil
		}

		st, exists := d.parts[idx]
		if exists && !st.closed {
			// Emit any trailing text/args/sealed not yet sent via deltas
			switch itemType {
			case "function_call":
				finalArgs := asString(item["arguments"])
				if finalArgs != "" && strings.HasPrefix(finalArgs, st.args) && len(finalArgs) > len(st.args) {
					suffix := finalArgs[len(st.args):]
					st.args = finalArgs
					out = append(out, ir.StreamEvent{
						Type:   ir.EventPartDelta,
						PartID: st.id,
						Index:  idx,
						Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: suffix},
					})
				}
			case "custom_tool_call":
				d.finishCustomInput(st, idx, asString(item["input"]), &out)
			case "reasoning":
				finalText := GetReasoningText(item)
				if finalText != "" && strings.HasPrefix(finalText, st.text) && len(finalText) > len(st.text) {
					suffix := finalText[len(st.text):]
					st.text = finalText
					out = append(out, ir.StreamEvent{
						Type:   ir.EventPartDelta,
						PartID: st.id,
						Index:  idx,
						Delta:  &ir.PartDelta{Type: ir.DeltaThinking, Text: suffix},
					})
				}
				if enc := asString(item["encrypted_content"]); enc != "" && st.sealed == nil {
					b, _ := json.Marshal(item)
					sealed := ir.WithSealedIssuer(d.opts.Provenance, &ir.SealedReasoning{
						By:      ir.WireResponses,
						Issuer:  d.opts.Issuer,
						Payload: b,
					})
					if d.opts.Provenance != nil && sealed.Issuer != "" {
						d.opts.Provenance.RememberSealedOrigin(sealed)
					}
					st.sealed = sealed
					out = append(out, ir.StreamEvent{
						Type:   ir.EventPartDelta,
						PartID: st.id,
						Index:  idx,
						Delta:  &ir.PartDelta{Type: ir.DeltaSealed, Sealed: sealed},
					})
				}
			}
			st.closed = true
			out = append(out, ir.StreamEvent{Type: ir.EventPartEnd, PartID: st.id, Index: idx})
		} else if !d.populated[idx] {
			// Single-shot item only appearing on done (e.g. web_search_call or unstreamed message)
			d.populated[idx] = true
			single := decodeResponsesMap(map[string]any{"output": []any{item}, "model": d.model}, d.opts)
			for _, p := range single.Parts {
				pIdx := idx
				if pIdx >= d.nextIdx {
					d.nextIdx = pIdx + 1
				}
				partID := asString(item["id"])
				if partID == "" {
					partID = fmt.Sprintf("done_%d", pIdx)
				}
				out = append(out,
					ir.StreamEvent{Type: ir.EventPartStart, PartID: partID, Index: pIdx, Part: p},
					ir.StreamEvent{Type: ir.EventPartEnd, PartID: partID, Index: pIdx},
				)
			}
		}
		return out, nil

	case "response.completed", "response.incomplete":
		d.ensureStarted(ev, &out)
		resp := asMap(ev["response"])
		if resp != nil {
			// Hydrate any terminal items not yet emitted
			for idx, rawItem := range asSlice(resp["output"]) {
				if d.populated[idx] {
					continue
				}
				d.populated[idx] = true
				single := decodeResponsesMap(map[string]any{"output": []any{rawItem}, "model": d.model}, d.opts)
				for _, p := range single.Parts {
					partID := fmt.Sprintf("terminal_%d", idx)
					out = append(out,
						ir.StreamEvent{Type: ir.EventPartStart, PartID: partID, Index: idx, Part: p},
						ir.StreamEvent{Type: ir.EventPartEnd, PartID: partID, Index: idx},
					)
				}
			}
			d.closeOpenParts(&out)
			if u := decodeResponsesUsage(asMap(resp["usage"])); u != nil {
				out = append(out, ir.StreamEvent{Type: ir.EventUsage, Usage: u})
			}
			stop := decodeResponsesStop(resp)
			status := ir.StatusCompleted
			if typ == "response.incomplete" || asString(resp["status"]) == "incomplete" {
				status = ir.StatusIncomplete
			}
			d.ended = true
			out = append(out, ir.StreamEvent{Type: ir.EventMessageEnd, Stop: stop, Status: status})
		}
		return out, nil

	case "response.failed", "error":
		d.ended = true
		resp := asMap(ev["response"])
		if resp != nil {
			if u := decodeResponsesUsage(asMap(resp["usage"])); u != nil {
				out = append(out, ir.StreamEvent{Type: ir.EventUsage, Usage: u})
			}
		}
		errMap := asMap(ev["error"])
		if errMap == nil && resp != nil {
			errMap = asMap(resp["error"])
		}
		errType := asString(errMap["type"])
		if errType == "" {
			errType = "api_error"
		}
		errMsg := asString(errMap["message"])
		if errMsg == "" {
			errMsg = "Responses stream failed"
		}
		out = append(out, ir.StreamEvent{
			Type:  ir.EventError,
			Error: &ir.ErrorInfo{Type: errType, Message: errMsg},
		})
		return out, nil
	}
	return out, nil
}

func (d *StreamDecoder) Flush() ([]ir.StreamEvent, error) {
	if !d.started || d.ended {
		return nil, nil
	}
	d.ended = true
	var out []ir.StreamEvent
	d.closeOpenParts(&out)
	out = append(out, ir.StreamEvent{
		Type:   ir.EventMessageEnd,
		Stop:   &ir.Stop{Reason: ir.StopIncomplete},
		Status: ir.StatusIncomplete,
	})
	return out, nil
}

type encPartState struct {
	partID      string
	outputIndex int
	itemID      string
	kind        ir.PartKind
	part        ir.Part
	textBuf     strings.Builder
	argsBuf     strings.Builder
	customDec   *CustomToolInputDecoder
	sealed      *ir.SealedReasoning
}

type pendingSearchCall struct {
	outputIndex int
	part        ir.ServerToolUsePart
	results     []ir.WebSearchResult
}

// StreamEncoder encodes IR StreamEvents into OpenAI Responses SSE frames without goroutines.
type StreamEncoder struct {
	opts           wire.StreamEncodeOptions
	respID         string
	model          string
	createdAt      int64
	started        bool
	ended          bool
	seq            int
	nextOutIdx     int
	parts          map[string]*encPartState
	completedItems map[int]map[string]any
	allText        strings.Builder
	pendingSearch  *pendingSearchCall
	usage          *ir.Usage
}

func NewStreamEncoder(opts wire.StreamEncodeOptions) *StreamEncoder {
	return &StreamEncoder{
		opts:           opts,
		respID:         opts.ResponseID,
		model:          opts.Model,
		parts:          make(map[string]*encPartState),
		completedItems: make(map[int]map[string]any),
	}
}

func (e *StreamEncoder) nextSeq() int {
	s := e.seq
	e.seq++
	return s
}

func (e *StreamEncoder) emit(eventType string, payload map[string]any) (wire.SSEFrame, error) {
	payload["type"] = eventType
	payload["sequence_number"] = e.nextSeq()
	b, err := json.Marshal(payload)
	if err != nil {
		return wire.SSEFrame{}, err
	}
	return wire.SSEFrame{Event: eventType, Data: b}, nil
}

func (e *StreamEncoder) ensureStarted(out *[]wire.SSEFrame) error {
	if e.started {
		return nil
	}
	e.started = true
	if e.respID == "" {
		e.respID = NewResponseID()
	}
	if e.createdAt == 0 {
		e.createdAt = time.Now().Unix()
	}
	resp := map[string]any{
		"id":         e.respID,
		"object":     "response",
		"created_at": e.createdAt,
		"model":      e.model,
		"status":     "in_progress",
		"output":     []any{},
	}
	f1, err := e.emit("response.created", map[string]any{"response": resp})
	if err != nil {
		return err
	}
	f2, err := e.emit("response.in_progress", map[string]any{"response": resp})
	if err != nil {
		return err
	}
	*out = append(*out, f1, f2)
	return nil
}

func (e *StreamEncoder) flushPendingSearch(out *[]wire.SSEFrame) error {
	if e.pendingSearch == nil {
		return nil
	}
	ps := e.pendingSearch
	e.pendingSearch = nil
	item := encodeWebSearchCallItem(ps.part, ps.results)
	e.completedItems[ps.outputIndex] = item
	f, err := e.emit("response.output_item.done", map[string]any{
		"output_index": ps.outputIndex,
		"item":         item,
	})
	if err != nil {
		return err
	}
	*out = append(*out, f)
	return nil
}

func (e *StreamEncoder) closePart(st *encPartState) ([]wire.SSEFrame, error) {
	delete(e.parts, st.partID)
	switch st.kind {
	case ir.PartKindText:
		full := st.textBuf.String()
		e.allText.WriteString(full)
		f1, err := e.emit("response.output_text.done", map[string]any{
			"item_id": st.itemID, "output_index": st.outputIndex, "content_index": 0, "text": full,
		})
		if err != nil {
			return nil, err
		}
		partObj := map[string]any{"type": "output_text", "text": full, "annotations": []any{}}
		f2, err := e.emit("response.content_part.done", map[string]any{
			"item_id": st.itemID, "output_index": st.outputIndex, "content_index": 0, "part": partObj,
		})
		if err != nil {
			return nil, err
		}
		item := map[string]any{
			"type": "message", "id": st.itemID, "status": "completed", "role": "assistant",
			"content": []map[string]any{partObj},
		}
		e.completedItems[st.outputIndex] = item
		f3, err := e.emit("response.output_item.done", map[string]any{
			"output_index": st.outputIndex,
			"item":         item,
		})
		if err != nil {
			return nil, err
		}
		return []wire.SSEFrame{f1, f2, f3}, nil

	case ir.PartKindThinking:
		orig := st.part.(ir.ThinkingPart)
		orig.Text = st.textBuf.String()
		orig.Sealed = st.sealed
		orig.ID = st.itemID
		summary := []map[string]any{}
		if orig.Text != "" {
			summary = append(summary, map[string]any{"type": "summary_text", "text": orig.Text})
		}
		item := map[string]any{"type": "reasoning", "id": st.itemID, "summary": summary}
		if orig.Sealed != nil && orig.Sealed.By == ir.WireResponses && orig.Source.Wire == ir.WireResponses {
			var sm map[string]any
			if json.Unmarshal(orig.Sealed.Payload, &sm) == nil && sm["type"] == "reasoning" {
				item = sm
				if asString(item["id"]) == "" {
					item["id"] = st.itemID
				}
			}
		}
		e.completedItems[st.outputIndex] = item
		f, err := e.emit("response.output_item.done", map[string]any{
			"output_index": st.outputIndex,
			"item":         item,
		})
		if err != nil {
			return nil, err
		}
		return []wire.SSEFrame{f}, nil

	case ir.PartKindToolCall:
		tc := st.part.(ir.ToolCallPart)
		tc.Arguments = st.argsBuf.String()
		name := tc.OriginalName
		if name == "" {
			name = tc.Name
		}

		switch tc.ResponsesType {
		case ir.ResponsesToolCustom:
			parsedInput := customToolInputFromArgs(tc.Arguments)
			sent := ""
			if st.customDec != nil {
				sent = st.customDec.Value()
			}
			// If a truncated/malformed upstream JSON wrapper no longer parses cleanly,
			// preserve the prefix already streamed to the client instead of contradicting it.
			finalInput := parsedInput
			if len(sent) > 0 && !strings.HasPrefix(parsedInput, sent) {
				finalInput = sent
			}
			var frames []wire.SSEFrame
			if len(finalInput) > len(sent) {
				df, err := e.emit("response.custom_tool_call_input.delta", map[string]any{
					"item_id": st.itemID, "output_index": st.outputIndex, "delta": finalInput[len(sent):],
				})
				if err != nil {
					return nil, err
				}
				frames = append(frames, df)
			}
			fDone, err := e.emit("response.custom_tool_call_input.done", map[string]any{
				"item_id": st.itemID, "output_index": st.outputIndex, "input": finalInput,
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, fDone)
			item := map[string]any{
				"type": "custom_tool_call", "id": st.itemID, "call_id": tc.ID, "name": name, "input": finalInput, "status": "completed",
			}
			if tc.Namespace != "" {
				item["namespace"] = tc.Namespace
			}
			e.completedItems[st.outputIndex] = item
			fItem, err := e.emit("response.output_item.done", map[string]any{
				"output_index": st.outputIndex,
				"item":         item,
			})
			if err != nil {
				return nil, err
			}
			return append(frames, fItem), nil

		case ir.ResponsesToolToolSearch:
			argsObj := map[string]any{}
			if tc.Arguments != "" {
				var parsed map[string]any
				if json.Unmarshal([]byte(tc.Arguments), &parsed) == nil && parsed != nil {
					argsObj = parsed
				}
			}
			item := map[string]any{
				"type":      "tool_search_call",
				"id":        st.itemID,
				"call_id":   tc.ID,
				"execution": "client",
				"status":    "completed",
				"arguments": argsObj,
			}
			e.completedItems[st.outputIndex] = item
			fItem, err := e.emit("response.output_item.done", map[string]any{
				"output_index": st.outputIndex,
				"item":         item,
			})
			if err != nil {
				return nil, err
			}
			return []wire.SSEFrame{fItem}, nil

		default:
			item := map[string]any{
				"type": "function_call", "id": st.itemID, "call_id": tc.ID, "name": name, "arguments": tc.Arguments, "status": "completed",
			}
			if tc.Namespace != "" {
				item["namespace"] = tc.Namespace
			}
			e.completedItems[st.outputIndex] = item
			f1, err := e.emit("response.function_call_arguments.done", map[string]any{
				"item_id": st.itemID, "output_index": st.outputIndex, "arguments": tc.Arguments,
			})
			if err != nil {
				return nil, err
			}
			f2, err := e.emit("response.output_item.done", map[string]any{
				"output_index": st.outputIndex,
				"item":         item,
			})
			if err != nil {
				return nil, err
			}
			return []wire.SSEFrame{f1, f2}, nil
		}
	}
	return nil, nil
}

func (e *StreamEncoder) Encode(ev ir.StreamEvent) ([]wire.SSEFrame, error) {
	var out []wire.SSEFrame
	switch ev.Type {
	case ir.EventMessageStart:
		if e.respID == "" && ev.ID != "" {
			e.respID = ev.ID
		}
		if ev.Model != "" {
			e.model = ev.Model
		}
		if ev.CreatedAt != 0 {
			e.createdAt = ev.CreatedAt
		}
		if err := e.ensureStarted(&out); err != nil {
			return nil, err
		}
		return out, nil

	case ir.EventUsage:
		if ev.Usage != nil {
			merged := ir.MergeUsage(e.usage, *ev.Usage)
			e.usage = &merged
		}
		return nil, nil

	case ir.EventPartStart:
		if err := e.ensureStarted(&out); err != nil {
			return nil, err
		}
		if wsr, ok := ev.Part.(ir.WebSearchResultPart); ok {
			if e.pendingSearch != nil && e.pendingSearch.part.ID == wsr.ToolUseID {
				e.pendingSearch.results = append(e.pendingSearch.results, wsr.Results...)
			}
			return out, nil
		}
		if err := e.flushPendingSearch(&out); err != nil {
			return nil, err
		}

		switch part := ev.Part.(type) {
		case ir.TextPart:
			idx := e.nextOutIdx
			e.nextOutIdx++
			itemID := fmt.Sprintf("msg_%s_%d", e.respID, idx)
			st := &encPartState{partID: ev.PartID, outputIndex: idx, itemID: itemID, kind: ir.PartKindText, part: part}
			e.parts[ev.PartID] = st
			f1, err := e.emit("response.output_item.added", map[string]any{
				"output_index": idx,
				"item": map[string]any{
					"type": "message", "id": itemID, "status": "in_progress", "role": "assistant", "content": []any{},
				},
			})
			if err != nil {
				return nil, err
			}
			f2, err := e.emit("response.content_part.added", map[string]any{
				"item_id":       itemID,
				"output_index":  idx,
				"content_index": 0,
				"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f1, f2)
			if part.Text != "" {
				st.textBuf.WriteString(part.Text)
				df, err := e.emit("response.output_text.delta", map[string]any{
					"item_id": itemID, "output_index": idx, "content_index": 0, "delta": part.Text,
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			return out, nil

		case ir.ThinkingPart:
			// Skip non-Responses opaque sealed thinking with no readable text (matches EncodeResult).
			if part.Sealed != nil && part.Sealed.By != ir.WireResponses && part.Text == "" && part.Signature == "" {
				return out, nil
			}
			idx := e.nextOutIdx
			e.nextOutIdx++
			itemID := part.ID
			if itemID == "" && part.Sealed != nil && part.Sealed.By == ir.WireResponses {
				var sm map[string]any
				if json.Unmarshal(part.Sealed.Payload, &sm) == nil {
					itemID = asString(sm["id"])
				}
			}
			if itemID == "" {
				itemID = fmt.Sprintf("rs_%s_%d", e.respID, idx)
			}
			st := &encPartState{partID: ev.PartID, outputIndex: idx, itemID: itemID, kind: ir.PartKindThinking, part: part, sealed: part.Sealed}
			e.parts[ev.PartID] = st
			f1, err := e.emit("response.output_item.added", map[string]any{
				"output_index": idx,
				"item":         map[string]any{"type": "reasoning", "id": itemID, "summary": []any{}},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f1)
			if part.Text != "" {
				st.textBuf.WriteString(part.Text)
				df, err := e.emit("response.reasoning_summary_text.delta", map[string]any{
					"item_id": itemID, "output_index": idx, "summary_index": 0, "delta": part.Text,
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			return out, nil

		case ir.ToolCallPart:
			idx := e.nextOutIdx
			e.nextOutIdx++
			tc := restoreToolMeta(part, e.opts.Request)
			name := tc.OriginalName
			if name == "" {
				name = tc.Name
			}
			switch tc.ResponsesType {
			case ir.ResponsesToolCustom:
				itemID := fmt.Sprintf("ctc_%s_%d", e.respID, idx)
				dec := NewCustomToolInputDecoder("input")
				st := &encPartState{
					partID:      ev.PartID,
					outputIndex: idx,
					itemID:      itemID,
					kind:        ir.PartKindToolCall,
					part:        tc,
					customDec:   dec,
				}
				st.argsBuf.WriteString(tc.Arguments)
				e.parts[ev.PartID] = st
				item := map[string]any{
					"type": "custom_tool_call", "id": itemID, "call_id": tc.ID, "name": name, "input": "", "status": "in_progress",
				}
				if tc.Namespace != "" {
					item["namespace"] = tc.Namespace
				}
				f1, err := e.emit("response.output_item.added", map[string]any{"output_index": idx, "item": item})
				if err != nil {
					return nil, err
				}
				out = append(out, f1)
				if tc.Arguments != "" {
					if delta, ok := dec.Push(tc.Arguments); ok && delta != "" {
						df, err := e.emit("response.custom_tool_call_input.delta", map[string]any{
							"item_id": itemID, "output_index": idx, "delta": delta,
						})
						if err != nil {
							return nil, err
						}
						out = append(out, df)
					}
				}
				return out, nil

			case ir.ResponsesToolToolSearch:
				itemID := fmt.Sprintf("tsc_%s_%d", e.respID, idx)
				st := &encPartState{
					partID:      ev.PartID,
					outputIndex: idx,
					itemID:      itemID,
					kind:        ir.PartKindToolCall,
					part:        tc,
				}
				st.argsBuf.WriteString(tc.Arguments)
				e.parts[ev.PartID] = st
				item := map[string]any{
					"type":      "tool_search_call",
					"id":        itemID,
					"call_id":   tc.ID,
					"execution": "client",
					"status":    "in_progress",
					"arguments": map[string]any{},
				}
				f1, err := e.emit("response.output_item.added", map[string]any{"output_index": idx, "item": item})
				if err != nil {
					return nil, err
				}
				return append(out, f1), nil

			default:
				itemID := fmt.Sprintf("fc_%s_%d", e.respID, idx)
				st := &encPartState{partID: ev.PartID, outputIndex: idx, itemID: itemID, kind: ir.PartKindToolCall, part: tc}
				st.argsBuf.WriteString(tc.Arguments)
				e.parts[ev.PartID] = st
				item := map[string]any{
					"type": "function_call", "id": itemID, "call_id": tc.ID, "name": name, "arguments": "", "status": "in_progress",
				}
				if tc.Namespace != "" {
					item["namespace"] = tc.Namespace
				}
				f1, err := e.emit("response.output_item.added", map[string]any{"output_index": idx, "item": item})
				if err != nil {
					return nil, err
				}
				out = append(out, f1)
				if tc.Arguments != "" {
					df, err := e.emit("response.function_call_arguments.delta", map[string]any{
						"item_id": itemID, "output_index": idx, "delta": tc.Arguments,
					})
					if err != nil {
						return nil, err
					}
					out = append(out, df)
				}
				return out, nil
			}

		case ir.ImagePart:
			idx := e.nextOutIdx
			e.nextOutIdx++
			itemID := part.ID
			if itemID == "" {
				itemID = fmt.Sprintf("img_%s_%d", e.respID, idx)
			}
			item := responsesImageCall(part, itemID)
			e.completedItems[idx] = item
			f, err := e.emit("response.output_item.done", map[string]any{
				"output_index": idx,
				"item":         item,
			})
			if err != nil {
				return nil, err
			}
			return append(out, f), nil

		case ir.ServerToolUsePart:
			idx := e.nextOutIdx
			e.nextOutIdx++
			e.pendingSearch = &pendingSearchCall{outputIndex: idx, part: part}
			added := encodeWebSearchCallItem(part, nil)
			added["status"] = "in_progress"
			f, err := e.emit("response.output_item.added", map[string]any{
				"output_index": idx,
				"item":         added,
			})
			if err != nil {
				return nil, err
			}
			return append(out, f), nil
		}
		return out, nil

	case ir.EventPartDelta:
		st, ok := e.parts[ev.PartID]
		if !ok || ev.Delta == nil {
			return nil, nil
		}
		switch ev.Delta.Type {
		case ir.DeltaText:
			st.textBuf.WriteString(ev.Delta.Text)
			f, err := e.emit("response.output_text.delta", map[string]any{
				"item_id": st.itemID, "output_index": st.outputIndex, "content_index": 0, "delta": ev.Delta.Text,
			})
			return []wire.SSEFrame{f}, err
		case ir.DeltaThinking:
			st.textBuf.WriteString(ev.Delta.Text)
			f, err := e.emit("response.reasoning_summary_text.delta", map[string]any{
				"item_id": st.itemID, "output_index": st.outputIndex, "summary_index": 0, "delta": ev.Delta.Text,
			})
			return []wire.SSEFrame{f}, err
		case ir.DeltaSealed:
			st.sealed = ev.Delta.Sealed
			return nil, nil
		case ir.DeltaToolArguments:
			st.argsBuf.WriteString(ev.Delta.Text)
			tc, _ := st.part.(ir.ToolCallPart)
			switch tc.ResponsesType {
			case ir.ResponsesToolCustom:
				if st.customDec == nil {
					return nil, nil
				}
				delta, ok := st.customDec.Push(ev.Delta.Text)
				if !ok || delta == "" {
					return nil, nil
				}
				f, err := e.emit("response.custom_tool_call_input.delta", map[string]any{
					"item_id": st.itemID, "output_index": st.outputIndex, "delta": delta,
				})
				return []wire.SSEFrame{f}, err
			case ir.ResponsesToolToolSearch:
				// tool_search_call has no argument delta event; its parsed object goes in done.
				return nil, nil
			default:
				f, err := e.emit("response.function_call_arguments.delta", map[string]any{
					"item_id": st.itemID, "output_index": st.outputIndex, "delta": ev.Delta.Text,
				})
				return []wire.SSEFrame{f}, err
			}
		}
		return nil, nil

	case ir.EventPartEnd:
		st, ok := e.parts[ev.PartID]
		if !ok {
			return nil, nil
		}
		return e.closePart(st)

	case ir.EventMessageEnd:
		if e.ended {
			return nil, nil
		}
		e.ended = true
		if err := e.ensureStarted(&out); err != nil {
			return nil, err
		}
		if err := e.flushPendingSearch(&out); err != nil {
			return nil, err
		}
		if len(e.parts) > 0 {
			remaining := make([]*encPartState, 0, len(e.parts))
			for _, st := range e.parts {
				remaining = append(remaining, st)
			}
			sort.Slice(remaining, func(i, j int) bool {
				return remaining[i].outputIndex < remaining[j].outputIndex
			})
			for _, st := range remaining {
				closed, err := e.closePart(st)
				if err != nil {
					return nil, err
				}
				out = append(out, closed...)
			}
		}

		indices := make([]int, 0, len(e.completedItems))
		for idx := range e.completedItems {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		output := make([]map[string]any, 0, len(indices))
		for _, idx := range indices {
			output = append(output, e.completedItems[idx])
		}

		status := "completed"
		eventType := "response.completed"
		var incompleteDetails map[string]any
		if ev.Status == ir.StatusFailed || (ev.Stop != nil && ev.Stop.Reason == ir.StopError) {
			status = "failed"
			eventType = "response.failed"
		} else if ev.Status == ir.StatusIncomplete || (ev.Stop != nil && (ev.Stop.Reason == ir.StopMaxTokens || ev.Stop.Reason == ir.StopIncomplete)) {
			status = "incomplete"
			eventType = "response.incomplete"
			reason := "incomplete"
			if ev.Stop != nil && ev.Stop.Reason == ir.StopMaxTokens {
				reason = "max_output_tokens"
			}
			incompleteDetails = map[string]any{"reason": reason}
		}

		finalMap := map[string]any{
			"id":          e.respID,
			"object":      "response",
			"created_at":  e.createdAt,
			"model":       e.model,
			"status":      status,
			"output":      output,
			"output_text": e.allText.String(),
		}
		if incompleteDetails != nil {
			finalMap["incomplete_details"] = incompleteDetails
		}
		if u := encodeResponsesUsage(e.usage); u != nil {
			finalMap["usage"] = u
		}
		f, err := e.emit(eventType, map[string]any{"response": finalMap})
		if err != nil {
			return nil, err
		}
		return append(out, f), nil

	case ir.EventError:
		e.ended = true
		errObj := map[string]any{"type": "api_error", "message": "upstream stream error"}
		if ev.Error != nil {
			errObj["type"] = ev.Error.Type
			errObj["message"] = ev.Error.Message
		}
		f, err := e.emit("response.failed", map[string]any{"error": errObj})
		return []wire.SSEFrame{f}, err
	}
	return nil, nil
}

func (e *StreamEncoder) Flush() ([]wire.SSEFrame, error) {
	if e.ended {
		return nil, nil
	}
	return e.Encode(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopIncomplete}, Status: ir.StatusIncomplete})
}
