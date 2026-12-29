package messages

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

var (
	anthropicSearchToolRe = regexp.MustCompile(`^web_search_\d{8}$`)
	httpURLRe             = regexp.MustCompile(`(?i)^https?://`)
	acceptedMediaTypes    = map[string]bool{
		"image/jpeg": true,
		"image/png":  true,
		"image/gif":  true,
		"image/webp": true,
	}
)

// Codec implements wire.WireCodec for Anthropic Messages.
type Codec struct{}

// NewCodec constructs an Anthropic Messages WireCodec.
func NewCodec() Codec { return Codec{} }

func (Codec) Wire() ir.Wire { return ir.WireMessages }

func (Codec) DecodeRequest(raw []byte, opts wire.RequestDecodeOptions) (*ir.RequestIR, error) {
	return DecodeRequest(raw, opts)
}

func (Codec) EncodeRequest(req *ir.RequestIR, opts wire.RequestEncodeOptions) ([]byte, error) {
	return EncodeRequest(req, opts)
}

func (Codec) DecodeResult(raw []byte, opts wire.ResultDecodeOptions) (*ir.ResultIR, error) {
	return DecodeResult(raw, opts)
}

func (Codec) EncodeResult(res *ir.ResultIR, opts wire.ResultEncodeOptions) ([]byte, error) {
	return EncodeResult(res, opts)
}

func (Codec) NewStreamDecoder(opts wire.ResultDecodeOptions) wire.StreamDecoder {
	return NewStreamDecoder(opts)
}

func (Codec) NewStreamEncoder(opts wire.StreamEncodeOptions) wire.StreamEncoder {
	return NewStreamEncoder(opts)
}

func imageToMessages(part ir.ImagePart) *ImageBlock {
	if part.Source.Type == ir.ImageSourceURL {
		if !httpURLRe.MatchString(part.Source.URL) {
			return nil
		}
		return &ImageBlock{
			Type:   "image",
			Source: ImageSource{Type: "url", URL: part.Source.URL},
		}
	}
	if !acceptedMediaTypes[part.Source.MediaType] {
		return nil
	}
	return &ImageBlock{
		Type: "image",
		Source: ImageSource{
			Type:      "base64",
			MediaType: part.Source.MediaType,
			Data:      part.Source.Data,
		},
	}
}

func imageFromMessages(src ImageSource) ir.ImagePart {
	if src.Type == "url" {
		return ir.ImagePart{
			Source: ir.ImageSource{Type: ir.ImageSourceURL, URL: src.URL},
		}
	}
	return ir.ImagePart{
		Source: ir.ImageSource{
			Type:      ir.ImageSourceBase64,
			MediaType: src.MediaType,
			Data:      src.Data,
		},
	}
}

func webSearchResultBlock(part ir.WebSearchResultPart) WebSearchToolResultBlock {
	entries := make([]WebSearchResultEntry, 0, len(part.Results))
	for _, r := range part.Results {
		entries = append(entries, WebSearchResultEntry{
			Type:             "web_search_result",
			URL:              r.URL,
			Title:            r.Title,
			PageAge:          r.PageAge,
			EncryptedContent: r.EncryptedContent,
		})
	}
	return WebSearchToolResultBlock{
		Type:      "web_search_tool_result",
		ToolUseID: ir.SanitizeID(part.ToolUseID),
		Content:   entries,
	}
}

func parseToolInput(raw string) map[string]any {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil && obj != nil {
		return obj
	}
	return map[string]any{}
}

func decodeMessagesContent(raw json.RawMessage, role, path string, opts wire.RequestDecodeOptions, losses *[]ir.DecodeLoss) []ir.Part {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if s, ok := ir.UnmarshalJSONString(raw); ok {
		return []ir.Part{ir.TextPart{Text: s}}
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	var parts []ir.Part
	for i, blkRaw := range blocks {
		var header struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(blkRaw, &header); err != nil {
			continue
		}
		switch header.Type {
		case "text":
			var tb TextBlock
			if json.Unmarshal(blkRaw, &tb) == nil {
				parts = append(parts, ir.TextPart{Text: tb.Text, CacheControl: tb.CacheControl})
			}
		case "image":
			var ib ImageBlock
			if json.Unmarshal(blkRaw, &ib) == nil {
				parts = append(parts, imageFromMessages(ib.Source))
			}
		case "thinking":
			var th ThinkingBlock
			if json.Unmarshal(blkRaw, &th) == nil {
				src := ir.Source{Wire: ir.WireMessages, Issuer: opts.Issuer}
				if th.Signature != "" && opts.Provenance != nil {
					if origin, ok := opts.Provenance.LookupSignatureOrigin(th.Signature); ok {
						src.Wire = origin.Wire
						if origin.Issuer != "" {
							src.Issuer = origin.Issuer
						}
					}
				}
				tp := ir.ThinkingPart{
					Text:      th.Thinking,
					Signature: th.Signature,
					Source:    src,
				}
				if th.Signature != "" {
					tp.SignedText = ir.StringPtr(th.Thinking)
				}
				parts = append(parts, tp)
			}
		case "redacted_thinking":
			var rt RedactedThinkingBlock
			if json.Unmarshal(blkRaw, &rt) == nil && rt.Data != "" {
				sealed := ir.WithSealedIssuer(opts.Provenance, &ir.SealedReasoning{
					By:      ir.WireMessages,
					Issuer:  opts.Issuer,
					Payload: append(json.RawMessage(nil), blkRaw...),
				})
				srcIssuer := opts.Issuer
				if srcIssuer == "" {
					srcIssuer = sealed.Issuer
				}
				parts = append(parts, ir.ThinkingPart{
					Sealed: sealed,
					Source: ir.Source{Wire: ir.WireMessages, Issuer: srcIssuer},
				})
			}
		case "tool_use":
			var tu ToolUseBlock
			if json.Unmarshal(blkRaw, &tu) == nil {
				args := "{}"
				if tu.Input != nil {
					if b, err := json.Marshal(tu.Input); err == nil {
						args = string(b)
					}
				}
				parts = append(parts, ir.ToolCallPart{
					ID:        tu.ID,
					Name:      tu.Name,
					Arguments: args,
				})
			}
		case "tool_result":
			var tr ToolResultBlock
			if json.Unmarshal(blkRaw, &tr) == nil {
				innerParts := decodeMessagesContent(tr.Content, role, fmt.Sprintf("%s[%d].content", path, i), opts, losses)
				var content []ir.ToolResultContent
				for _, p := range innerParts {
					if trc, ok := p.(ir.ToolResultContent); ok {
						content = append(content, trc)
					}
				}
				parts = append(parts, ir.ToolResultPart{
					CallID:  tr.ToolUseID,
					Content: content,
					IsError: tr.IsError,
				})
			}
		case "server_tool_use":
			var stu ServerToolUseBlock
			if json.Unmarshal(blkRaw, &stu) == nil {
				inp := "{}"
				if stu.Input != nil {
					if b, err := json.Marshal(stu.Input); err == nil {
						inp = string(b)
					}
				}
				parts = append(parts, ir.ServerToolUsePart{
					ID:    stu.ID,
					Name:  stu.Name,
					Input: inp,
				})
			}
		case "web_search_tool_result":
			var wsr WebSearchToolResultBlock
			if json.Unmarshal(blkRaw, &wsr) == nil {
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
				parts = append(parts, ir.WebSearchResultPart{
					ToolUseID: wsr.ToolUseID,
					Results:   results,
				})
			}
		default:
			if losses != nil {
				*losses = append(*losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("%s[%d]", path, i),
					Feature: header.Type,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonContentBlockDropped,
				})
			}
		}
	}
	return parts
}

// DecodeRequest parses an Anthropic Messages JSON payload into RequestIR.
func DecodeRequest(raw []byte, opts wire.RequestDecodeOptions) (*ir.RequestIR, error) {
	var payload MessagesPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("messages decode request: %w", err)
	}

	req := &ir.RequestIR{
		Model:  payload.Model,
		Source: ir.Source{Wire: ir.WireMessages},
		Turns:  make([]ir.Turn, 0, len(payload.Messages)),
	}

	if len(payload.System) > 0 && string(payload.System) != "null" {
		if sysStr, ok := ir.UnmarshalJSONString(payload.System); ok {
			req.Instructions = []ir.Instruction{{
				Role:  "system",
				Parts: []ir.TextPart{{Text: sysStr}},
			}}
		} else {
			var sysBlocks []TextBlock
			if err := json.Unmarshal(payload.System, &sysBlocks); err == nil {
				parts := make([]ir.TextPart, 0, len(sysBlocks))
				for _, b := range sysBlocks {
					parts = append(parts, ir.TextPart{Text: b.Text, CacheControl: b.CacheControl})
				}
				req.Instructions = []ir.Instruction{{Role: "system", Parts: parts}}
			}
		}
	}

	var losses []ir.DecodeLoss
	for i, msg := range payload.Messages {
		role := ir.RoleUser
		if msg.Role == "assistant" {
			role = ir.RoleAssistant
		}
		parts := decodeMessagesContent(msg.Content, msg.Role, fmt.Sprintf("messages[%d].content", i), opts, &losses)
		req.Turns = append(req.Turns, ir.Turn{
			Role:   role,
			Parts:  parts,
			Source: &ir.Source{Wire: ir.WireMessages},
		})
	}

	var searchTool *ServerToolDecl
	for i, toolRaw := range payload.Tools {
		var probe map[string]any
		if err := json.Unmarshal(toolRaw, &probe); err != nil {
			continue
		}
		if _, isFunc := probe["input_schema"]; isFunc {
			var td ToolDecl
			if json.Unmarshal(toolRaw, &td) == nil {
				req.Tools = append(req.Tools, ir.Tool{
					Name:        td.Name,
					Description: td.Description,
					Parameters:  td.InputSchema,
				})
			}
			continue
		}
		var st ServerToolDecl
		if json.Unmarshal(toolRaw, &st) == nil {
			if st.Name == "web_search" {
				cp := st
				searchTool = &cp
				continue
			}
			losses = append(losses, ir.DecodeLoss{
				Path:    fmt.Sprintf("tools[%d]", i),
				Feature: st.Type + "_tool",
				Action:  ir.LossDrop,
				Reason:  ir.ReasonHostedToolDropped,
			})
		}
	}

	if len(losses) > 0 {
		req.DecodeLosses = losses
	}

	if payload.ToolChoice != nil {
		switch payload.ToolChoice.Type {
		case "tool":
			if payload.ToolChoice.Name != "" {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceTool, Name: payload.ToolChoice.Name}
			}
		case "any":
			req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceRequired}
		case "none":
			req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceNone}
		default:
			req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAuto}
		}
	}

	gen := &ir.GenerationOptions{
		Temperature:   payload.Temperature,
		TopP:          payload.TopP,
		TopK:          payload.TopK,
		StopSequences: payload.StopSequences,
		ServiceTier:   payload.ServiceTier,
	}
	if payload.MaxTokens > 0 {
		gen.MaxOutputTokens = ir.IntPtr(payload.MaxTokens)
	}
	if payload.ToolChoice != nil && payload.ToolChoice.DisableParallelToolUse != nil {
		gen.ParallelToolCalls = ir.BoolPtr(!*payload.ToolChoice.DisableParallelToolUse)
	}
	if payload.OutputConfig != nil && payload.OutputConfig.Format != nil {
		gen.TextFormat = &ir.TextFormat{
			Type:       ir.TextFormatJSONSchema,
			JSONSchema: map[string]any{"schema": payload.OutputConfig.Format.Schema},
		}
	}
	if payload.Metadata != nil {
		gen.User = payload.Metadata.UserID
	}
	if searchTool != nil {
		gen.WebSearch = true
		gen.WebSearchOptions = &ir.WebSearchOptions{
			WireType:       searchTool.Type,
			MaxUses:        searchTool.MaxUses,
			AllowedDomains: searchTool.AllowedDomains,
			BlockedDomains: searchTool.BlockedDomains,
		}
	}

	effort := payload.ReasoningEffort
	if effort == "" && payload.OutputConfig != nil {
		effort = payload.OutputConfig.Effort
	}
	if payload.Thinking != nil || effort != "" {
		ro := &ir.ReasoningOptions{Effort: effort}
		if payload.Thinking != nil {
			ro.Mode = payload.Thinking.Type
			if payload.Thinking.Type == "enabled" {
				ro.BudgetTokens = payload.Thinking.BudgetTokens
			}
			if payload.Thinking.Type != "disabled" {
				ro.Display = payload.Thinking.Display
			}
		}
		gen.Reasoning = ro
	}
	req.Generation = gen
	return req, nil
}

func asMessagesToolResultContent(parts []ir.ToolResultContent) (json.RawMessage, error) {
	var blocks []any
	for _, p := range parts {
		switch part := p.(type) {
		case ir.FilePart:
			return nil, &wire.ErrPayloadUnsupported{Reason: "File content cannot be represented by Messages"}
		case ir.TextPart:
			blocks = append(blocks, TextBlock{Type: "text", Text: part.Text, CacheControl: part.CacheControl})
		case ir.ImagePart:
			if img := imageToMessages(part); img != nil {
				blocks = append(blocks, *img)
			}
		}
	}
	if len(blocks) == 1 {
		if tb, ok := blocks[0].(TextBlock); ok && tb.CacheControl == nil {
			return json.Marshal(tb.Text)
		}
	}
	if blocks == nil {
		blocks = []any{}
	}
	return json.Marshal(blocks)
}

func toolResultBlocksFromParts(parts []ir.Part) ([]any, error) {
	var blocks []any
	for _, p := range parts {
		tr, ok := p.(ir.ToolResultPart)
		if !ok {
			continue
		}
		contentRaw, err := asMessagesToolResultContent(tr.Content)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, ToolResultBlock{
			Type:      "tool_result",
			ToolUseID: ir.SanitizeID(tr.CallID),
			Content:   contentRaw,
			IsError:   tr.IsError,
		})
	}
	return blocks, nil
}

func userTurnContentRaw(parts []ir.Part, pendingResults []any) json.RawMessage {
	var blocks []any
	carriedImages := false
	for _, p := range parts {
		switch part := p.(type) {
		case ir.TextPart:
			blocks = append(blocks, TextBlock{Type: "text", Text: part.Text, CacheControl: part.CacheControl})
		case ir.ImagePart:
			carriedImages = true
			if img := imageToMessages(part); img != nil {
				blocks = append(blocks, *img)
			}
		case ir.WebSearchResultPart:
			blocks = append(blocks, webSearchResultBlock(part))
		}
	}

	if !carriedImages && len(blocks) == 1 && len(pendingResults) == 0 {
		if tb, ok := blocks[0].(TextBlock); ok && tb.CacheControl == nil {
			if tb.Text != "" {
				raw, _ := json.Marshal(tb.Text)
				return raw
			}
			raw, _ := json.Marshal([]TextBlock{{Type: "text", Text: EmptyTextPlaceholder}})
			return raw
		}
	}

	var merged []any
	if len(pendingResults) > 0 {
		merged = append(merged, pendingResults...)
		for _, b := range blocks {
			if tb, ok := b.(TextBlock); ok && tb.Text == "" {
				continue
			}
			merged = append(merged, b)
		}
	} else {
		merged = blocks
	}
	if len(merged) == 0 {
		merged = []any{TextBlock{Type: "text", Text: EmptyTextPlaceholder}}
	}
	raw, _ := json.Marshal(merged)
	return raw
}

func thinkingToMessages(part ir.ThinkingPart, opts wire.RequestEncodeOptions) (any, bool) {
	if part.Sealed != nil &&
		part.Sealed.By == ir.WireMessages &&
		part.Source.Wire == ir.WireMessages &&
		!opts.ReplayReasoningText &&
		ir.SealedReplayable(part.Sealed, ir.WireMessages, opts.Issuer) {
		var rt RedactedThinkingBlock
		if json.Unmarshal(part.Sealed.Payload, &rt) == nil && rt.Type == "redacted_thinking" && rt.Data != "" {
			return rt, true
		}
	}
	if opts.ReplayReasoningText {
		if part.Text != "" {
			return ThinkingBlock{Type: "thinking", Thinking: part.Text}, true
		}
		return nil, false
	}
	if part.Source.Wire != ir.WireGemini &&
		part.Signature != "" &&
		part.SignedText != nil && *part.SignedText == part.Text &&
		(part.Source.Issuer == "" || opts.Issuer == "" || part.Source.Issuer == opts.Issuer) {
		return ThinkingBlock{
			Type:      "thinking",
			Thinking:  part.Text,
			Signature: part.Signature,
		}, true
	}
	return nil, false
}

// EncodeRequest encodes RequestIR into Anthropic /v1/messages JSON bytes.
func EncodeRequest(req *ir.RequestIR, opts wire.RequestEncodeOptions) ([]byte, error) {
	var systemParts []ir.TextPart
	for _, inst := range req.Instructions {
		systemParts = append(systemParts, inst.Parts...)
	}
	var sysTexts []string
	hasCacheCtrl := false
	for _, p := range systemParts {
		sysTexts = append(sysTexts, p.Text)
		if p.CacheControl != nil {
			hasCacheCtrl = true
		}
	}
	systemText := strings.Join(sysTexts, "\n\n")
	var systemRaw json.RawMessage
	if systemText != "" {
		if hasCacheCtrl {
			blocks := make([]TextBlock, 0, len(systemParts))
			for _, p := range systemParts {
				blocks = append(blocks, TextBlock{Type: "text", Text: p.Text, CacheControl: p.CacheControl})
			}
			systemRaw, _ = json.Marshal(blocks)
		} else {
			systemRaw, _ = json.Marshal(systemText)
		}
	}

	var msgs []Message
	var pendingResults []any
	appendUserContent := func(raw json.RawMessage) {
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == "user" {
			last := &msgs[len(msgs)-1]
			last.Content = mergeConsecutiveUserContent(last.Content, raw)
			return
		}
		msgs = append(msgs, Message{Role: "user", Content: raw})
	}
	flushPending := func() {
		if len(pendingResults) > 0 {
			raw, _ := json.Marshal(pendingResults)
			appendUserContent(raw)
			pendingResults = nil
		}
	}

	for _, turn := range req.Turns {
		switch turn.Role {
		case ir.RoleTool:
			blocks, err := toolResultBlocksFromParts(turn.Parts)
			if err != nil {
				return nil, err
			}
			pendingResults = append(pendingResults, blocks...)

		case ir.RoleUser:
			results, err := toolResultBlocksFromParts(turn.Parts)
			if err != nil {
				return nil, err
			}
			if len(results) > 0 {
				pendingResults = append(pendingResults, results...)
				var rest []ir.Part
				for _, p := range turn.Parts {
					if _, isTR := p.(ir.ToolResultPart); !isTR {
						rest = append(rest, p)
					}
				}
				if len(rest) == 0 {
					continue
				}
				appendUserContent(userTurnContentRaw(rest, pendingResults))
				pendingResults = nil
				continue
			}
			appendUserContent(userTurnContentRaw(turn.Parts, pendingResults))
			pendingResults = nil

		case ir.RoleAssistant:
			flushPending()
			var blocks []any
			for _, p := range turn.Parts {
				if tp, ok := p.(ir.TextPart); ok && strings.TrimSpace(tp.Text) == "" {
					continue
				}
				switch part := p.(type) {
				case ir.ImagePart, ir.FilePart:
					return nil, &wire.ErrPayloadUnsupported{Reason: "Assistant media cannot be represented by Messages"}
				case ir.ThinkingPart:
					if blk, ok := thinkingToMessages(part, opts); ok {
						blocks = append(blocks, blk)
					}
				case ir.TextPart:
					blocks = append(blocks, TextBlock{Type: "text", Text: part.Text})
				case ir.ToolCallPart:
					blocks = append(blocks, ToolUseBlock{
						Type:  "tool_use",
						ID:    ir.SanitizeID(part.ID),
						Name:  part.Name,
						Input: parseToolInput(part.Arguments),
					})
				case ir.ServerToolUsePart:
					blocks = append(blocks, ServerToolUseBlock{
						Type:  "server_tool_use",
						ID:    ir.SanitizeID(part.ID),
						Name:  part.Name,
						Input: parseToolInput(part.Input),
					})
				case ir.WebSearchResultPart:
					blocks = append(blocks, webSearchResultBlock(part))
				}
			}

			if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" {
				last := &msgs[len(msgs)-1]
				merged := mergeConsecutiveAssistantBlocks(last.Content, blocks)
				last.Content, _ = json.Marshal(merged)
			} else {
				if len(blocks) == 0 {
					blocks = []any{TextBlock{Type: "text", Text: EmptyTextPlaceholder}}
				}
				raw, _ := json.Marshal(blocks)
				msgs = append(msgs, Message{Role: "assistant", Content: raw})
			}
		}
	}
	flushPending()

	gen := req.Generation
	maxTokens := defaultMaxTokens
	if gen != nil && gen.MaxOutputTokens != nil {
		maxTokens = *gen.MaxOutputTokens
	}

	var tools []json.RawMessage
	if gen != nil && gen.WebSearch {
		wireType := "web_search_20250305"
		if gen.WebSearchOptions != nil && anthropicSearchToolRe.MatchString(gen.WebSearchOptions.WireType) {
			wireType = gen.WebSearchOptions.WireType
		}
		st := ServerToolDecl{Type: wireType, Name: "web_search"}
		if gen.WebSearchOptions != nil {
			st.MaxUses = gen.WebSearchOptions.MaxUses
			st.AllowedDomains = gen.WebSearchOptions.AllowedDomains
			st.BlockedDomains = gen.WebSearchOptions.BlockedDomains
		}
		b, _ := json.Marshal(st)
		tools = append(tools, b)
	}
	for _, t := range req.Tools {
		params := t.Parameters
		if params == nil {
			params = map[string]any{"type": "object"}
		}
		b, _ := json.Marshal(ToolDecl{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: params,
		})
		tools = append(tools, b)
	}

	var tc *ToolChoice
	if req.ToolChoice != nil {
		tc = &ToolChoice{}
		switch req.ToolChoice.Type {
		case ir.ToolChoiceTool:
			tc.Type = "tool"
			tc.Name = req.ToolChoice.Name
		case ir.ToolChoiceRequired:
			tc.Type = "any"
		case ir.ToolChoiceNone:
			tc.Type = "none"
		default:
			tc.Type = "auto"
		}
		if gen != nil && gen.ParallelToolCalls != nil && !*gen.ParallelToolCalls {
			tc.DisableParallelToolUse = ir.BoolPtr(true)
		}
	} else if gen != nil && gen.ParallelToolCalls != nil && !*gen.ParallelToolCalls && len(tools) > 0 {
		tc = &ToolChoice{
			Type:                   "auto",
			DisableParallelToolUse: ir.BoolPtr(true),
		}
	}

	var claudeEffort string
	if gen != nil && gen.Reasoning != nil {
		switch gen.Reasoning.Effort {
		case "minimal", "low":
			claudeEffort = "low"
		case "medium":
			claudeEffort = "medium"
		case "high":
			claudeEffort = "high"
		case "xhigh", "max":
			if opts.PreserveReasoningEffort {
				claudeEffort = gen.Reasoning.Effort
			} else {
				claudeEffort = "high"
			}
		}
	}

	out := MessagesPayload{
		Model:      req.Model,
		Messages:   msgs,
		MaxTokens:  maxTokens,
		System:     systemRaw,
		Stream:     opts.Stream,
		Tools:      tools,
		ToolChoice: tc,
	}
	if gen != nil {
		out.ServiceTier = ir.ReadAnthropicServiceTier(gen.ServiceTier)
		out.StopSequences = gen.StopSequences
		out.Temperature = gen.Temperature
		out.TopP = gen.TopP
		out.TopK = gen.TopK
		if gen.User != "" {
			out.Metadata = &RequestMetadata{UserID: gen.User}
		}
		if claudeEffort != "" {
			out.Thinking = &ThinkingConfig{Type: "adaptive"}
		} else if gen.Reasoning != nil {
			switch gen.Reasoning.Mode {
			case "enabled":
				out.Thinking = &ThinkingConfig{
					Type:         "enabled",
					BudgetTokens: gen.Reasoning.BudgetTokens,
					Display:      gen.Reasoning.Display,
				}
			case "adaptive":
				out.Thinking = &ThinkingConfig{
					Type:    "adaptive",
					Display: gen.Reasoning.Display,
				}
			case "disabled":
				out.Thinking = &ThinkingConfig{Type: "disabled"}
			default:
				if gen.Reasoning.BudgetTokens != nil && *gen.Reasoning.BudgetTokens > 0 {
					out.Thinking = &ThinkingConfig{
						Type:         "enabled",
						BudgetTokens: gen.Reasoning.BudgetTokens,
						Display:      gen.Reasoning.Display,
					}
				}
			}
		}
		if claudeEffort != "" || (gen.TextFormat != nil && gen.TextFormat.Type == ir.TextFormatJSONSchema) {
			oc := &OutputConfig{Effort: claudeEffort}
			if gen.TextFormat != nil && gen.TextFormat.Type == ir.TextFormatJSONSchema {
				schema := gen.TextFormat.JSONSchema
				if inner, ok := schema["schema"].(map[string]any); ok {
					schema = inner
				}
				oc.Format = &OutputFormat{Type: "json_schema", Schema: schema}
			}
			out.OutputConfig = oc
		}
	}
	return json.Marshal(out)
}

func mergeConsecutiveUserContent(prevRaw, nextRaw json.RawMessage) json.RawMessage {
	toBlocks := func(raw json.RawMessage) []any {
		if s, ok := ir.UnmarshalJSONString(raw); ok {
			if s == "" || s == EmptyTextPlaceholder {
				return nil
			}
			return []any{TextBlock{Type: "text", Text: s}}
		}
		var rawSlice []json.RawMessage
		if json.Unmarshal(raw, &rawSlice) != nil {
			return nil
		}
		out := make([]any, 0, len(rawSlice))
		for _, item := range rawSlice {
			var tb TextBlock
			if len(rawSlice) == 1 && json.Unmarshal(item, &tb) == nil && tb.Type == "text" && tb.Text == EmptyTextPlaceholder {
				break
			}
			out = append(out, item)
		}
		return out
	}
	merged := append(toBlocks(prevRaw), toBlocks(nextRaw)...)
	if len(merged) == 0 {
		merged = []any{TextBlock{Type: "text", Text: EmptyTextPlaceholder}}
	}
	b, _ := json.Marshal(merged)
	return b
}

func mergeConsecutiveAssistantBlocks(prevRaw json.RawMessage, appended []any) []any {
	var prev []any
	if prevStr, ok := ir.UnmarshalJSONString(prevRaw); ok {
		if prevStr != EmptyTextPlaceholder {
			prev = []any{TextBlock{Type: "text", Text: prevStr}}
		}
	} else {
		var rawSlice []json.RawMessage
		if json.Unmarshal(prevRaw, &rawSlice) == nil {
			for _, item := range rawSlice {
				var tb TextBlock
				if len(rawSlice) == 1 && json.Unmarshal(item, &tb) == nil && tb.Type == "text" && tb.Text == EmptyTextPlaceholder {
					break
				}
				prev = append(prev, item)
			}
		}
	}

	existingToolIDs := make(map[string]struct{})
	for _, p := range prev {
		if raw, ok := p.(json.RawMessage); ok {
			var probe struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(raw, &probe) == nil && probe.Type == "tool_use" && probe.ID != "" {
				existingToolIDs[probe.ID] = struct{}{}
			}
		}
	}
	for _, blk := range appended {
		if tu, ok := blk.(ToolUseBlock); ok {
			if _, dup := existingToolIDs[tu.ID]; dup {
				continue
			}
		}
		prev = append(prev, blk)
	}
	if len(prev) == 0 {
		return []any{TextBlock{Type: "text", Text: EmptyTextPlaceholder}}
	}
	return prev
}

func stopFromMessages(reason string) *ir.Stop {
	switch reason {
	case "max_tokens":
		return &ir.Stop{Reason: ir.StopMaxTokens, Raw: reason}
	case "tool_use":
		return &ir.Stop{Reason: ir.StopToolCalls, Raw: reason}
	case "stop_sequence":
		return &ir.Stop{Reason: ir.StopSequence, Raw: reason}
	case "pause_turn":
		return &ir.Stop{Reason: ir.StopPause, Raw: reason}
	case "refusal":
		return &ir.Stop{Reason: ir.StopRefusal, Raw: reason}
	case "end_turn":
		return &ir.Stop{Reason: ir.StopComplete, Raw: reason}
	default:
		return &ir.Stop{Reason: ir.StopUnknown, Raw: reason}
	}
}

func messagesStopReason(stop *ir.Stop) string {
	if stop == nil {
		return "end_turn"
	}
	switch stop.Reason {
	case ir.StopMaxTokens:
		return "max_tokens"
	case ir.StopToolCalls:
		return "tool_use"
	case ir.StopSequence:
		if stop.Raw == "stop_sequence" {
			return "stop_sequence"
		}
	case ir.StopPause:
		if stop.Raw == "pause_turn" {
			return "pause_turn"
		}
	case ir.StopRefusal:
		if stop.Raw == "refusal" {
			return "refusal"
		}
	}
	return "end_turn"
}

// inclusiveInputTokens converts Anthropic NET input_tokens + cache buckets into IR INCLUSIVE input tokens.
func decodeAnthropicUsage(u Usage, source ir.UsageSource) *ir.Usage {
	cacheRead := 0
	if u.CacheReadInputTokens != nil {
		cacheRead = *u.CacheReadInputTokens
	}
	cacheWrite := 0
	if u.CacheCreationInputTokens != nil {
		cacheWrite = *u.CacheCreationInputTokens
	}
	totalInput := u.InputTokens + cacheRead + cacheWrite
	out := &ir.Usage{
		Source:           source,
		InputTokens:      ir.IntPtr(totalInput),
		OutputTokens:     ir.IntPtr(u.OutputTokens),
		TotalTokens:      ir.IntPtr(totalInput + u.OutputTokens),
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
	if u.CacheCreation != nil {
		out.CacheWrite1hToken = u.CacheCreation.Ephemeral1hInputTokens
	}
	if u.UsageStatus == "pending" {
		out.UsagePending = ir.BoolPtr(true)
	}
	if u.ContextWindow != nil {
		out.ContextWindow = &ir.ContextWindowMetadata{
			UsedTokens:  ir.IntPtr(u.ContextWindow.UsedTokens),
			LimitTokens: ir.IntPtr(u.ContextWindow.MaxTokens),
		}
	}
	return out
}

// encodeAnthropicUsage converts IR INCLUSIVE input tokens into Anthropic NET input_tokens (conservation invariant).
func encodeAnthropicUsage(u *ir.Usage, fallbackInput int) Usage {
	var promptTokens, completionTokens int
	var cacheRead, cacheWrite int
	if u != nil {
		if u.InputTokens != nil {
			promptTokens = *u.InputTokens
		} else if u.UsagePending == nil || !*u.UsagePending {
			promptTokens = fallbackInput
		}
		if u.OutputTokens != nil {
			completionTokens = *u.OutputTokens
		}
		if u.CacheReadTokens != nil {
			cacheRead = *u.CacheReadTokens
		}
		if u.CacheWriteTokens != nil {
			cacheWrite = *u.CacheWriteTokens
		}
	} else {
		promptTokens = fallbackInput
	}

	netInput := promptTokens - cacheRead - cacheWrite
	if netInput < 0 {
		netInput = 0
	}
	out := Usage{
		InputTokens:  netInput,
		OutputTokens: completionTokens,
	}
	if u != nil {
		if u.CacheReadTokens != nil && *u.CacheReadTokens != 0 {
			out.CacheReadInputTokens = u.CacheReadTokens
		}
		if u.CacheWriteTokens != nil {
			out.CacheCreationInputTokens = u.CacheWriteTokens
		}
		if u.CacheWrite1hToken != nil && *u.CacheWrite1hToken > 0 {
			ephem1h := *u.CacheWrite1hToken
			ephem5m := 0
			if u.CacheWriteTokens != nil && *u.CacheWriteTokens > ephem1h {
				ephem5m = *u.CacheWriteTokens - ephem1h
			}
			out.CacheCreation = &CacheCreationUsage{
				Ephemeral5mInputTokens: ir.IntPtr(ephem5m),
				Ephemeral1hInputTokens: ir.IntPtr(ephem1h),
			}
		}
		if u.UsagePending != nil && *u.UsagePending {
			out.UsageStatus = "pending"
		}
		if u.ContextWindow != nil && u.ContextWindow.UsedTokens != nil && u.ContextWindow.LimitTokens != nil {
			out.ContextWindow = &ContextWindowWire{
				UsedTokens: *u.ContextWindow.UsedTokens,
				MaxTokens:  *u.ContextWindow.LimitTokens,
			}
		}
	}
	return out
}

// DecodeResult parses a non-streaming Anthropic MessagesResponse JSON into ResultIR.
func DecodeResult(raw []byte, opts wire.ResultDecodeOptions) (*ir.ResultIR, error) {
	var resp MessagesResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("messages decode result: %w", err)
	}
	src := ir.Source{Wire: ir.WireMessages, Issuer: opts.Issuer}
	parts := make([]ir.Part, 0, len(resp.Content))
	for _, blkRaw := range resp.Content {
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(blkRaw, &header) != nil {
			continue
		}
		switch header.Type {
		case "text":
			var tb TextBlock
			if json.Unmarshal(blkRaw, &tb) == nil {
				parts = append(parts, ir.TextPart{Text: tb.Text})
			}
		case "thinking":
			var th ThinkingBlock
			if json.Unmarshal(blkRaw, &th) == nil {
				if th.Signature != "" && opts.Provenance != nil {
					opts.Provenance.RememberSignatureOrigin(th.Signature, ir.WireMessages, opts.Issuer)
				}
				tp := ir.ThinkingPart{
					Text:      th.Thinking,
					Signature: th.Signature,
					Source:    src,
				}
				if th.Signature != "" {
					tp.SignedText = ir.StringPtr(th.Thinking)
				}
				parts = append(parts, tp)
			}
		case "redacted_thinking":
			var rt RedactedThinkingBlock
			if json.Unmarshal(blkRaw, &rt) == nil && rt.Data != "" {
				sealed := ir.WithSealedIssuer(opts.Provenance, &ir.SealedReasoning{
					By:      ir.WireMessages,
					Issuer:  opts.Issuer,
					Payload: append(json.RawMessage(nil), blkRaw...),
				})
				if opts.Provenance != nil && sealed.Issuer != "" {
					opts.Provenance.RememberSealedOrigin(sealed)
				}
				parts = append(parts, ir.ThinkingPart{Sealed: sealed, Source: src})
			}
		case "tool_use":
			var tu ToolUseBlock
			if json.Unmarshal(blkRaw, &tu) == nil {
				args := "{}"
				if tu.Input != nil {
					if b, err := json.Marshal(tu.Input); err == nil {
						args = string(b)
					}
				}
				parts = append(parts, ir.ToolCallPart{ID: tu.ID, Name: tu.Name, Arguments: args})
			}
		case "server_tool_use":
			var stu ServerToolUseBlock
			if json.Unmarshal(blkRaw, &stu) == nil {
				inp := "{}"
				if stu.Input != nil {
					if b, err := json.Marshal(stu.Input); err == nil {
						inp = string(b)
					}
				}
				parts = append(parts, ir.ServerToolUsePart{ID: stu.ID, Name: stu.Name, Input: inp})
			}
		case "web_search_tool_result":
			var wsr WebSearchToolResultBlock
			if json.Unmarshal(blkRaw, &wsr) == nil {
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
				parts = append(parts, ir.WebSearchResultPart{ToolUseID: wsr.ToolUseID, Results: results})
			}
		}
	}

	return &ir.ResultIR{
		ID:     resp.ID,
		Model:  resp.Model,
		Source: src,
		Parts:  parts,
		Stop:   stopFromMessages(resp.StopReason),
		Usage:  decodeAnthropicUsage(resp.Usage, ir.UsageSourceReported),
	}, nil
}

// EncodeResult encodes ResultIR into an Anthropic MessagesResponse JSON payload.
func EncodeResult(res *ir.ResultIR, _ wire.ResultEncodeOptions) ([]byte, error) {
	content := make([]json.RawMessage, 0, len(res.Parts))
	for _, p := range res.Parts {
		switch part := p.(type) {
		case ir.ThinkingPart:
			if part.Sealed != nil && part.Sealed.By == ir.WireMessages && part.Source.Wire == ir.WireMessages {
				var rt RedactedThinkingBlock
				if json.Unmarshal(part.Sealed.Payload, &rt) == nil && rt.Type == "redacted_thinking" && rt.Data != "" {
					b, _ := json.Marshal(rt)
					content = append(content, b)
					continue
				}
			}
			if part.Sealed != nil && part.Text == "" && part.Signature == "" {
				continue
			}
			tb := ThinkingBlock{Type: "thinking", Thinking: part.Text}
			if part.Source.Wire != ir.WireGemini && part.SignedText != nil && *part.SignedText == part.Text && part.Signature != "" {
				tb.Signature = part.Signature
			}
			b, _ := json.Marshal(tb)
			content = append(content, b)

		case ir.TextPart:
			b, _ := json.Marshal(TextBlock{Type: "text", Text: part.Text})
			content = append(content, b)

		case ir.ImagePart:
			return nil, &wire.ErrPayloadUnsupported{Reason: wire.MessagesImageOutputError}

		case ir.ServerToolUsePart:
			b, _ := json.Marshal(ServerToolUseBlock{
				Type:  "server_tool_use",
				ID:    ir.SanitizeID(part.ID),
				Name:  part.Name,
				Input: parseToolInput(part.Input),
			})
			content = append(content, b)

		case ir.WebSearchResultPart:
			b, _ := json.Marshal(webSearchResultBlock(part))
			content = append(content, b)

		case ir.ToolCallPart:
			b, _ := json.Marshal(ToolUseBlock{
				Type:  "tool_use",
				ID:    ir.SanitizeID(part.ID),
				Name:  part.Name,
				Input: parseToolInput(part.Arguments),
			})
			content = append(content, b)
		}
	}

	resp := MessagesResponse{
		ID:           res.ID,
		Type:         "message",
		Role:         "assistant",
		Model:        res.Model,
		Content:      content,
		StopReason:   messagesStopReason(res.Stop),
		StopSequence: nil,
		Usage:        encodeAnthropicUsage(res.Usage, 0),
	}
	return json.Marshal(resp)
}
