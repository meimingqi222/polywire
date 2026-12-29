package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

type openGeminiPart struct {
	id    string
	index int
	kind  ir.PartKind // PartKindText | PartKindThinking
}

// StreamDecoder decodes Gemini SSE frames into IR StreamEvents without goroutines.
type StreamDecoder struct {
	opts         wire.ResultDecodeOptions
	started      bool
	ended        bool
	index        int
	open         *openGeminiPart
	stop         *ir.Stop
	hasToolCalls bool
}

func NewStreamDecoder(opts wire.ResultDecodeOptions) *StreamDecoder {
	return &StreamDecoder{opts: opts}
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

func (d *StreamDecoder) Feed(frame wire.SSEFrame) ([]ir.StreamEvent, error) {
	data := bytes.TrimSpace(frame.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil, nil
	}
	var chunk GeminiGenerateContentResponse
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil, nil
	}
	src := ir.Source{Wire: ir.WireGemini, Issuer: d.opts.Issuer}

	if chunk.Error != nil {
		d.ended = true
		errType := chunk.Error.Status
		if errType == "" {
			errType = "api_error"
		}
		errMsg := chunk.Error.Message
		if errMsg == "" {
			errMsg = "Gemini upstream stream error"
		}
		return []ir.StreamEvent{{
			Type: ir.EventError,
			Error: &ir.ErrorInfo{
				Type:    errType,
				Message: errMsg,
				Status:  chunk.Error.Code,
			},
		}}, nil
	}

	var out []ir.StreamEvent
	if !d.started {
		d.started = true
		id := chunk.ResponseID
		if id == "" {
			id = "gemini-stream"
		}
		model := chunk.ModelVersion
		if model == "" {
			model = d.opts.Model
		}
		out = append(out, ir.StreamEvent{
			Type:   ir.EventMessageStart,
			ID:     id,
			Model:  model,
			Source: &src,
		})
	}
	if chunk.UsageMetadata != nil {
		out = append(out, ir.StreamEvent{
			Type:  ir.EventUsage,
			Usage: decodeGeminiUsage(chunk.UsageMetadata),
		})
	}

	if len(chunk.Candidates) > 0 {
		cand := chunk.Candidates[0]
		if cand.Content != nil {
			for _, gp := range cand.Content.Parts {
				decoded := decodeGeminiPart(gp, d.opts.Issuer, true, d.opts.Provenance)
				if decoded == nil {
					continue
				}
				switch part := decoded.(type) {
				case ir.ToolCallPart, ir.ImagePart, ir.FilePart:
					if decoded.PartKind() == ir.PartKindToolCall {
						d.hasToolCalls = true
					}
					d.closeOpen(&out)
					idx := d.index
					d.index++
					pid := fmt.Sprintf("gemini_%s_%d", decoded.PartKind(), idx)
					out = append(out,
						ir.StreamEvent{Type: ir.EventPartStart, PartID: pid, Index: idx, Part: decoded},
						ir.StreamEvent{Type: ir.EventPartEnd, PartID: pid, Index: idx},
					)

				case ir.TextPart:
					if d.open == nil || d.open.kind != ir.PartKindText {
						d.closeOpen(&out)
						idx := d.index
						d.index++
						d.open = &openGeminiPart{id: fmt.Sprintf("text_%d", idx), index: idx, kind: ir.PartKindText}
						out = append(out, ir.StreamEvent{Type: ir.EventPartStart, PartID: d.open.id, Index: idx, Part: ir.TextPart{}})
					}
					if part.Text != "" {
						out = append(out, ir.StreamEvent{
							Type:   ir.EventPartDelta,
							PartID: d.open.id,
							Index:  d.open.index,
							Delta:  &ir.PartDelta{Type: ir.DeltaText, Text: part.Text},
						})
					}
					if part.Signature != nil {
						out = append(out, ir.StreamEvent{
							Type:   ir.EventPartDelta,
							PartID: d.open.id,
							Index:  d.open.index,
							Delta: &ir.PartDelta{
								Type:   ir.DeltaSignature,
								Text:   part.Signature.Value,
								By:     part.Signature.By,
								Issuer: part.Signature.Issuer,
							},
						})
					}

				case ir.ThinkingPart:
					if d.open == nil || d.open.kind != ir.PartKindThinking {
						d.closeOpen(&out)
						idx := d.index
						d.index++
						d.open = &openGeminiPart{id: fmt.Sprintf("thinking_%d", idx), index: idx, kind: ir.PartKindThinking}
						out = append(out, ir.StreamEvent{
							Type:   ir.EventPartStart,
							PartID: d.open.id,
							Index:  idx,
							Part:   ir.ThinkingPart{Source: src},
						})
					}
					if part.Text != "" {
						out = append(out, ir.StreamEvent{
							Type:   ir.EventPartDelta,
							PartID: d.open.id,
							Index:  d.open.index,
							Delta:  &ir.PartDelta{Type: ir.DeltaThinking, Text: part.Text},
						})
					}
					if gp.ThoughtSignature != "" {
						out = append(out, ir.StreamEvent{
							Type:   ir.EventPartDelta,
							PartID: d.open.id,
							Index:  d.open.index,
							Delta:  &ir.PartDelta{Type: ir.DeltaSignature, Text: gp.ThoughtSignature, By: ir.WireGemini, Issuer: d.opts.Issuer},
						})
					}
				}
			}
		}
		if cand.FinishReason != "" {
			d.stop = stopFromGemini(cand.FinishReason, d.hasToolCalls)
		} else if chunk.PromptFeedback != nil && chunk.PromptFeedback.BlockReason != "" {
			d.stop = &ir.Stop{Reason: ir.StopRefusal, Raw: chunk.PromptFeedback.BlockReason}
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
	stop := d.stop
	status := ir.StatusCompleted
	if stop == nil {
		stop = &ir.Stop{Reason: ir.StopIncomplete}
		status = ir.StatusIncomplete
	}
	out = append(out, ir.StreamEvent{
		Type:   ir.EventMessageEnd,
		Stop:   stop,
		Status: status,
	})
	return out, nil
}

type pendingGeminiTool struct {
	id        string
	name      string
	arguments string
	signature string
}

// StreamEncoder encodes IR StreamEvents into Gemini SSE frames without goroutines.
type StreamEncoder struct {
	opts           wire.StreamEncodeOptions
	id             string
	model          string
	usage          *ir.Usage
	ended          bool
	tools          map[string]*pendingGeminiTool
	toolOrder      []string
	geminiThinking map[string]bool
	geminiText     map[string]bool
}

func NewStreamEncoder(opts wire.StreamEncodeOptions) *StreamEncoder {
	return &StreamEncoder{
		opts:           opts,
		model:          opts.Model,
		tools:          make(map[string]*pendingGeminiTool),
		geminiThinking: make(map[string]bool),
		geminiText:     make(map[string]bool),
	}
}

func (e *StreamEncoder) frame(parts []GeminiPart, finishReason string) (wire.SSEFrame, error) {
	if parts == nil {
		parts = []GeminiPart{}
	}
	resp := GeminiGenerateContentResponse{
		Candidates: []GeminiCandidate{{
			Index:        0,
			Content:      &GeminiContent{Role: "model", Parts: parts},
			FinishReason: finishReason,
		}},
		UsageMetadata: encodeGeminiUsage(e.usage),
		ModelVersion:  e.model,
		ResponseID:    e.id,
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return wire.SSEFrame{}, err
	}
	return wire.SSEFrame{Data: b}, nil
}

func (e *StreamEncoder) incompleteFrame() (wire.SSEFrame, error) {
	b, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    502,
			"message": "Upstream stream ended before completion",
			"status":  "api_error",
		},
	})
	return wire.SSEFrame{Data: b}, err
}

func (e *StreamEncoder) Encode(ev ir.StreamEvent) ([]wire.SSEFrame, error) {
	switch ev.Type {
	case ir.EventMessageStart:
		e.id = ev.ID
		if ev.Model != "" {
			e.model = ev.Model
		}
		return nil, nil

	case ir.EventHeartbeat:
		f, err := e.frame([]GeminiPart{}, "")
		return []wire.SSEFrame{f}, err

	case ir.EventUsage:
		if ev.Usage != nil {
			merged := ir.MergeUsage(e.usage, *ev.Usage)
			e.usage = &merged
		}
		return nil, nil

	case ir.EventPartStart:
		switch part := ev.Part.(type) {
		case ir.TextPart:
			e.geminiText[ev.PartID] = true
			sig := ReplayablePartSignature(part.Signature, e.opts.Issuer)
			if part.Text != "" || sig != "" {
				f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(part.Text), ThoughtSignature: sig}}, "")
				return []wire.SSEFrame{f}, err
			}
		case ir.ThinkingPart:
			geminiIssued := ThoughtIssuerMatches(part, e.opts.Issuer)
			if geminiIssued {
				e.geminiThinking[ev.PartID] = true
			}
			sig := ""
			if geminiIssued && part.SignedText != nil && *part.SignedText == part.Text {
				sig = part.Signature
			}
			if part.Text != "" || sig != "" {
				f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(part.Text), Thought: true, ThoughtSignature: sig}}, "")
				return []wire.SSEFrame{f}, err
			}
		case ir.ImagePart, ir.FilePart:
			if media, ok := mediaToGeminiPart(part, e.opts.Issuer); ok {
				f, err := e.frame([]GeminiPart{media}, "")
				return []wire.SSEFrame{f}, err
			}
		case ir.ToolCallPart:
			e.tools[ev.PartID] = &pendingGeminiTool{
				id:        part.ID,
				name:      part.Name,
				arguments: part.Arguments,
				signature: ReplayablePartSignature(part.Signature, e.opts.Issuer),
			}
			e.toolOrder = append(e.toolOrder, ev.PartID)
		}
		return nil, nil

	case ir.EventPartDelta:
		if ev.Delta == nil {
			return nil, nil
		}
		switch ev.Delta.Type {
		case ir.DeltaText:
			f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(ev.Delta.Text)}}, "")
			return []wire.SSEFrame{f}, err
		case ir.DeltaThinking:
			f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(ev.Delta.Text), Thought: true}}, "")
			return []wire.SSEFrame{f}, err
		case ir.DeltaSignature:
			if e.geminiThinking[ev.PartID] {
				f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(""), Thought: true, ThoughtSignature: ev.Delta.Text}}, "")
				return []wire.SSEFrame{f}, err
			}
			if e.geminiText[ev.PartID] &&
				(ev.Delta.By == "" || ev.Delta.By == ir.WireGemini) &&
				(ev.Delta.Issuer == "" || e.opts.Issuer == "" || ev.Delta.Issuer == e.opts.Issuer) {
				f, err := e.frame([]GeminiPart{{Text: ir.StringPtr(""), ThoughtSignature: ev.Delta.Text}}, "")
				return []wire.SSEFrame{f}, err
			}
			if tool, ok := e.tools[ev.PartID]; ok {
				tool.signature += ev.Delta.Text
			}
		case ir.DeltaToolArguments:
			if tool, ok := e.tools[ev.PartID]; ok {
				tool.arguments += ev.Delta.Text
			}
		}
		return nil, nil

	case ir.EventPartEnd:
		delete(e.geminiThinking, ev.PartID)
		delete(e.geminiText, ev.PartID)
		if tool, ok := e.tools[ev.PartID]; ok {
			delete(e.tools, ev.PartID)
			f, err := e.frame([]GeminiPart{{
				FunctionCall: &GeminiFunctionCall{
					ID:   tool.id,
					Name: tool.name,
					Args: parseArgsObject(tool.arguments),
				},
				ThoughtSignature: tool.signature,
			}}, "")
			return []wire.SSEFrame{f}, err
		}
		return nil, nil

	case ir.EventMessageEnd:
		if e.ended {
			return nil, nil
		}
		e.ended = true
		var out []wire.SSEFrame
		// Flush any pending tool calls that did not receive an explicit EventPartEnd.
		for _, pid := range e.toolOrder {
			tool, ok := e.tools[pid]
			if !ok {
				continue
			}
			delete(e.tools, pid)
			tf, err := e.frame([]GeminiPart{{
				FunctionCall: &GeminiFunctionCall{
					ID:   tool.id,
					Name: tool.name,
					Args: parseArgsObject(tool.arguments),
				},
				ThoughtSignature: tool.signature,
			}}, "")
			if err != nil {
				return nil, err
			}
			out = append(out, tf)
		}
		e.toolOrder = nil
		if (ev.Status == ir.StatusIncomplete && (ev.Stop == nil || ev.Stop.Reason != ir.StopMaxTokens)) ||
			(ev.Stop != nil && ev.Stop.Reason == ir.StopIncomplete) {
			f, err := e.incompleteFrame()
			if err != nil {
				return nil, err
			}
			return append(out, f), nil
		}
		f, err := e.frame([]GeminiPart{}, geminiFinishReason(ev.Stop))
		if err != nil {
			return nil, err
		}
		return append(out, f), nil

	case ir.EventError:
		e.ended = true
		code := 500
		status := "api_error"
		msg := "upstream stream error"
		if ev.Error != nil {
			if ev.Error.Status != 0 {
				code = ev.Error.Status
			}
			if ev.Error.Type != "" {
				status = ev.Error.Type
			}
			if ev.Error.Message != "" {
				msg = ev.Error.Message
			}
		}
		b, err := json.Marshal(map[string]any{
			"error": map[string]any{
				"code":    code,
				"message": msg,
				"status":  status,
			},
		})
		return []wire.SSEFrame{{Data: b}}, err
	}
	return nil, nil
}

func (e *StreamEncoder) Flush() ([]wire.SSEFrame, error) {
	if e.ended {
		return nil, nil
	}
	e.ended = true
	f, err := e.incompleteFrame()
	return []wire.SSEFrame{f}, err
}
