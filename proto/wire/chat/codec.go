package chat

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

var (
	dataURLRe           = regexp.MustCompile(`^data:([^;,]+);base64,(.+)$`)
	billingHeaderPrefix = regexp.MustCompile(`^x-anthropic-billing-header:[^\n]*\n\n?`)
	claudeDatedModelRe  = regexp.MustCompile(`^(claude-(?:sonnet|opus)-4)-\d{8}$`)
)

// Codec implements wire.WireCodec for OpenAI Chat Completions.
type Codec struct{}

// NewCodec constructs a Chat Completions WireCodec.
func NewCodec() Codec { return Codec{} }

func (Codec) Wire() ir.Wire { return ir.WireChat }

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

// ImageFromChat converts a Chat image_url string into an IR ImagePart.
func ImageFromChat(url, detail string) ir.ImagePart {
	if m := dataURLRe.FindStringSubmatch(url); len(m) == 3 {
		return ir.ImagePart{
			Source: ir.ImageSource{
				Type:      ir.ImageSourceBase64,
				MediaType: m[1],
				Data:      m[2],
			},
		}
	}
	return ir.ImagePart{
		Source: ir.ImageSource{
			Type:   ir.ImageSourceURL,
			URL:    url,
			Detail: detail,
		},
	}
}

// ImageToChat converts an IR ImagePart into a Chat ImagePart.
func ImageToChat(img ir.ImagePart) ImagePart {
	url := img.Source.URL
	detail := ""
	if img.Source.Type == ir.ImageSourceBase64 {
		url = fmt.Sprintf("data:%s;base64,%s", img.Source.MediaType, img.Source.Data)
	} else {
		detail = img.Source.Detail
	}
	return ImagePart{
		Type: "image_url",
		ImageURL: ImageURL{
			URL:    url,
			Detail: detail,
		},
	}
}

// ReplayableSignature returns the thinking signature if Chat may carry it for issuer.
func ReplayableSignature(part ir.ThinkingPart, issuer string) string {
	if part.Signature == "" {
		return ""
	}
	if part.SignedText != nil && *part.SignedText != part.Text {
		return ""
	}
	if part.Source.Wire == ir.WireGemini {
		return ""
	}
	if part.Source.Issuer != "" && issuer != "" && part.Source.Issuer != issuer {
		return ""
	}
	return part.Signature
}

type chatReasoningBlock struct {
	Text      string
	Signature string
	Sealed    *ir.SealedReasoning
}

func extractChatReasoningBlocks(
	details []json.RawMessage,
	alias string,
	topSig string,
	issuer string,
	store ir.ProvenanceStore,
	signatureOnly bool,
) []chatReasoningBlock {
	var blocks []chatReasoningBlock
	for _, raw := range details {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			continue
		}
		typ, _ := obj["type"].(string)
		if typ == "reasoning.encrypted" {
			sealed := ir.WithSealedIssuer(store, &ir.SealedReasoning{
				By:      ir.WireChat,
				Issuer:  issuer,
				Payload: append(json.RawMessage(nil), raw...),
			})
			if store != nil && sealed.Issuer != "" {
				store.RememberSealedOrigin(sealed)
			}
			blocks = append(blocks, chatReasoningBlock{Sealed: sealed})
			continue
		}
		var cp ContentPart
		_ = json.Unmarshal(raw, &cp)
		text := ExtractReasoningBlockText(cp)
		sig, _ := obj["signature"].(string)
		if sig == "" {
			sig, _ = obj["reasoning_opaque"].(string)
		}
		if text != "" || sig != "" {
			blocks = append(blocks, chatReasoningBlock{Text: text, Signature: sig})
		}
	}
	if len(blocks) == 0 && (alias != "" || (signatureOnly && topSig != "")) {
		blocks = append(blocks, chatReasoningBlock{Text: alias, Signature: topSig})
	} else if len(blocks) == 1 && blocks[0].Signature == "" && topSig != "" && blocks[0].Sealed == nil {
		blocks[0].Signature = topSig
	}
	return blocks
}

func thinkingSourceFor(sig, fallbackIssuer string, store ir.ProvenanceStore) ir.Source {
	if store != nil && sig != "" {
		if origin, ok := store.LookupSignatureOrigin(sig); ok {
			issuer := origin.Issuer
			if issuer == "" {
				issuer = fallbackIssuer
			}
			return ir.Source{Wire: origin.Wire, Issuer: issuer}
		}
	}
	return ir.Source{Wire: ir.WireChat, Issuer: fallbackIssuer}
}

func decodeChatContentParts(raw json.RawMessage, path string, losses *[]ir.DecodeLoss) ([]ir.Part, []ContentPart) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if s, ok := ir.UnmarshalJSONString(raw); ok {
		return []ir.Part{ir.TextPart{Text: s}}, nil
	}
	var arr []ContentPart
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, nil
	}
	var parts []ir.Part
	for i, part := range arr {
		switch part.Type {
		case "text", "output_text":
			parts = append(parts, ir.TextPart{Text: part.Text, CacheControl: part.CacheControl})
		case "image_url":
			if part.ImageURL != nil {
				parts = append(parts, ImageFromChat(part.ImageURL.URL, part.ImageURL.Detail))
			}
		case "file":
			if part.File != nil {
				if m := dataURLRe.FindStringSubmatch(part.File.FileData); len(m) == 3 {
					parts = append(parts, ir.FilePart{
						Source: ir.FileSource{
							Type:      ir.FileSourceBase64,
							MediaType: m[1],
							Data:      m[2],
							Name:      part.File.Filename,
						},
					})
					continue
				}
			}
			if losses != nil {
				*losses = append(*losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("%s[%d]", path, i),
					Feature: "file",
					Action:  ir.LossDrop,
					Reason:  ir.ReasonChatFileNotDataURL,
				})
			}
		case "reasoning", "thinking":
			// Handled separately for assistant turns to preserve ordering/dedup with details
		default:
			if losses != nil {
				*losses = append(*losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("%s[%d]", path, i),
					Feature: part.Type,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonContentBlockDropped,
				})
			}
		}
	}
	return parts, arr
}

func decodeChatTextFormat(raw json.RawMessage) *ir.TextFormat {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var obj struct {
		Type       string         `json:"type"`
		JSONSchema map[string]any `json:"json_schema,omitempty"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Type == "" {
		return nil
	}
	switch obj.Type {
	case "text":
		return &ir.TextFormat{Type: ir.TextFormatText}
	case "json_object":
		return &ir.TextFormat{Type: ir.TextFormatJSONObject}
	case "json_schema":
		return &ir.TextFormat{Type: ir.TextFormatJSONSchema, JSONSchema: obj.JSONSchema}
	default:
		return nil
	}
}

func encodeChatTextFormat(tf *ir.TextFormat) json.RawMessage {
	if tf == nil {
		return nil
	}
	switch tf.Type {
	case ir.TextFormatText:
		return json.RawMessage(`{"type":"text"}`)
	case ir.TextFormatJSONObject:
		return json.RawMessage(`{"type":"json_object"}`)
	case ir.TextFormatJSONSchema:
		schema := tf.JSONSchema
		if inner, ok := tf.JSONSchema["schema"].(map[string]any); ok {
			schema = inner
		}
		name, _ := tf.JSONSchema["name"].(string)
		if name == "" {
			name = "response"
		}
		js := map[string]any{
			"name":   name,
			"schema": schema,
		}
		if desc, ok := tf.JSONSchema["description"].(string); ok && desc != "" {
			js["description"] = desc
		}
		if strict, ok := tf.JSONSchema["strict"].(bool); ok {
			js["strict"] = strict
		}
		b, err := json.Marshal(map[string]any{
			"type":        "json_schema",
			"json_schema": js,
		})
		if err != nil {
			return nil
		}
		return b
	default:
		return nil
	}
}

func decodeToolChoice(raw json.RawMessage) *ir.ToolChoice {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if s, ok := ir.UnmarshalJSONString(raw); ok {
		switch s {
		case "auto":
			return &ir.ToolChoice{Type: ir.ToolChoiceAuto}
		case "none":
			return &ir.ToolChoice{Type: ir.ToolChoiceNone}
		case "required":
			return &ir.ToolChoice{Type: ir.ToolChoiceRequired}
		}
		return nil
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Function.Name != "" {
		return &ir.ToolChoice{Type: ir.ToolChoiceTool, Name: obj.Function.Name}
	}
	return nil
}

func decodeStopSequences(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if s, ok := ir.UnmarshalJSONString(raw); ok {
		return []string{s}
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	return nil
}

func validChatEffort(v string) string {
	switch v {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "auto":
		return v
	default:
		return ""
	}
}

// RequestsWebSearch reports whether a raw Chat payload declares the `web` plugin.
func RequestsWebSearch(payload *ChatCompletionsPayload) bool {
	for _, p := range payload.Plugins {
		if p.ID == "web" {
			return true
		}
	}
	return false
}

// DecodeRequest parses an OpenAI Chat Completions request JSON into RequestIR.
func DecodeRequest(raw []byte, opts wire.RequestDecodeOptions) (*ir.RequestIR, error) {
	var payload ChatCompletionsPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("chat decode request: %w", err)
	}
	req := &ir.RequestIR{
		Model:  payload.Model,
		Source: ir.Source{Wire: ir.WireChat},
		Turns:  make([]ir.Turn, 0, len(payload.Messages)),
	}
	var losses []ir.DecodeLoss

	for i, msg := range payload.Messages {
		path := fmt.Sprintf("messages[%d].content", i)
		switch msg.Role {
		case "system", "developer":
			parts, _ := decodeChatContentParts(msg.Content, path, &losses)
			var textParts []ir.TextPart
			for _, p := range parts {
				if tp, ok := p.(ir.TextPart); ok {
					textParts = append(textParts, tp)
				}
			}
			req.Instructions = append(req.Instructions, ir.Instruction{
				Role:  msg.Role,
				Parts: textParts,
			})
		case "tool":
			parts, _ := decodeChatContentParts(msg.Content, path, &losses)
			var content []ir.ToolResultContent
			for _, p := range parts {
				if trc, ok := p.(ir.ToolResultContent); ok {
					content = append(content, trc)
				}
			}
			req.Turns = append(req.Turns, ir.Turn{
				Role: ir.RoleTool,
				Parts: []ir.Part{ir.ToolResultPart{
					CallID:  msg.ToolCallID,
					Content: content,
				}},
				Source: &ir.Source{Wire: ir.WireChat},
			})
		default:
			parts, rawArr := decodeChatContentParts(msg.Content, path, &losses)
			for _, img := range msg.Images {
				parts = append(parts, ImageFromChat(img.ImageURL.URL, img.ImageURL.Detail))
			}
			role := ir.RoleUser
			if msg.Role == "assistant" {
				role = ir.RoleAssistant
				alias := ExtractReasoningTextAlias(msg.ReasoningText, msg.ReasoningContent, msg.Reasoning, msg.Thinking)
				topSig := ExtractSignatureAlias(msg.ReasoningOpaque, msg.ThinkingSignature, msg.ReasoningSignature, msg.Signature)
				blocks := extractChatReasoningBlocks(msg.ReasoningDetails, alias, topSig, opts.Issuer, opts.Provenance, false)

				var detailParts []ir.Part
				for _, b := range blocks {
					if b.Sealed != nil {
						sealed := b.Sealed
						if opts.Issuer != "" && sealed.Issuer == "" {
							cp := *sealed
							cp.Issuer = opts.Issuer
							sealed = &cp
						}
						detailParts = append(detailParts, ir.ThinkingPart{
							Sealed: sealed,
							Source: ir.Source{Wire: ir.WireChat, Issuer: sealed.Issuer},
						})
						continue
					}
					if b.Text == "" && b.Signature == "" {
						continue
					}
					tp := ir.ThinkingPart{
						Text:      b.Text,
						Signature: b.Signature,
						Source:    thinkingSourceFor(b.Signature, opts.Issuer, opts.Provenance),
					}
					if b.Signature != "" {
						tp.SignedText = ir.StringPtr(b.Text)
					}
					detailParts = append(detailParts, tp)
				}

				var contentReasoning []ir.Part
				for _, cp := range rawArr {
					if cp.Type != "reasoning" && cp.Type != "thinking" {
						continue
					}
					text := ExtractReasoningBlockText(cp)
					if text == "" && cp.Signature == "" {
						continue
					}
					dup := false
					if text != "" {
						for _, dp := range detailParts {
							if existing, ok := dp.(ir.ThinkingPart); ok && existing.Text == text {
								dup = true
								break
							}
						}
					}
					if dup {
						continue
					}
					tp := ir.ThinkingPart{
						Text:      text,
						Signature: cp.Signature,
						Source:    thinkingSourceFor(cp.Signature, opts.Issuer, opts.Provenance),
					}
					if cp.Signature != "" {
						tp.SignedText = ir.StringPtr(text)
					}
					contentReasoning = append(contentReasoning, tp)
				}

				if len(contentReasoning) > 0 || len(detailParts) > 0 {
					prefix := make([]ir.Part, 0, len(contentReasoning)+len(detailParts)+len(parts))
					prefix = append(prefix, contentReasoning...)
					prefix = append(prefix, detailParts...)
					prefix = append(prefix, parts...)
					parts = prefix
				}
				for _, call := range msg.ToolCalls {
					parts = append(parts, ir.ToolCallPart{
						ID:        call.ID,
						Name:      call.Function.Name,
						Arguments: call.Function.Arguments,
					})
				}
			}
			req.Turns = append(req.Turns, ir.Turn{
				Role:   role,
				Parts:  parts,
				Source: &ir.Source{Wire: ir.WireChat},
			})
		}
	}

	if len(losses) > 0 {
		req.DecodeLosses = losses
	}
	if len(payload.Tools) > 0 {
		req.Tools = make([]ir.Tool, 0, len(payload.Tools))
		for _, t := range payload.Tools {
			var strict *bool
			if t.Function.Strict != nil {
				strict = ir.BoolPtr(*t.Function.Strict)
			}
			req.Tools = append(req.Tools, ir.Tool{
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Parameters:  t.Function.Parameters,
				Strict:      strict,
			})
		}
	}
	req.ToolChoice = decodeToolChoice(payload.ToolChoice)

	gen := &ir.GenerationOptions{
		MaxOutputTokens:   payload.MaxTokens,
		TextFormat:        decodeChatTextFormat(payload.ResponseFormat),
		ParallelToolCalls: payload.ParallelToolCalls,
		ServiceTier:       ir.ReadOpenAIServiceTier(payload.ServiceTier),
		Temperature:       payload.Temperature,
		TopP:              payload.TopP,
		StopSequences:     decodeStopSequences(payload.Stop),
		User:              payload.User,
		PromptCacheKey:    strings.TrimSpace(payload.PromptCacheKey),
		Store:             payload.Store,
		Metadata:          payload.Metadata,
	}
	if gen.MaxOutputTokens == nil && payload.MaxCompletionTokens != nil {
		gen.MaxOutputTokens = payload.MaxCompletionTokens
	}
	effort := validChatEffort(payload.ReasoningEffort)
	if effort == "" && payload.Reasoning != nil {
		effort = validChatEffort(payload.Reasoning.Effort)
	}
	if effort != "" || payload.Thinking != nil {
		ro := &ir.ReasoningOptions{Effort: effort}
		if payload.Thinking != nil {
			switch payload.Thinking.Type {
			case "enabled":
				ro.Mode = "enabled"
				ro.BudgetTokens = payload.Thinking.BudgetTokens
			case "adaptive":
				ro.Mode = "adaptive"
			}
		}
		gen.Reasoning = ro
	}
	if RequestsWebSearch(&payload) {
		gen.WebSearch = true
		gen.WebSearchOptions = &ir.WebSearchOptions{WireType: "web"}
	}
	req.Generation = gen
	return req, nil
}

// EncodeRequest encodes RequestIR into OpenAI Chat Completions JSON bytes.
func EncodeRequest(req *ir.RequestIR, opts wire.RequestEncodeOptions) ([]byte, error) {
	messages := make([]Message, 0, len(req.Instructions)+len(req.Turns))

	for _, inst := range req.Instructions {
		var texts []string
		for _, p := range inst.Parts {
			texts = append(texts, p.Text)
		}
		joined := strings.Join(texts, "\n\n")
		joined = strings.TrimLeft(billingHeaderPrefix.ReplaceAllString(joined, ""), " \t\n\r")
		rawContent, _ := json.Marshal(joined)
		messages = append(messages, Message{Role: inst.Role, Content: rawContent})
	}

	for turnIdx := 0; turnIdx < len(req.Turns); turnIdx++ {
		turn := req.Turns[turnIdx]
		for _, p := range turn.Parts {
			if fp, ok := p.(ir.FilePart); ok && fp.Source.Type != ir.FileSourceBase64 {
				return nil, &wire.ErrPayloadUnsupported{Reason: "File content cannot be represented by Chat"}
			}
			if tr, ok := p.(ir.ToolResultPart); ok {
				for _, c := range tr.Content {
					if _, isFile := c.(ir.FilePart); isFile {
						return nil, &wire.ErrPayloadUnsupported{Reason: "File content cannot be represented by Chat"}
					}
				}
			}
		}

		switch turn.Role {
		case ir.RoleUser:
			var results []ir.ToolResultPart
			var other []ir.Part
			for _, p := range turn.Parts {
				switch part := p.(type) {
				case ir.ToolResultPart:
					results = append(results, part)
				case ir.TextPart, ir.ImagePart, ir.FilePart:
					other = append(other, part)
				}
			}
			// Emit all role="tool" messages contiguously before any follow-up user image message,
			// so multi-tool responses carrying images never break tool_call <-> tool adjacency.
			var deferredImages []ContentPart
			for _, res := range results {
				appendToolResultMessage(&messages, res, &deferredImages)
			}
			if len(deferredImages) > 0 {
				rawImgs, _ := json.Marshal(deferredImages)
				messages = append(messages, Message{Role: "user", Content: rawImgs})
			}
			var content []ContentPart
			for _, p := range other {
				switch part := p.(type) {
				case ir.ImagePart:
					img := ImageToChat(part)
					content = append(content, ContentPart{Type: "image_url", ImageURL: &img.ImageURL})
				case ir.FilePart:
					content = append(content, ContentPart{
						Type: "file",
						File: &FileObject{
							FileData: fmt.Sprintf("data:%s;base64,%s", part.Source.MediaType, part.Source.Data),
							Filename: part.Source.Name,
						},
					})
				case ir.TextPart:
					content = append(content, ContentPart{Type: "text", Text: part.Text})
				}
			}
			if len(content) > 0 || len(results) == 0 {
				var rawContent json.RawMessage
				if len(content) == 1 && content[0].Type == "text" {
					rawContent, _ = json.Marshal(content[0].Text)
				} else {
					if content == nil {
						content = []ContentPart{}
					}
					rawContent, _ = json.Marshal(content)
				}
				messages = append(messages, Message{Role: "user", Content: rawContent})
			}

		case ir.RoleTool:
			// Coalesce consecutive RoleTool turns so all tool messages stay contiguous and any
			// tool-result images are emitted in a single user message after the entire tool group.
			var deferredImages []ContentPart
			j := turnIdx
			for j < len(req.Turns) && req.Turns[j].Role == ir.RoleTool {
				for _, p := range req.Turns[j].Parts {
					if tr, ok := p.(ir.ToolResultPart); ok {
						for _, c := range tr.Content {
							if _, isFile := c.(ir.FilePart); isFile {
								return nil, &wire.ErrPayloadUnsupported{Reason: "File content cannot be represented by Chat"}
							}
						}
						appendToolResultMessage(&messages, tr, &deferredImages)
					}
				}
				j++
			}
			turnIdx = j - 1
			if len(deferredImages) > 0 {
				rawImgs, _ := json.Marshal(deferredImages)
				messages = append(messages, Message{Role: "user", Content: rawImgs})
			}

		case ir.RoleAssistant:
			// Defensively coalesce consecutive RoleAssistant turns into one Chat assistant message
			// carrying every parallel tool_call so downstream role="tool" messages match adjacently.
			combinedParts, nextIdx := coalesceChatAssistantParts(req.Turns, turnIdx)
			turnIdx = nextIdx - 1

			var texts []string
			var thinking []ir.ThinkingPart
			var toolCalls []ir.ToolCallPart
			var images []ImagePart
			for _, p := range combinedParts {
				switch part := p.(type) {
				case ir.TextPart:
					texts = append(texts, part.Text)
				case ir.ThinkingPart:
					if opts.PreserveHistoricalReasoning {
						if part.Text != "" || part.Signature != "" ||
							(part.Sealed != nil && part.Sealed.By == ir.WireChat && ir.SealedReplayable(part.Sealed, ir.WireChat, opts.Issuer)) {
							thinking = append(thinking, part)
						}
					}
				case ir.ToolCallPart:
					toolCalls = append(toolCalls, part)
				case ir.ImagePart:
					images = append(images, ImageToChat(part))
				}
			}

			var ordered []ContentPart
			if opts.PreserveReasoningOrder && len(thinking) > 0 {
				for _, p := range combinedParts {
					switch part := p.(type) {
					case ir.TextPart:
						ordered = append(ordered, ContentPart{Type: "text", Text: part.Text})
					case ir.ThinkingPart:
						signed := ReplayableSignature(part, opts.Issuer)
						if part.Text == "" && signed == "" {
							continue
						}
						ordered = append(ordered, ContentPart{Type: "reasoning", Text: part.Text, Signature: signed})
					}
				}
			}

			var details, sealedDetails []json.RawMessage
			var reasoningTexts []string
			var signedThinking []string
			for _, tp := range thinking {
				signed := ReplayableSignature(tp, opts.Issuer)
				if signed != "" {
					signedThinking = append(signedThinking, signed)
				}
				if tp.Text != "" {
					reasoningTexts = append(reasoningTexts, tp.Text)
				}
				if tp.Sealed != nil && tp.Sealed.By == ir.WireChat && tp.Source.Wire == ir.WireChat && ir.SealedReplayable(tp.Sealed, ir.WireChat, opts.Issuer) {
					details = append(details, tp.Sealed.Payload)
					sealedDetails = append(sealedDetails, tp.Sealed.Payload)
				}
				if tp.Text == "" && signed == "" {
					continue
				}
				entry := map[string]any{"type": "reasoning.text", "text": tp.Text}
				if signed != "" {
					entry["signature"] = signed
				}
				b, _ := json.Marshal(entry)
				details = append(details, b)
			}

			msg := Message{Role: "assistant"}
			if len(ordered) > 0 {
				msg.Content, _ = json.Marshal(ordered)
				if len(sealedDetails) > 0 {
					msg.ReasoningDetails = sealedDetails
				}
			} else {
				joinedText := strings.Join(texts, "\n\n")
				if joinedText != "" {
					msg.Content, _ = json.Marshal(joinedText)
				} else {
					msg.Content = json.RawMessage("null")
				}
				reasoningContent := strings.Join(reasoningTexts, "\n\n")
				includeDetails := len(details) > 1 || len(sealedDetails) > 0
				topSig := ""
				if len(signedThinking) == 1 && len(details) <= 1 {
					topSig = signedThinking[0]
				}
				if reasoningContent != "" {
					msg.ReasoningContent = reasoningContent
				}
				if includeDetails {
					msg.ReasoningDetails = details
				}
				if topSig != "" {
					msg.Signature = topSig
				}
			}
			if len(images) > 0 {
				msg.Images = images
			}
			if len(toolCalls) > 0 {
				msg.ToolCalls = make([]ToolCall, 0, len(toolCalls))
				for _, tc := range toolCalls {
					msg.ToolCalls = append(msg.ToolCalls, ToolCall{
						ID:   ir.SanitizeID(tc.ID),
						Type: "function",
						Function: ToolCallFunction{
							Name:      tc.Name,
							Arguments: tc.Arguments,
						},
					})
				}
			}
			messages = append(messages, msg)
		}
	}

	tools, toolChoice, err := encodeChatToolConfig(req)
	if err != nil {
		return nil, err
	}

	gen := req.Generation
	var effort string
	if gen != nil && gen.Reasoning != nil {
		effort = gen.Reasoning.Effort
		if effort == "" && gen.Reasoning.Mode == "enabled" && gen.Reasoning.BudgetTokens != nil {
			effort = ir.BudgetToLevel(*gen.Reasoning.BudgetTokens)
		}
	}

	out := ChatCompletionsPayload{
		Model:      claudeDatedModelRe.ReplaceAllString(req.Model, "$1"),
		Messages:   messages,
		Stream:     opts.Stream,
		Tools:      tools,
		ToolChoice: toolChoice,
	}
	if gen != nil {
		out.MaxTokens = gen.MaxOutputTokens
		out.ServiceTier = ir.ReadOpenAIServiceTier(gen.ServiceTier)
		if len(gen.StopSequences) > 0 {
			out.Stop, _ = json.Marshal(gen.StopSequences)
		}
		if effort != "" && effort != "none" && effort != "auto" {
			out.Temperature = ir.Float64Ptr(1)
		} else {
			out.Temperature = gen.Temperature
		}
		out.TopP = gen.TopP
		out.User = gen.User
		out.ParallelToolCalls = gen.ParallelToolCalls
		out.PromptCacheKey = gen.PromptCacheKey
		out.Store = gen.Store
		out.Metadata = gen.Metadata
		out.ResponseFormat = encodeChatTextFormat(gen.TextFormat)
		if effort != "" && effort != "auto" && !(effort == "none" && (gen.Reasoning == nil || gen.Reasoning.Mode != "enabled")) {
			out.ReasoningEffort = effort
		}
	}
	return json.Marshal(out)
}

func coalesceChatAssistantParts(turns []ir.Turn, startIdx int) ([]ir.Part, int) {
	var parts []ir.Part
	seenToolCallIDs := make(map[string]bool)
	idx := startIdx
	for idx < len(turns) && turns[idx].Role == ir.RoleAssistant {
		for _, p := range turns[idx].Parts {
			if tc, ok := p.(ir.ToolCallPart); ok {
				sanitized := ir.SanitizeID(tc.ID)
				if sanitized != "" {
					if seenToolCallIDs[sanitized] {
						continue
					}
					seenToolCallIDs[sanitized] = true
				}
			}
			parts = append(parts, p)
		}
		idx++
	}
	return parts, idx
}

func appendToolResultMessage(messages *[]Message, res ir.ToolResultPart, deferredImages *[]ContentPart) {
	var texts []string
	for _, c := range res.Content {
		switch part := c.(type) {
		case ir.TextPart:
			texts = append(texts, part.Text)
		case ir.ImagePart:
			img := ImageToChat(part)
			*deferredImages = append(*deferredImages, ContentPart{Type: "image_url", ImageURL: &img.ImageURL})
		}
	}
	rawText, _ := json.Marshal(strings.Join(texts, "\n\n"))
	*messages = append(*messages, Message{
		Role:       "tool",
		ToolCallID: ir.SanitizeID(res.CallID),
		Content:    rawText,
	})
}

func encodeChatToolConfig(req *ir.RequestIR) ([]Tool, json.RawMessage, error) {
	selected := req.Tools
	choice := req.ToolChoice
	if choice != nil && choice.Type == ir.ToolChoiceAllowed {
		declared := make(map[string]struct{}, len(req.Tools))
		for _, t := range req.Tools {
			declared[t.Name] = struct{}{}
		}
		allowed := make(map[string]struct{}, len(choice.Names))
		for _, name := range choice.Names {
			if _, ok := declared[name]; !ok {
				return nil, nil, &wire.ErrPayloadUnsupported{Reason: string(ir.ReasonUndeclaredAllowedTool)}
			}
			allowed[name] = struct{}{}
		}
		var filtered []ir.Tool
		for _, t := range req.Tools {
			if _, ok := allowed[t.Name]; ok {
				filtered = append(filtered, t)
			}
		}
		if choice.Mode == "required" && len(filtered) == 0 {
			return nil, nil, &wire.ErrPayloadUnsupported{Reason: string(ir.ReasonEmptyRequiredTools)}
		}
		selected = filtered
	}

	var tools []Tool
	if len(selected) > 0 {
		tools = make([]Tool, 0, len(selected))
		for _, t := range selected {
			tools = append(tools, Tool{
				Type: "function",
				Function: ToolFunction{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  t.Parameters,
					Strict:      t.Strict,
				},
			})
		}
	}

	var tc json.RawMessage
	if choice != nil {
		switch choice.Type {
		case ir.ToolChoiceTool:
			tc, _ = json.Marshal(map[string]any{
				"type":     "function",
				"function": map[string]any{"name": choice.Name},
			})
		case ir.ToolChoiceAllowed:
			if len(selected) == 0 {
				tc = json.RawMessage(`"none"`)
			} else {
				tc, _ = json.Marshal(choice.Mode)
			}
		case ir.ToolChoiceRequired:
			tc = json.RawMessage(`"required"`)
		case ir.ToolChoiceNone:
			tc = json.RawMessage(`"none"`)
		default:
			tc = json.RawMessage(`"auto"`)
		}
	}
	return tools, tc, nil
}

func stopFromChat(reason *string) *ir.Stop {
	if reason == nil {
		return &ir.Stop{Reason: ir.StopUnknown}
	}
	switch *reason {
	case "length":
		return &ir.Stop{Reason: ir.StopMaxTokens, Raw: *reason}
	case "tool_calls":
		return &ir.Stop{Reason: ir.StopToolCalls, Raw: *reason}
	case "content_filter":
		return &ir.Stop{Reason: ir.StopRefusal, Raw: *reason}
	default:
		return &ir.Stop{Reason: ir.StopComplete, Raw: *reason}
	}
}

func chatFinishReason(stop *ir.Stop) string {
	if stop == nil {
		return "stop"
	}
	switch stop.Reason {
	case ir.StopMaxTokens:
		return "length"
	case ir.StopToolCalls:
		return "tool_calls"
	case ir.StopRefusal:
		if stop.Raw == "content_filter" {
			return "content_filter"
		}
	}
	return "stop"
}

func decodeChatUsage(u *Usage) *ir.Usage {
	if u == nil {
		return nil
	}
	out := &ir.Usage{
		Source:       ir.UsageSourceReported,
		InputTokens:  ir.IntPtr(u.PromptTokens),
		OutputTokens: ir.IntPtr(u.CompletionTokens),
	}
	if u.TotalTokens > 0 {
		out.TotalTokens = ir.IntPtr(u.TotalTokens)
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
	if u.PromptTokensDetails != nil {
		out.CacheReadTokens = u.PromptTokensDetails.CachedTokens
		out.CacheWriteTokens = u.PromptTokensDetails.CacheCreationInputTokens
		if u.PromptTokensDetails.CacheCreation != nil {
			out.CacheWrite1hToken = u.PromptTokensDetails.CacheCreation.Ephemeral1hInputTokens
		}
	}
	if u.CompletionTokensDetails != nil {
		out.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}

func encodeChatUsage(u *ir.Usage) *Usage {
	if u == nil {
		return nil
	}
	inTok := 0
	if u.InputTokens != nil {
		inTok = *u.InputTokens
	}
	outTok := 0
	if u.OutputTokens != nil {
		outTok = *u.OutputTokens
	}
	tot := inTok + outTok
	if u.TotalTokens != nil {
		tot = *u.TotalTokens
	}
	out := &Usage{
		PromptTokens:     inTok,
		CompletionTokens: outTok,
		TotalTokens:      tot,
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
	cc := buildCacheCreationDetail(u.CacheWriteTokens, u.CacheWrite1hToken)
	if (u.CacheReadTokens != nil && *u.CacheReadTokens != 0) || u.CacheWriteTokens != nil || cc != nil {
		out.PromptTokensDetails = &PromptTokensDetails{
			CachedTokens:             u.CacheReadTokens,
			CacheCreationInputTokens: u.CacheWriteTokens,
			CacheCreation:            cc,
		}
	}
	if u.ReasoningTokens != nil {
		out.CompletionTokensDetails = &CompletionTokensDetails{
			ReasoningTokens: u.ReasoningTokens,
		}
	}
	return out
}

// DecodeResult parses an OpenAI ChatCompletionResponse JSON into ResultIR.
func DecodeResult(raw []byte, opts wire.ResultDecodeOptions) (*ir.ResultIR, error) {
	var resp ChatCompletionResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("chat decode result: %w", err)
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("unexpected empty choices in OpenAI response (id: %s)", resp.ID)
	}
	choice := resp.Choices[0]
	msg := choice.Message
	src := ir.Source{Wire: ir.WireChat, Issuer: opts.Issuer}

	// Collect reasoning blocks
	var reasoning []ir.ThinkingPart
	appendThinking := func(text, sig string) {
		if text == "" {
			return
		}
		for _, p := range reasoning {
			if p.Text == text && p.Signature == sig {
				return
			}
		}
		if sig != "" && opts.Provenance != nil {
			opts.Provenance.RememberSignatureOrigin(sig, ir.WireChat, opts.Issuer)
		}
		tp := ir.ThinkingPart{Text: text, Signature: sig, Source: src}
		if sig != "" {
			tp.SignedText = ir.StringPtr(text)
		}
		reasoning = append(reasoning, tp)
	}

	contentStr, isStr := ir.UnmarshalJSONString(msg.Content)
	var contentArr []ContentPart
	isArr := !isStr && len(msg.Content) > 0 && string(msg.Content) != "null" && json.Unmarshal(msg.Content, &contentArr) == nil

	topSig := ExtractSignatureAlias(msg.ReasoningOpaque, msg.ThinkingSignature, msg.ReasoningSignature, msg.Signature)
	if isArr {
		for _, item := range contentArr {
			if item.Type == "reasoning" || item.Type == "thinking" {
				sig := item.Signature
				if sig == "" {
					sig = topSig
				}
				appendThinking(ExtractReasoningBlockText(item), sig)
			}
		}
	}

	alias := ExtractReasoningTextAlias(msg.ReasoningText, msg.ReasoningContent, msg.Reasoning, msg.Thinking)
	blocks := extractChatReasoningBlocks(msg.ReasoningDetails, alias, topSig, opts.Issuer, opts.Provenance, false)
	var contentReasoningText strings.Builder
	for _, r := range reasoning {
		contentReasoningText.WriteString(r.Text)
	}
	for _, b := range blocks {
		if b.Sealed != nil {
			reasoning = append(reasoning, ir.ThinkingPart{Sealed: b.Sealed, Source: src})
			continue
		}
		if b.Text == "" {
			if b.Signature != "" {
				reasoning = append(reasoning, ir.ThinkingPart{Signature: b.Signature, SignedText: ir.StringPtr(""), Source: src})
			}
			continue
		}
		if len(reasoning) > 0 && contentReasoningText.String() == b.Text {
			continue
		}
		appendThinking(b.Text, b.Signature)
	}

	var parts []ir.Part
	switch {
	case isStr:
		for _, r := range reasoning {
			parts = append(parts, r)
		}
		parts = append(parts, ir.TextPart{Text: contentStr})
	case isArr:
		used := make([]bool, len(reasoning))
		for _, item := range contentArr {
			switch item.Type {
			case "text", "output_text":
				parts = append(parts, ir.TextPart{Text: item.Text})
			case "image_url":
				if item.ImageURL != nil {
					parts = append(parts, ImageFromChat(item.ImageURL.URL, item.ImageURL.Detail))
				}
			case "reasoning", "thinking":
				text := ExtractReasoningBlockText(item)
				for idx, r := range reasoning {
					if !used[idx] && r.Text == text && (item.Signature == "" || r.Signature == item.Signature) {
						parts = append(parts, r)
						used[idx] = true
						break
					}
				}
			}
		}
		var unplaced []ir.Part
		for idx, r := range reasoning {
			if !used[idx] {
				unplaced = append(unplaced, r)
			}
		}
		if len(unplaced) > 0 {
			parts = append(unplaced, parts...)
		}
	default:
		for _, r := range reasoning {
			parts = append(parts, r)
		}
	}

	for _, img := range msg.Images {
		parts = append(parts, ImageFromChat(img.ImageURL.URL, img.ImageURL.Detail))
	}
	if msg.Refusal != "" {
		parts = append(parts, ir.TextPart{Text: msg.Refusal})
	}
	for _, call := range msg.ToolCalls {
		parts = append(parts, ir.ToolCallPart{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}

	return &ir.ResultIR{
		ID:        resp.ID,
		Model:     resp.Model,
		Source:    src,
		Parts:     parts,
		Stop:      stopFromChat(choice.FinishReason),
		Usage:     decodeChatUsage(resp.Usage),
		CreatedAt: resp.Created,
	}, nil
}

// EncodeResult encodes ResultIR into OpenAI ChatCompletionResponse JSON bytes.
func EncodeResult(res *ir.ResultIR, opts wire.ResultEncodeOptions) ([]byte, error) {
	var texts []string
	var thinking []ir.ThinkingPart
	var toolCalls []ToolCall
	var images []ImagePart

	for _, p := range res.Parts {
		switch part := p.(type) {
		case ir.TextPart:
			texts = append(texts, part.Text)
		case ir.ThinkingPart:
			thinking = append(thinking, part)
		case ir.ToolCallPart:
			toolCalls = append(toolCalls, ToolCall{
				ID:   ir.SanitizeID(part.ID),
				Type: "function",
				Function: ToolCallFunction{
					Name:      part.Name,
					Arguments: part.Arguments,
				},
			})
		case ir.ImagePart:
			images = append(images, ImageToChat(part))
		}
	}

	var details, sealedDetails []json.RawMessage
	var reasoningTexts []string
	var signedThinking []string
	for _, tp := range thinking {
		signed := ReplayableSignature(tp, opts.Issuer)
		if signed != "" {
			signedThinking = append(signedThinking, signed)
		}
		if tp.Text != "" {
			reasoningTexts = append(reasoningTexts, tp.Text)
		}
		if tp.Sealed != nil && tp.Sealed.By == ir.WireChat && tp.Source.Wire == ir.WireChat {
			details = append(details, tp.Sealed.Payload)
			sealedDetails = append(sealedDetails, tp.Sealed.Payload)
		}
		if tp.Text == "" && signed == "" {
			continue
		}
		entry := map[string]any{"type": "reasoning.text", "text": tp.Text}
		if signed != "" {
			entry["signature"] = signed
		}
		b, _ := json.Marshal(entry)
		details = append(details, b)
	}

	joinedText := strings.Join(texts, "")
	var rawContent json.RawMessage
	if joinedText != "" {
		rawContent, _ = json.Marshal(joinedText)
	} else {
		rawContent = json.RawMessage("null")
	}

	msg := Message{
		Role:    "assistant",
		Content: rawContent,
	}
	if len(images) > 0 {
		msg.Images = images
	}
	if len(toolCalls) > 0 {
		msg.ToolCalls = toolCalls
	}
	if rc := strings.Join(reasoningTexts, "\n\n"); rc != "" {
		msg.ReasoningContent = rc
	}
	if len(details) > 1 || len(sealedDetails) > 0 {
		msg.ReasoningDetails = details
	}
	if len(signedThinking) == 1 && len(details) <= 1 {
		msg.Signature = signedThinking[0]
	}

	created := res.CreatedAt
	if created == 0 {
		created = time.Now().Unix()
	}
	finish := chatFinishReason(res.Stop)
	resp := ChatCompletionResponse{
		ID:      res.ID,
		Object:  "chat.completion",
		Created: created,
		Model:   res.Model,
		Choices: []Choice{{
			Index:        0,
			Message:      msg,
			Logprobs:     nil,
			FinishReason: &finish,
		}},
		Usage: encodeChatUsage(res.Usage),
	}
	return json.Marshal(resp)
}
