package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

type openChatPart struct {
	id     string
	index  int
	kind   string // "text" | "thinking"
	signed bool
}

type openChatTool struct {
	id      string
	index   int
	callID  string
	started bool
	argsBuf string
}

// StreamDecoder decodes OpenAI Chat Completions SSE frames into IR StreamEvents without goroutines.
type StreamDecoder struct {
	opts    wire.ResultDecodeOptions
	started bool
	ended   bool
	index   int
	open    *openChatPart
	stop    *ir.Stop
	tools   map[int]openChatTool
}

// NewStreamDecoder constructs a synchronous Chat Completions stream decoder.
func NewStreamDecoder(opts wire.ResultDecodeOptions) *StreamDecoder {
	return &StreamDecoder{
		opts:  opts,
		tools: make(map[int]openChatTool),
	}
}

func (d *StreamDecoder) closeOpen(out *[]ir.StreamEvent) {
	if d.open == nil {
		return
	}
	*out = append(*out, ir.StreamEvent{
		Type:   ir.EventPartEnd,
		PartID: d.open.id,
		Index:  d.open.index,
	})
	d.open = nil
}

func (d *StreamDecoder) ensureOpen(kind string, out *[]ir.StreamEvent) {
	if d.open != nil && d.open.kind == kind {
		return
	}
	d.closeOpen(out)
	idx := d.index
	d.index++
	id := fmt.Sprintf("%s_%d", kind, idx)
	d.open = &openChatPart{id: id, index: idx, kind: kind}
	var part ir.Part
	if kind == "thinking" {
		part = ir.ThinkingPart{Source: ir.Source{Wire: ir.WireChat, Issuer: d.opts.Issuer}}
	} else {
		part = ir.TextPart{}
	}
	*out = append(*out, ir.StreamEvent{
		Type:   ir.EventPartStart,
		PartID: id,
		Index:  idx,
		Part:   part,
	})
}

func (d *StreamDecoder) emitThinkingDelta(text, sig string, out *[]ir.StreamEvent) {
	if text != "" {
		if d.open != nil && d.open.kind == "thinking" && d.open.signed {
			d.closeOpen(out)
		}
		d.ensureOpen("thinking", out)
		*out = append(*out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: d.open.id,
			Index:  d.open.index,
			Delta:  &ir.PartDelta{Type: ir.DeltaThinking, Text: text},
		})
	}
	if sig != "" {
		if d.open != nil && d.open.kind == "text" {
			return
		}
		d.ensureOpen("thinking", out)
		*out = append(*out, ir.StreamEvent{
			Type:   ir.EventPartDelta,
			PartID: d.open.id,
			Index:  d.open.index,
			Delta:  &ir.PartDelta{Type: ir.DeltaSignature, Text: sig},
		})
		d.open.signed = true
	}
}

func (d *StreamDecoder) emitTextDelta(text string, out *[]ir.StreamEvent) {
	if text == "" {
		return
	}
	d.ensureOpen("text", out)
	*out = append(*out, ir.StreamEvent{
		Type:   ir.EventPartDelta,
		PartID: d.open.id,
		Index:  d.open.index,
		Delta:  &ir.PartDelta{Type: ir.DeltaText, Text: text},
	})
}

func (d *StreamDecoder) emitSealedThinking(sealed *ir.SealedReasoning, out *[]ir.StreamEvent) {
	d.closeOpen(out)
	idx := d.index
	d.index++
	id := fmt.Sprintf("thinking_%d", idx)
	*out = append(*out,
		ir.StreamEvent{
			Type:   ir.EventPartStart,
			PartID: id,
			Index:  idx,
			Part: ir.ThinkingPart{
				Sealed: sealed,
				Source: ir.Source{Wire: ir.WireChat, Issuer: sealed.Issuer},
			},
		},
		ir.StreamEvent{Type: ir.EventPartEnd, PartID: id, Index: idx},
	)
}

func (d *StreamDecoder) emitImage(img ImagePart, out *[]ir.StreamEvent) {
	d.closeOpen(out)
	idx := d.index
	d.index++
	id := fmt.Sprintf("image_%d", idx)
	*out = append(*out,
		ir.StreamEvent{
			Type:   ir.EventPartStart,
			PartID: id,
			Index:  idx,
			Part:   ImageFromChat(img.ImageURL.URL, img.ImageURL.Detail),
		},
		ir.StreamEvent{Type: ir.EventPartEnd, PartID: id, Index: idx},
	)
}

func (d *StreamDecoder) Feed(frame wire.SSEFrame) ([]ir.StreamEvent, error) {
	data := bytes.TrimSpace(frame.Data)
	if len(data) == 0 {
		return nil, nil
	}
	if bytes.Equal(data, []byte("[DONE]")) {
		return d.Flush()
	}

	var chunk ChatCompletionChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil, nil
	}

	var out []ir.StreamEvent
	if !d.started {
		d.started = true
		model := chunk.Model
		if model == "" {
			model = d.opts.Model
		}
		out = append(out, ir.StreamEvent{
			Type:      ir.EventMessageStart,
			ID:        chunk.ID,
			Model:     model,
			Source:    &ir.Source{Wire: ir.WireChat, Issuer: d.opts.Issuer},
			CreatedAt: chunk.Created,
		})
	}

	if chunk.Usage != nil {
		out = append(out, ir.StreamEvent{
			Type:  ir.EventUsage,
			Usage: decodeChatUsage(chunk.Usage),
		})
	}

	for _, choice := range chunk.Choices {
		delta := choice.Delta
		for _, img := range delta.Images {
			d.emitImage(img, &out)
		}
		if delta.Refusal != "" {
			d.emitTextDelta(delta.Refusal, &out)
		}

		alias := ExtractReasoningTextAlias(delta.ReasoningText, delta.ReasoningContent, delta.Reasoning, delta.Thinking)
		topSig := ExtractSignatureAlias(delta.ReasoningOpaque, delta.ThinkingSignature, delta.ReasoningSignature, delta.Signature)
		blocks := extractChatReasoningBlocks(delta.ReasoningDetails, alias, topSig, d.opts.Issuer, d.opts.Provenance, true)

		contentStr, isStr := ir.UnmarshalJSONString(delta.Content)
		var contentParts []ContentPart
		isArr := !isStr && len(delta.Content) > 0 && string(delta.Content) != "null" && json.Unmarshal(delta.Content, &contentParts) == nil

		hasReasoningParts := false
		for _, cp := range contentParts {
			if cp.Type == "reasoning" || cp.Type == "thinking" {
				hasReasoningParts = true
				break
			}
		}

		if isArr && hasReasoningParts && len(blocks) == 0 {
			for _, cp := range contentParts {
				switch cp.Type {
				case "reasoning", "thinking":
					if cp.Signature != "" && d.opts.Provenance != nil {
						d.opts.Provenance.RememberSignatureOrigin(cp.Signature, ir.WireChat, d.opts.Issuer)
					}
					d.emitThinkingDelta(ExtractReasoningBlockText(cp), cp.Signature, &out)
				case "text", "output_text":
					d.emitTextDelta(cp.Text, &out)
				case "image_url":
					if cp.ImageURL != nil {
						d.emitImage(ImagePart{Type: "image_url", ImageURL: *cp.ImageURL}, &out)
					}
				}
			}
		} else {
			for _, b := range blocks {
				if b.Sealed != nil {
					d.emitSealedThinking(b.Sealed, &out)
					continue
				}
				if b.Signature != "" && d.opts.Provenance != nil {
					d.opts.Provenance.RememberSignatureOrigin(b.Signature, ir.WireChat, d.opts.Issuer)
				}
				d.emitThinkingDelta(b.Text, b.Signature, &out)
			}
			if isStr {
				d.emitTextDelta(contentStr, &out)
			} else if isArr {
				for _, cp := range contentParts {
					switch cp.Type {
					case "text", "output_text":
						d.emitTextDelta(cp.Text, &out)
					case "image_url":
						if cp.ImageURL != nil {
							d.emitImage(ImagePart{Type: "image_url", ImageURL: *cp.ImageURL}, &out)
						}
					}
				}
			}
		}

		for _, tc := range delta.ToolCalls {
			toolState, ok := d.tools[tc.Index]
			if !ok {
				if tc.ID == "" && tc.Function.Name == "" {
					continue
				}
				d.closeOpen(&out)
				idx := d.index
				d.index++
				callID := tc.ID
				if callID == "" {
					callID = fmt.Sprintf("call_%d", tc.Index)
				}
				callID = ir.SanitizeID(callID)
				if tc.Function.Name == "" {
					// Defer EventPartStart until the real tool name arrives on a subsequent chunk
					// (or fall back to "unknown_function" on Flush).
					d.tools[tc.Index] = openChatTool{
						id:      fmt.Sprintf("tool_%d", idx),
						index:   idx,
						callID:  callID,
						started: false,
						argsBuf: tc.Function.Arguments,
					}
					continue
				}
				toolState = openChatTool{
					id:      fmt.Sprintf("tool_%d", idx),
					index:   idx,
					callID:  callID,
					started: true,
				}
				d.tools[tc.Index] = toolState
				out = append(out, ir.StreamEvent{
					Type:   ir.EventPartStart,
					PartID: toolState.id,
					Index:  toolState.index,
					Part: ir.ToolCallPart{
						ID:        callID,
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					},
				})
				continue
			}
			if !toolState.started {
				if tc.Function.Arguments != "" {
					toolState.argsBuf += tc.Function.Arguments
				}
				if tc.Function.Name != "" {
					toolState.started = true
					args := toolState.argsBuf
					toolState.argsBuf = ""
					d.tools[tc.Index] = toolState
					out = append(out, ir.StreamEvent{
						Type:   ir.EventPartStart,
						PartID: toolState.id,
						Index:  toolState.index,
						Part: ir.ToolCallPart{
							ID:        toolState.callID,
							Name:      tc.Function.Name,
							Arguments: args,
						},
					})
				} else {
					d.tools[tc.Index] = toolState
				}
				continue
			}
			if tc.Function.Arguments != "" {
				out = append(out, ir.StreamEvent{
					Type:   ir.EventPartDelta,
					PartID: toolState.id,
					Index:  toolState.index,
					Delta:  &ir.PartDelta{Type: ir.DeltaToolArguments, Text: tc.Function.Arguments},
				})
			}
		}

		if choice.FinishReason != nil && *choice.FinishReason != "" {
			d.stop = stopFromChat(choice.FinishReason)
		}
	}
	return out, nil
}

func (d *StreamDecoder) Flush() ([]ir.StreamEvent, error) {
	if !d.started || d.ended {
		return nil, nil
	}
	d.ended = true
	var out []ir.StreamEvent
	d.closeOpen(&out)
	// Preserve the order in which parallel calls were opened.
	for _, ts := range slices.SortedFunc(maps.Values(d.tools), func(a, b openChatTool) int { return a.index - b.index }) {
		if !ts.started {
			out = append(out, ir.StreamEvent{
				Type:   ir.EventPartStart,
				PartID: ts.id,
				Index:  ts.index,
				Part: ir.ToolCallPart{
					ID:        ts.callID,
					Name:      "unknown_function",
					Arguments: ts.argsBuf,
				},
			})
		}
		out = append(out, ir.StreamEvent{
			Type:   ir.EventPartEnd,
			PartID: ts.id,
			Index:  ts.index,
		})
	}
	clear(d.tools)
	status := ir.StatusCompleted
	if d.stop == nil {
		d.stop = &ir.Stop{Reason: ir.StopIncomplete}
		status = ir.StatusIncomplete
	} else if d.stop.Reason == ir.StopMaxTokens {
		status = ir.StatusIncomplete
	}
	out = append(out, ir.StreamEvent{
		Type:   ir.EventMessageEnd,
		Stop:   d.stop,
		Status: status,
	})
	return out, nil
}

// StreamEncoder encodes IR StreamEvents into OpenAI Chat Completions SSE frames without goroutines.
type StreamEncoder struct {
	opts          wire.StreamEncodeOptions
	id            string
	model         string
	created       int64
	sentRole      bool
	ended         bool
	nextToolIndex int
	toolIndexByID map[string]int
	usage         *ir.Usage
}

// NewStreamEncoder constructs a synchronous Chat Completions stream encoder.
func NewStreamEncoder(opts wire.StreamEncodeOptions) *StreamEncoder {
	return &StreamEncoder{
		opts:          opts,
		model:         opts.Model,
		toolIndexByID: make(map[string]int),
	}
}

func (e *StreamEncoder) chunkFrame(delta ChunkDelta, finishReason *string, usage *Usage) (wire.SSEFrame, error) {
	chunk := ChatCompletionChunk{
		ID:      e.id,
		Object:  "chat.completion.chunk",
		Created: e.created,
		Model:   e.model,
		Usage:   usage,
	}
	if finishReason != nil || delta.Role != "" || len(delta.Content) > 0 ||
		delta.ReasoningContent != "" || delta.Signature != "" ||
		len(delta.ReasoningDetails) > 0 || len(delta.ToolCalls) > 0 || len(delta.Images) > 0 {
		if !e.sentRole && finishReason == nil {
			delta.Role = "assistant"
			e.sentRole = true
		}
		chunk.Choices = []ChunkChoice{{
			Index:        0,
			Delta:        delta,
			Logprobs:     nil,
			FinishReason: finishReason,
		}}
	} else {
		chunk.Choices = []ChunkChoice{}
	}
	b, err := json.Marshal(chunk)
	if err != nil {
		return wire.SSEFrame{}, err
	}
	return wire.SSEFrame{Data: b}, nil
}

func (e *StreamEncoder) Encode(ev ir.StreamEvent) ([]wire.SSEFrame, error) {
	switch ev.Type {
	case ir.EventMessageStart:
		e.id = ev.ID
		if ev.Model != "" {
			e.model = ev.Model
		}
		e.created = ev.CreatedAt
		return nil, nil

	case ir.EventUsage:
		if ev.Usage != nil {
			merged := ir.MergeUsage(e.usage, *ev.Usage)
			e.usage = &merged
		}
		return nil, nil

	case ir.EventPartStart:
		switch part := ev.Part.(type) {
		case ir.TextPart:
			if part.Text == "" {
				return nil, nil
			}
			raw, _ := json.Marshal(part.Text)
			f, err := e.chunkFrame(ChunkDelta{Content: raw}, nil, nil)
			return []wire.SSEFrame{f}, err

		case ir.ThinkingPart:
			var delta ChunkDelta
			if part.Text != "" {
				delta.ReasoningContent = part.Text
			}
			if part.Sealed != nil && part.Sealed.By == ir.WireChat && part.Source.Wire == ir.WireChat {
				delta.ReasoningDetails = []json.RawMessage{part.Sealed.Payload}
			}
			if sig := ReplayableSignature(part, e.opts.Issuer); sig != "" {
				delta.Signature = sig
			}
			if delta.ReasoningContent == "" && delta.Signature == "" && len(delta.ReasoningDetails) == 0 {
				return nil, nil
			}
			f, err := e.chunkFrame(delta, nil, nil)
			return []wire.SSEFrame{f}, err

		case ir.ImagePart:
			f, err := e.chunkFrame(ChunkDelta{Images: []ImagePart{ImageToChat(part)}}, nil, nil)
			return []wire.SSEFrame{f}, err

		case ir.ToolCallPart:
			tIdx := e.nextToolIndex
			e.nextToolIndex++
			e.toolIndexByID[ev.PartID] = tIdx
			f, err := e.chunkFrame(ChunkDelta{
				ToolCalls: []ChunkToolCall{{
					Index: tIdx,
					ID:    ir.SanitizeID(part.ID),
					Type:  "function",
					Function: ToolCallFunction{
						Name:      part.Name,
						Arguments: part.Arguments,
					},
				}},
			}, nil, nil)
			return []wire.SSEFrame{f}, err
		}
		return nil, nil

	case ir.EventPartDelta:
		if ev.Delta == nil {
			return nil, nil
		}
		switch ev.Delta.Type {
		case ir.DeltaText:
			if ev.Delta.Text == "" {
				return nil, nil
			}
			raw, _ := json.Marshal(ev.Delta.Text)
			f, err := e.chunkFrame(ChunkDelta{Content: raw}, nil, nil)
			return []wire.SSEFrame{f}, err
		case ir.DeltaThinking:
			if ev.Delta.Text == "" {
				return nil, nil
			}
			f, err := e.chunkFrame(ChunkDelta{ReasoningContent: ev.Delta.Text}, nil, nil)
			return []wire.SSEFrame{f}, err
		case ir.DeltaSignature:
			if ev.Delta.Text == "" || ev.Delta.By == ir.WireGemini {
				return nil, nil
			}
			f, err := e.chunkFrame(ChunkDelta{Signature: ev.Delta.Text}, nil, nil)
			return []wire.SSEFrame{f}, err
		case ir.DeltaSealed:
			if ev.Delta.Sealed == nil || ev.Delta.Sealed.By != ir.WireChat {
				return nil, nil
			}
			f, err := e.chunkFrame(ChunkDelta{ReasoningDetails: []json.RawMessage{ev.Delta.Sealed.Payload}}, nil, nil)
			return []wire.SSEFrame{f}, err
		case ir.DeltaToolArguments:
			if ev.Delta.Text == "" {
				return nil, nil
			}
			tIdx, ok := e.toolIndexByID[ev.PartID]
			if !ok {
				return nil, nil
			}
			f, err := e.chunkFrame(ChunkDelta{
				ToolCalls: []ChunkToolCall{{
					Index:    tIdx,
					Function: ToolCallFunction{Arguments: ev.Delta.Text},
				}},
			}, nil, nil)
			return []wire.SSEFrame{f}, err
		}
		return nil, nil

	case ir.EventMessageEnd:
		if e.ended {
			return nil, nil
		}
		e.ended = true
		reason := chatFinishReason(ev.Stop)
		var frames []wire.SSEFrame
		f, err := e.chunkFrame(ChunkDelta{}, &reason, nil)
		if err != nil {
			return nil, err
		}
		frames = append(frames, f)
		if e.usage != nil {
			uf, err := e.chunkFrame(ChunkDelta{}, nil, encodeChatUsage(e.usage))
			if err != nil {
				return nil, err
			}
			frames = append(frames, uf)
		}
		frames = append(frames, wire.SSEFrame{Data: []byte("[DONE]")})
		return frames, nil

	case ir.EventError:
		if ev.Error == nil {
			return nil, nil
		}
		b, err := json.Marshal(map[string]any{"error": ev.Error})
		if err != nil {
			return nil, err
		}
		e.ended = true
		return []wire.SSEFrame{{Data: b}}, nil
	}
	return nil, nil
}

func (e *StreamEncoder) Flush() ([]wire.SSEFrame, error) {
	if e.ended {
		return nil, nil
	}
	return e.Encode(ir.StreamEvent{Type: ir.EventMessageEnd, Stop: &ir.Stop{Reason: ir.StopIncomplete}})
}
