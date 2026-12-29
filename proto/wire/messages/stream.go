package messages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

type streamEventPayload struct {
	Type    string `json:"type"`
	Index   *int   `json:"index,omitempty"`
	Message *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *Usage `json:"usage,omitempty"`
	} `json:"message,omitempty"`
	ContentBlock json.RawMessage `json:"content_block,omitempty"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text,omitempty"`
		Thinking    string `json:"thinking,omitempty"`
		Signature   string `json:"signature,omitempty"`
		PartialJSON string `json:"partial_json,omitempty"`
		StopReason  string `json:"stop_reason,omitempty"`
	} `json:"delta,omitempty"`
	Usage *Usage `json:"usage,omitempty"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Code    int    `json:"code,omitempty"`
		Status  int    `json:"status,omitempty"`
	} `json:"error,omitempty"`
}

type openBlock struct {
	id    string
	index int
	kind  string
}

// StreamDecoder decodes Anthropic Messages SSE frames into IR StreamEvents without goroutines.
type StreamDecoder struct {
	opts     wire.ResultDecodeOptions
	started  bool
	ended    bool
	stop     *ir.Stop
	netUsage *ir.Usage // Keeps Anthropic NET input until all cache buckets are merged
	blocks   map[int]openBlock
}

// NewStreamDecoder constructs a synchronous Anthropic Messages stream decoder.
func NewStreamDecoder(opts wire.ResultDecodeOptions) *StreamDecoder {
	return &StreamDecoder{
		opts:   opts,
		blocks: make(map[int]openBlock),
	}
}

func (d *StreamDecoder) updateUsage(u Usage, source ir.UsageSource) ir.Usage {
	rawNet := ir.Usage{
		Source:           source,
		InputTokens:      ir.IntPtr(u.InputTokens),
		OutputTokens:     ir.IntPtr(u.OutputTokens),
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
	if u.CacheCreation != nil {
		rawNet.CacheWrite1hToken = u.CacheCreation.Ephemeral1hInputTokens
	}
	if u.UsageStatus == "pending" {
		rawNet.UsagePending = ir.BoolPtr(true)
	}
	if u.ContextWindow != nil {
		rawNet.ContextWindow = &ir.ContextWindowMetadata{
			UsedTokens:  ir.IntPtr(u.ContextWindow.UsedTokens),
			LimitTokens: ir.IntPtr(u.ContextWindow.MaxTokens),
		}
	}
	mergedNet := ir.MergeUsage(d.netUsage, rawNet)
	d.netUsage = &mergedNet

	inTok := 0
	if mergedNet.InputTokens != nil {
		inTok += *mergedNet.InputTokens
	}
	if mergedNet.CacheReadTokens != nil {
		inTok += *mergedNet.CacheReadTokens
	}
	if mergedNet.CacheWriteTokens != nil {
		inTok += *mergedNet.CacheWriteTokens
	}
	outTok := 0
	if mergedNet.OutputTokens != nil {
		outTok = *mergedNet.OutputTokens
	}
	normalized := mergedNet
	normalized.InputTokens = ir.IntPtr(inTok)
	normalized.TotalTokens = ir.IntPtr(inTok + outTok)
	return normalized
}

func (d *StreamDecoder) Feed(frame wire.SSEFrame) ([]ir.StreamEvent, error) {
	data := bytes.TrimSpace(frame.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil, nil
	}
	var ev streamEventPayload
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, nil
	}
	src := ir.Source{Wire: ir.WireMessages, Issuer: d.opts.Issuer}

	switch ev.Type {
	case "ping":
		return nil, nil

	case "error":
		d.ended = true
		errInfo := &ir.ErrorInfo{
			Type:    "api_error",
			Message: "Anthropic upstream stream error",
		}
		if ev.Error != nil {
			if ev.Error.Type != "" {
				errInfo.Type = ev.Error.Type
			}
			if ev.Error.Message != "" {
				errInfo.Message = ev.Error.Message
			}
			if ev.Error.Status != 0 {
				errInfo.Status = ev.Error.Status
			} else if ev.Error.Code != 0 {
				errInfo.Status = ev.Error.Code
			}
		}
		return []ir.StreamEvent{{Type: ir.EventError, Error: errInfo}}, nil

	case "message_start":
		d.started = true
		id, model := "", d.opts.Model
		var out []ir.StreamEvent
		if ev.Message != nil {
			id = ev.Message.ID
			if ev.Message.Model != "" {
				model = ev.Message.Model
			}
		}
		out = append(out, ir.StreamEvent{
			Type:   ir.EventMessageStart,
			ID:     id,
			Model:  model,
			Source: &src,
		})
		if ev.Message != nil && ev.Message.Usage != nil {
			u := ev.Message.Usage
			isEst := u.UsageStatus != "pending" &&
				u.OutputTokens == 0 &&
				(u.CacheReadInputTokens == nil || *u.CacheReadInputTokens == 0) &&
				(u.CacheCreationInputTokens == nil || *u.CacheCreationInputTokens == 0)
			uSrc := ir.UsageSourceReported
			if isEst {
				uSrc = ir.UsageSourceEstimated
			}
			normalized := d.updateUsage(*u, uSrc)
			out = append(out, ir.StreamEvent{Type: ir.EventUsage, Usage: &normalized})
		}
		return out, nil

	case "content_block_start":
		idx := len(d.blocks)
		if ev.Index != nil {
			idx = *ev.Index
		}
		part, kind := d.decodeBlockStart(ev.ContentBlock, idx, src)
		if part == nil {
			return nil, nil
		}
		id := fmt.Sprintf("messages_%d", idx)
		d.blocks[idx] = openBlock{id: id, index: idx, kind: kind}
		return []ir.StreamEvent{{
			Type:   ir.EventPartStart,
			PartID: id,
			Index:  idx,
			Part:   part,
		}}, nil

	case "content_block_delta":
		if ev.Index == nil || ev.Delta == nil {
			return nil, nil
		}
		blk, ok := d.blocks[*ev.Index]
		if !ok {
			return nil, nil
		}
		var delta *ir.PartDelta
		switch ev.Delta.Type {
		case "text_delta":
			delta = &ir.PartDelta{Type: ir.DeltaText, Text: ev.Delta.Text}
		case "thinking_delta":
			delta = &ir.PartDelta{Type: ir.DeltaThinking, Text: ev.Delta.Thinking}
		case "signature_delta":
			if ev.Delta.Signature != "" && d.opts.Provenance != nil {
				d.opts.Provenance.RememberSignatureOrigin(ev.Delta.Signature, ir.WireMessages, d.opts.Issuer)
			}
			delta = &ir.PartDelta{Type: ir.DeltaSignature, Text: ev.Delta.Signature}
		case "input_json_delta":
			delta = &ir.PartDelta{Type: ir.DeltaToolArguments, Text: ev.Delta.PartialJSON}
		}
		if delta == nil {
			return nil, nil
		}
		return []ir.StreamEvent{{
			Type:   ir.EventPartDelta,
			PartID: blk.id,
			Index:  blk.index,
			Delta:  delta,
		}}, nil

	case "content_block_stop":
		if ev.Index == nil {
			return nil, nil
		}
		blk, ok := d.blocks[*ev.Index]
		if !ok {
			return nil, nil
		}
		delete(d.blocks, blk.index)
		return []ir.StreamEvent{{
			Type:   ir.EventPartEnd,
			PartID: blk.id,
			Index:  blk.index,
		}}, nil

	case "message_delta":
		var out []ir.StreamEvent
		if ev.Delta != nil && ev.Delta.StopReason != "" {
			d.stop = stopFromMessages(ev.Delta.StopReason)
		}
		if ev.Usage != nil {
			normalized := d.updateUsage(*ev.Usage, ir.UsageSourceReported)
			out = append(out, ir.StreamEvent{Type: ir.EventUsage, Usage: &normalized})
		}
		return out, nil

	case "message_stop":
		var out []ir.StreamEvent
		d.closeOpenBlocks(&out)
		d.ended = true
		status := ir.StatusCompleted
		if d.stop != nil && d.stop.Reason == ir.StopMaxTokens {
			status = ir.StatusIncomplete
		}
		out = append(out, ir.StreamEvent{
			Type:   ir.EventMessageEnd,
			Stop:   d.stop,
			Status: status,
		})
		return out, nil
	}
	return nil, nil
}

func (d *StreamDecoder) closeOpenBlocks(out *[]ir.StreamEvent) {
	if len(d.blocks) == 0 {
		return
	}
	indices := make([]int, 0, len(d.blocks))
	for idx := range d.blocks {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	for _, idx := range indices {
		blk := d.blocks[idx]
		delete(d.blocks, idx)
		*out = append(*out, ir.StreamEvent{
			Type:   ir.EventPartEnd,
			PartID: blk.id,
			Index:  blk.index,
		})
	}
}

func (d *StreamDecoder) decodeBlockStart(raw json.RawMessage, index int, src ir.Source) (ir.Part, string) {
	if len(raw) == 0 {
		return nil, ""
	}
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return nil, ""
	}
	switch header.Type {
	case "text":
		var tb TextBlock
		if json.Unmarshal(raw, &tb) == nil {
			return ir.TextPart{Text: tb.Text}, "text"
		}
	case "thinking":
		var th ThinkingBlock
		if json.Unmarshal(raw, &th) == nil {
			return ir.ThinkingPart{Text: th.Thinking, Source: src}, "thinking"
		}
	case "redacted_thinking":
		var rt RedactedThinkingBlock
		if json.Unmarshal(raw, &rt) == nil && rt.Data != "" {
			sealed := ir.WithSealedIssuer(d.opts.Provenance, &ir.SealedReasoning{
				By:      ir.WireMessages,
				Issuer:  d.opts.Issuer,
				Payload: append(json.RawMessage(nil), raw...),
			})
			if d.opts.Provenance != nil && sealed.Issuer != "" {
				d.opts.Provenance.RememberSealedOrigin(sealed)
			}
			partSrc := src
			if partSrc.Issuer == "" {
				partSrc.Issuer = sealed.Issuer
			}
			return ir.ThinkingPart{Sealed: sealed, Source: partSrc}, "redacted_thinking"
		}
	case "tool_use":
		var tu ToolUseBlock
		if json.Unmarshal(raw, &tu) == nil {
			id := tu.ID
			if id == "" {
				id = fmt.Sprintf("call_%d", index)
			}
			name := tu.Name
			if name == "" {
				name = "unknown_function"
			}
			args := ""
			if len(tu.Input) > 0 {
				if b, err := json.Marshal(tu.Input); err == nil {
					args = string(b)
				}
			}
			return ir.ToolCallPart{ID: id, Name: name, Arguments: args}, "tool_use"
		}
	case "server_tool_use":
		var stu ServerToolUseBlock
		if json.Unmarshal(raw, &stu) == nil {
			inp := ""
			if len(stu.Input) > 0 {
				if b, err := json.Marshal(stu.Input); err == nil {
					inp = string(b)
				}
			}
			return ir.ServerToolUsePart{ID: stu.ID, Name: stu.Name, Input: inp}, "server_tool_use"
		}
	case "web_search_tool_result":
		var wsr WebSearchToolResultBlock
		if json.Unmarshal(raw, &wsr) == nil {
			results := make([]ir.WebSearchResult, 0, len(wsr.Content))
			for _, entry := range wsr.Content {
				if entry.URL == "" {
					continue
				}
				results = append(results, ir.WebSearchResult{
					URL:              entry.URL,
					Title:            entry.Title,
					PageAge:          entry.PageAge,
					EncryptedContent: entry.EncryptedContent,
				})
			}
			return ir.WebSearchResultPart{ToolUseID: wsr.ToolUseID, Results: results}, "web_search_tool_result"
		}
	}
	return nil, ""
}

func (d *StreamDecoder) Flush() ([]ir.StreamEvent, error) {
	if !d.started || d.ended {
		return nil, nil
	}
	d.ended = true
	var out []ir.StreamEvent
	d.closeOpenBlocks(&out)
	stop := d.stop
	status := ir.StatusCompleted
	if stop == nil {
		stop = &ir.Stop{Reason: ir.StopIncomplete}
		status = ir.StatusIncomplete
	} else if stop.Reason == ir.StopMaxTokens {
		status = ir.StatusIncomplete
	}
	out = append(out, ir.StreamEvent{
		Type:   ir.EventMessageEnd,
		Stop:   stop,
		Status: status,
	})
	return out, nil
}

type queuedPart struct {
	partID string
	events []ir.StreamEvent
	done   bool
}

// StreamEncoder encodes IR StreamEvents into sequential Anthropic Messages SSE frames.
// Overlapping/interleaved parts (such as concurrent Chat/Responses tool calls) are queued
// until the currently active block finishes, preserving Anthropic's strict sequential block contract.
type StreamEncoder struct {
	opts             wire.StreamEncodeOptions
	started          bool
	ended            bool
	id               string
	model            string
	usage            *ir.Usage
	nextBlockIndex   int
	blockIndexByPart map[string]int
	thinkingParts    map[string]bool
	geminiThinking   map[string]bool

	// Sequential part queue
	queueOrder []string
	queueMap   map[string]*queuedPart
}

// NewStreamEncoder constructs a synchronous Anthropic Messages stream encoder.
func NewStreamEncoder(opts wire.StreamEncodeOptions) *StreamEncoder {
	return &StreamEncoder{
		opts:             opts,
		model:            opts.Model,
		blockIndexByPart: make(map[string]int),
		thinkingParts:    make(map[string]bool),
		geminiThinking:   make(map[string]bool),
		queueMap:         make(map[string]*queuedPart),
	}
}

func sseJSON(eventType string, payload any) (wire.SSEFrame, error) {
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
	id := e.id
	if id == "" {
		id = "msg_polywire"
	}
	f, err := sseJSON("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            id,
			"type":          "message",
			"role":          "assistant",
			"model":         e.model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         encodeAnthropicUsage(e.usage, e.opts.EstimatedInputTokens),
		},
	})
	if err != nil {
		return err
	}
	*out = append(*out, f)
	return nil
}

func (e *StreamEncoder) Encode(ev ir.StreamEvent) ([]wire.SSEFrame, error) {
	if ev.PartID != "" {
		qp, ok := e.queueMap[ev.PartID]
		if !ok {
			qp = &queuedPart{partID: ev.PartID}
			e.queueMap[ev.PartID] = qp
			e.queueOrder = append(e.queueOrder, ev.PartID)
		}
		qp.events = append(qp.events, ev)
		if ev.Type == ir.EventPartEnd {
			qp.done = true
		}
		return e.drainQueue(false)
	}

	var out []wire.SSEFrame
	if ev.Type == ir.EventMessageEnd {
		flushed, err := e.drainQueue(true)
		if err != nil {
			return nil, err
		}
		out = append(out, flushed...)
	}
	frames, err := e.encodeDirect(ev)
	if err != nil {
		return nil, err
	}
	out = append(out, frames...)
	return out, nil
}

func (e *StreamEncoder) drainQueue(forceAll bool) ([]wire.SSEFrame, error) {
	var out []wire.SSEFrame
	for len(e.queueOrder) > 0 {
		headID := e.queueOrder[0]
		qp := e.queueMap[headID]
		for _, ev := range qp.events {
			frames, err := e.encodeDirect(ev)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		}
		qp.events = qp.events[:0]
		if !qp.done {
			if forceAll {
				// Close incomplete open block before message_end
				frames, err := e.encodeDirect(ir.StreamEvent{Type: ir.EventPartEnd, PartID: headID})
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
				delete(e.queueMap, headID)
				e.queueOrder = e.queueOrder[1:]
				continue
			}
			break
		}
		delete(e.queueMap, headID)
		e.queueOrder = e.queueOrder[1:]
	}
	return out, nil
}

func (e *StreamEncoder) encodeDirect(ev ir.StreamEvent) ([]wire.SSEFrame, error) {
	var out []wire.SSEFrame
	switch ev.Type {
	case ir.EventMessageStart:
		e.id = ev.ID
		if ev.Model != "" {
			e.model = ev.Model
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
		switch part := ev.Part.(type) {
		case ir.ImagePart:
			e.ended = true
			ef, err := sseJSON("error", map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "invalid_request_error",
					"message": wire.MessagesImageOutputError,
				},
			})
			if err != nil {
				return nil, err
			}
			return append(out, ef), nil

		case ir.ThinkingPart:
			if part.Sealed != nil && part.Sealed.By == ir.WireMessages && part.Source.Wire == ir.WireMessages {
				var rt RedactedThinkingBlock
				if json.Unmarshal(part.Sealed.Payload, &rt) == nil && rt.Type == "redacted_thinking" && rt.Data != "" {
					idx := e.nextBlockIndex
					e.nextBlockIndex++
					e.blockIndexByPart[ev.PartID] = idx
					f, err := sseJSON("content_block_start", map[string]any{
						"type":          "content_block_start",
						"index":         idx,
						"content_block": rt,
					})
					if err != nil {
						return nil, err
					}
					return append(out, f), nil
				}
			}
			if part.Sealed != nil && part.Text == "" && part.Signature == "" {
				return out, nil
			}
			idx := e.nextBlockIndex
			e.nextBlockIndex++
			e.blockIndexByPart[ev.PartID] = idx
			e.thinkingParts[ev.PartID] = true
			if part.Source.Wire == ir.WireGemini {
				e.geminiThinking[ev.PartID] = true
			}
			f, err := sseJSON("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f)
			if part.Text != "" {
				df, err := sseJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "thinking_delta", "thinking": part.Text},
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			if part.Signature != "" && part.Source.Wire != ir.WireGemini {
				sf, err := sseJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "signature_delta", "signature": part.Signature},
				})
				if err != nil {
					return nil, err
				}
				out = append(out, sf)
			}
			return out, nil

		case ir.TextPart:
			idx := e.nextBlockIndex
			e.nextBlockIndex++
			e.blockIndexByPart[ev.PartID] = idx
			f, err := sseJSON("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f)
			if part.Text != "" {
				df, err := sseJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "text_delta", "text": part.Text},
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			return out, nil

		case ir.ToolCallPart:
			idx := e.nextBlockIndex
			e.nextBlockIndex++
			e.blockIndexByPart[ev.PartID] = idx
			f, err := sseJSON("content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": idx,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    ir.SanitizeID(part.ID),
					"name":  part.Name,
					"input": map[string]any{},
				},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f)
			if part.Arguments != "" {
				df, err := sseJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": part.Arguments},
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			return out, nil

		case ir.ServerToolUsePart:
			idx := e.nextBlockIndex
			e.nextBlockIndex++
			e.blockIndexByPart[ev.PartID] = idx
			f, err := sseJSON("content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": idx,
				"content_block": ServerToolUseBlock{
					Type:  "server_tool_use",
					ID:    ir.SanitizeID(part.ID),
					Name:  part.Name,
					Input: map[string]any{},
				},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, f)
			if part.Input != "" {
				df, err := sseJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": part.Input},
				})
				if err != nil {
					return nil, err
				}
				out = append(out, df)
			}
			return out, nil

		case ir.WebSearchResultPart:
			idx := e.nextBlockIndex
			e.nextBlockIndex++
			e.blockIndexByPart[ev.PartID] = idx
			f, err := sseJSON("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": webSearchResultBlock(part),
			})
			if err != nil {
				return nil, err
			}
			return append(out, f), nil
		}
		return out, nil

	case ir.EventPartDelta:
		idx, ok := e.blockIndexByPart[ev.PartID]
		if !ok || ev.Delta == nil {
			return nil, nil
		}
		switch ev.Delta.Type {
		case ir.DeltaText:
			f, err := sseJSON("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "text_delta", "text": ev.Delta.Text},
			})
			return []wire.SSEFrame{f}, err
		case ir.DeltaThinking:
			f, err := sseJSON("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": ev.Delta.Text},
			})
			return []wire.SSEFrame{f}, err
		case ir.DeltaSignature:
			if !e.thinkingParts[ev.PartID] || e.geminiThinking[ev.PartID] || ev.Delta.By == ir.WireGemini {
				return nil, nil
			}
			f, err := sseJSON("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "signature_delta", "signature": ev.Delta.Text},
			})
			return []wire.SSEFrame{f}, err
		case ir.DeltaToolArguments:
			f, err := sseJSON("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": ev.Delta.Text},
			})
			return []wire.SSEFrame{f}, err
		}
		return nil, nil

	case ir.EventPartEnd:
		idx, ok := e.blockIndexByPart[ev.PartID]
		if !ok {
			return nil, nil
		}
		delete(e.blockIndexByPart, ev.PartID)
		delete(e.thinkingParts, ev.PartID)
		delete(e.geminiThinking, ev.PartID)
		f, err := sseJSON("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": idx,
		})
		return []wire.SSEFrame{f}, err

	case ir.EventMessageEnd:
		if e.ended {
			return nil, nil
		}
		e.ended = true
		if err := e.ensureStarted(&out); err != nil {
			return nil, err
		}
		if (ev.Status == ir.StatusIncomplete && (ev.Stop == nil || ev.Stop.Reason != ir.StopMaxTokens)) ||
			(ev.Stop != nil && ev.Stop.Reason == ir.StopIncomplete) {
			if e.usage != nil {
				ud, err := sseJSON("message_delta", map[string]any{
					"type":  "message_delta",
					"delta": map[string]any{},
					"usage": encodeAnthropicUsage(e.usage, e.opts.EstimatedInputTokens),
				})
				if err != nil {
					return nil, err
				}
				out = append(out, ud)
			}
			ef, err := sseJSON("error", map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "api_error",
					"message": "Upstream stream ended before completion",
				},
			})
			if err != nil {
				return nil, err
			}
			return append(out, ef), nil
		}
		md, err := sseJSON("message_delta", map[string]any{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason":   messagesStopReason(ev.Stop),
				"stop_sequence": nil,
			},
			"usage": encodeAnthropicUsage(e.usage, e.opts.EstimatedInputTokens),
		})
		if err != nil {
			return nil, err
		}
		ms, err := sseJSON("message_stop", map[string]any{"type": "message_stop"})
		if err != nil {
			return nil, err
		}
		return append(out, md, ms), nil

	case ir.EventError:
		e.ended = true
		errObj := map[string]any{"type": "api_error", "message": "upstream stream error"}
		if ev.Error != nil {
			if ev.Error.Type != "" {
				errObj["type"] = ev.Error.Type
			}
			if ev.Error.Message != "" {
				errObj["message"] = ev.Error.Message
			}
		}
		f, err := sseJSON("error", map[string]any{
			"type":  "error",
			"error": errObj,
		})
		return []wire.SSEFrame{f}, err
	}
	return nil, nil
}

func (e *StreamEncoder) Flush() ([]wire.SSEFrame, error) {
	if e.ended {
		return nil, nil
	}
	return e.Encode(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopIncomplete}})
}
