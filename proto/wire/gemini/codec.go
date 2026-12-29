package gemini

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

var httpURLRe = regexp.MustCompile(`(?i)^https?://`)

// Codec implements wire.WireCodec for Google Gemini generateContent / streamGenerateContent.
type Codec struct{}

func NewCodec() Codec { return Codec{} }

func (Codec) Wire() ir.Wire { return ir.WireGemini }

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

// GeminiPart represents one part inside a Gemini Content.Parts array.
type GeminiPart struct {
	Text             *string                 `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	InlineData       *GeminiInlineData       `json:"inlineData,omitempty"`
	FileData         *GeminiFileData         `json:"fileData,omitempty"`
	FunctionCall     *GeminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *GeminiFunctionResponse `json:"functionResponse,omitempty"`
}

type GeminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type GeminiFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type GeminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type GeminiFunctionResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response,omitempty"`
}

type GeminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []GeminiPart `json:"parts"`
}

type GeminiUsageMetadata struct {
	PromptTokenCount        *int               `json:"promptTokenCount,omitempty"`
	CandidatesTokenCount    *int               `json:"candidatesTokenCount,omitempty"`
	TotalTokenCount         *int               `json:"totalTokenCount,omitempty"`
	CachedContentTokenCount *int               `json:"cachedContentTokenCount,omitempty"`
	ThoughtsTokenCount      *int               `json:"thoughtsTokenCount,omitempty"`
	ContextWindow           *ContextWindowWire `json:"context_window,omitempty"`
	UsageStatus             string             `json:"usage_status,omitempty"`
}

type ContextWindowWire struct {
	UsedTokens int `json:"used_tokens"`
	MaxTokens  int `json:"max_tokens"`
}

type GeminiCandidate struct {
	Index        int            `json:"index"`
	Content      *GeminiContent `json:"content,omitempty"`
	FinishReason string         `json:"finishReason,omitempty"`
}

type GeminiPromptFeedback struct {
	BlockReason string `json:"blockReason,omitempty"`
}

type GeminiError struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Status  string `json:"status,omitempty"`
}

type GeminiGenerateContentResponse struct {
	Candidates     []GeminiCandidate     `json:"candidates,omitempty"`
	UsageMetadata  *GeminiUsageMetadata  `json:"usageMetadata,omitempty"`
	ModelVersion   string                `json:"modelVersion,omitempty"`
	ResponseID     string                `json:"responseId,omitempty"`
	PromptFeedback *GeminiPromptFeedback `json:"promptFeedback,omitempty"`
	Error          *GeminiError          `json:"error,omitempty"`
}

func isImageMimeType(mime string) bool {
	return strings.HasPrefix(strings.ToLower(mime), "image/")
}

func partSignature(value, issuer string, remember bool, store ir.ProvenanceStore) *ir.PartSignature {
	if value == "" {
		return nil
	}
	if remember && store != nil {
		store.RememberSignatureOrigin(value, ir.WireGemini, issuer)
	}
	by := ir.WireGemini
	resolvedIssuer := issuer
	if !remember && store != nil {
		if origin, ok := store.LookupSignatureOrigin(value); ok {
			by = origin.Wire
			if resolvedIssuer == "" {
				resolvedIssuer = origin.Issuer
			}
		}
	}
	return &ir.PartSignature{Value: value, By: by, Issuer: resolvedIssuer}
}

// ReplayablePartSignature returns the thoughtSignature value only when it belongs to this Gemini wire & issuer.
func ReplayablePartSignature(sig *ir.PartSignature, issuer string) string {
	if ir.SignatureReplayable(sig, ir.WireGemini, issuer) && sig != nil {
		return sig.Value
	}
	return ""
}

// ThoughtIssuerMatches reports whether a thinking part originates from this Gemini issuer.
func ThoughtIssuerMatches(part ir.ThinkingPart, issuer string) bool {
	return part.Source.Wire == ir.WireGemini &&
		(part.Source.Issuer == "" || issuer == "" || part.Source.Issuer == issuer)
}

func decodeGeminiPart(part GeminiPart, issuer string, remember bool, store ir.ProvenanceStore) ir.Part {
	if part.FunctionCall != nil {
		sig := partSignature(part.ThoughtSignature, issuer, remember, store)
		id := part.FunctionCall.ID
		if id == "" {
			id = part.FunctionCall.Name
		}
		args := "{}"
		if part.FunctionCall.Args != nil {
			if b, err := json.Marshal(part.FunctionCall.Args); err == nil {
				args = string(b)
			}
		}
		return ir.ToolCallPart{
			ID:        ir.SanitizeID(id),
			Name:      part.FunctionCall.Name,
			Arguments: args,
			Signature: sig,
		}
	}
	if part.FunctionResponse != nil {
		callID := part.FunctionResponse.ID
		if callID == "" {
			callID = part.FunctionResponse.Name
		}
		respJSON := "{}"
		if part.FunctionResponse.Response != nil {
			if b, err := json.Marshal(part.FunctionResponse.Response); err == nil {
				respJSON = string(b)
			}
		}
		return ir.ToolResultPart{
			CallID:  callID,
			Content: []ir.ToolResultContent{ir.TextPart{Text: respJSON}},
		}
	}
	if part.InlineData != nil && part.InlineData.Data != "" {
		sig := partSignature(part.ThoughtSignature, issuer, remember, store)
		if isImageMimeType(part.InlineData.MimeType) {
			return ir.ImagePart{
				Source: ir.ImageSource{
					Type:      ir.ImageSourceBase64,
					MediaType: part.InlineData.MimeType,
					Data:      part.InlineData.Data,
				},
				Signature: sig,
			}
		}
		return ir.FilePart{
			Source: ir.FileSource{
				Type:      ir.FileSourceBase64,
				MediaType: part.InlineData.MimeType,
				Data:      part.InlineData.Data,
			},
			Signature: sig,
		}
	}
	if part.FileData != nil && part.FileData.FileURI != "" {
		sig := partSignature(part.ThoughtSignature, issuer, remember, store)
		if isImageMimeType(part.FileData.MimeType) {
			return ir.ImagePart{
				Source:    ir.ImageSource{Type: ir.ImageSourceURL, URL: part.FileData.FileURI},
				Signature: sig,
			}
		}
		return ir.FilePart{
			Source:    ir.FileSource{Type: ir.FileSourceURL, URL: part.FileData.FileURI},
			Signature: sig,
		}
	}
	if part.Text == nil {
		return nil
	}
	if part.Thought {
		sig := partSignature(part.ThoughtSignature, issuer, remember, store)
		src := ir.Source{Wire: ir.WireGemini}
		tp := ir.ThinkingPart{Text: *part.Text, Source: src}
		if sig != nil {
			tp.Signature = sig.Value
			tp.SignedText = ir.StringPtr(*part.Text)
			tp.Source = ir.Source{Wire: sig.By, Issuer: sig.Issuer}
		}
		return tp
	}
	sig := partSignature(part.ThoughtSignature, issuer, remember, store)
	return ir.TextPart{Text: *part.Text, Signature: sig}
}

type toolCallIDTracker struct {
	used    map[string]bool
	pending map[string][]string
}

func newToolCallIDTracker() *toolCallIDTracker {
	return &toolCallIDTracker{
		used:    make(map[string]bool),
		pending: make(map[string][]string),
	}
}

func (t *toolCallIDTracker) assignCallID(fc *GeminiFunctionCall) string {
	base := fc.ID
	if base == "" {
		base = fc.Name
	}
	base = ir.SanitizeID(base)
	id := base
	for suffix := 2; t.used[id]; suffix++ {
		id = fmt.Sprintf("%s_%d", base, suffix)
	}
	t.used[id] = true
	t.pending[fc.Name] = append(t.pending[fc.Name], id)
	return id
}

func (t *toolCallIDTracker) matchResultID(fr *GeminiFunctionResponse) string {
	if fr.ID != "" {
		id := ir.SanitizeID(fr.ID)
		q := t.pending[fr.Name]
		for i, cand := range q {
			if cand == id {
				t.pending[fr.Name] = append(q[:i], q[i+1:]...)
				break
			}
		}
		return id
	}
	q := t.pending[fr.Name]
	if len(q) > 0 {
		id := q[0]
		t.pending[fr.Name] = q[1:]
		return id
	}
	return ir.SanitizeID(fr.Name)
}

func geminiPartFeature(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return "unknown"
	}
	first := ""
	for k, v := range m {
		if v == nil {
			continue
		}
		if first == "" {
			first = k
		}
		if k != "thought" && k != "thoughtSignature" {
			return k
		}
	}
	if first != "" {
		return first
	}
	return "unknown"
}

func geminiLevelToEffort(level string) string {
	switch strings.ToLower(level) {
	case "none", "minimal", "low", "medium", "high":
		return strings.ToLower(level)
	default:
		return ""
	}
}

func effortToGeminiLevel(effort string) string {
	switch effort {
	case "minimal":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	default:
		return ""
	}
}

// DecodeRequest parses a Gemini generateContent request JSON into RequestIR.
func DecodeRequest(raw []byte, opts wire.RequestDecodeOptions) (*ir.RequestIR, error) {
	var body struct {
		Model             string            `json:"model,omitempty"`
		Contents          []json.RawMessage `json:"contents"`
		SystemInstruction *struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"systemInstruction,omitempty"`
		Tools      []map[string]json.RawMessage `json:"tools,omitempty"`
		ToolConfig *struct {
			FunctionCallingConfig *struct {
				Mode                 string   `json:"mode"`
				AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
			} `json:"functionCallingConfig,omitempty"`
		} `json:"toolConfig,omitempty"`
		GenerationConfig *struct {
			MaxOutputTokens    *int           `json:"maxOutputTokens,omitempty"`
			Temperature        *float64       `json:"temperature,omitempty"`
			TopP               *float64       `json:"topP,omitempty"`
			TopK               *int           `json:"topK,omitempty"`
			StopSequences      []string       `json:"stopSequences,omitempty"`
			ResponseMimeType   string         `json:"responseMimeType,omitempty"`
			ResponseSchema     map[string]any `json:"responseSchema,omitempty"`
			ResponseJsonSchema map[string]any `json:"responseJsonSchema,omitempty"`
			ThinkingConfig     *struct {
				ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
				ThinkingLevel   string `json:"thinkingLevel,omitempty"`
				IncludeThoughts *bool  `json:"includeThoughts,omitempty"`
			} `json:"thinkingConfig,omitempty"`
		} `json:"generationConfig,omitempty"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("gemini decode request: %w", err)
	}

	req := &ir.RequestIR{
		Model:  body.Model,
		Source: ir.Source{Wire: ir.WireGemini, Issuer: opts.Issuer},
	}
	var losses []ir.DecodeLoss

	// System instruction
	if body.SystemInstruction != nil {
		var sysTexts []string
		for i, rawPart := range body.SystemInstruction.Parts {
			var p GeminiPart
			if json.Unmarshal(rawPart, &p) == nil && p.Text != nil {
				if *p.Text != "" {
					sysTexts = append(sysTexts, *p.Text)
				}
				continue
			}
			losses = append(losses, ir.DecodeLoss{
				Path:    fmt.Sprintf("systemInstruction.parts[%d]", i),
				Feature: geminiPartFeature(rawPart),
				Action:  ir.LossDrop,
				Reason:  ir.ReasonContentBlockDropped,
			})
		}
		if len(sysTexts) > 0 {
			req.Instructions = []ir.Instruction{{
				Role:   "system",
				Parts:  []ir.TextPart{{Text: strings.Join(sysTexts, "\n\n")}},
				Source: &ir.Source{Wire: ir.WireGemini, Issuer: opts.Issuer},
			}}
		}
	}

	// Contents -> Turns
	tracker := newToolCallIDTracker()
	req.Turns = make([]ir.Turn, 0, len(body.Contents))
	for ci, rawContent := range body.Contents {
		var c struct {
			Role  string            `json:"role"`
			Parts []json.RawMessage `json:"parts"`
		}
		if json.Unmarshal(rawContent, &c) != nil {
			continue
		}
		role := ir.RoleUser
		if c.Role == "model" {
			role = ir.RoleAssistant
		}
		var parts []ir.Part
		for pi, rawPart := range c.Parts {
			var gp GeminiPart
			if json.Unmarshal(rawPart, &gp) != nil {
				continue
			}
			decoded := decodeGeminiPart(gp, opts.Issuer, false, opts.Provenance)
			if decoded == nil {
				losses = append(losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("contents[%d].parts[%d]", ci, pi),
					Feature: geminiPartFeature(rawPart),
					Action:  ir.LossDrop,
					Reason:  ir.ReasonContentBlockDropped,
				})
				continue
			}
			if gp.FunctionCall != nil {
				if tc, ok := decoded.(ir.ToolCallPart); ok {
					tc.ID = tracker.assignCallID(gp.FunctionCall)
					decoded = tc
				}
			} else if gp.FunctionResponse != nil {
				if tr, ok := decoded.(ir.ToolResultPart); ok {
					tr.CallID = tracker.matchResultID(gp.FunctionResponse)
					decoded = tr
				}
			}
			parts = append(parts, decoded)
		}
		req.Turns = append(req.Turns, ir.Turn{
			Role:   role,
			Parts:  parts,
			Source: &ir.Source{Wire: ir.WireGemini, Issuer: opts.Issuer},
		})
	}

	// Tools & web_search
	webSearch := false
	for ti, toolMap := range body.Tools {
		for k, v := range toolMap {
			switch k {
			case "google_search", "googleSearch":
				webSearch = true
			case "functionDeclarations":
				var decls []struct {
					Name        string         `json:"name"`
					Description string         `json:"description,omitempty"`
					Parameters  map[string]any `json:"parameters,omitempty"`
				}
				if json.Unmarshal(v, &decls) == nil {
					for _, fn := range decls {
						params := fn.Parameters
						if params == nil {
							params = map[string]any{}
						}
						req.Tools = append(req.Tools, ir.Tool{
							Name:        fn.Name,
							Description: fn.Description,
							Parameters:  params,
						})
					}
				}
			default:
				losses = append(losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("tools[%d].%s", ti, k),
					Feature: k,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonHostedToolDropped,
				})
			}
		}
	}

	// ToolConfig -> ToolChoice
	if body.ToolConfig != nil && body.ToolConfig.FunctionCallingConfig != nil {
		cfg := body.ToolConfig.FunctionCallingConfig
		allowed := cfg.AllowedFunctionNames
		switch cfg.Mode {
		case "NONE":
			req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceNone}
		case "AUTO":
			if len(allowed) > 0 {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAllowed, Mode: "auto", Names: allowed}
			} else {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAuto}
			}
		default: // ANY
			if len(allowed) == 1 {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceTool, Name: allowed[0]}
			} else if len(allowed) > 1 {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAllowed, Mode: "required", Names: allowed}
			} else {
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceRequired}
			}
		}
	}

	// GenerationConfig
	gen := &ir.GenerationOptions{WebSearch: webSearch}
	if cfg := body.GenerationConfig; cfg != nil {
		gen.MaxOutputTokens = cfg.MaxOutputTokens
		gen.Temperature = cfg.Temperature
		gen.TopP = cfg.TopP
		gen.TopK = cfg.TopK
		gen.StopSequences = cfg.StopSequences
		if cfg.ResponseJsonSchema != nil {
			gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatJSONSchema, JSONSchema: cfg.ResponseJsonSchema}
		} else if cfg.ResponseSchema != nil {
			gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatJSONSchema, JSONSchema: cfg.ResponseSchema}
		} else if strings.EqualFold(cfg.ResponseMimeType, "application/json") {
			gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatJSONObject}
		}
		if tc := cfg.ThinkingConfig; tc != nil {
			ro := &ir.ReasoningOptions{
				BudgetTokens: tc.ThinkingBudget,
				Effort:       geminiLevelToEffort(tc.ThinkingLevel),
			}
			if tc.IncludeThoughts != nil {
				if *tc.IncludeThoughts {
					ro.Display = "summarized"
				} else {
					ro.Display = "omitted"
				}
			}
			gen.Reasoning = ro
		}
	}
	if len(losses) > 0 {
		req.DecodeLosses = losses
	}
	req.Generation = gen
	return req, nil
}

func mediaToGeminiPart(part ir.Part, issuer string) (GeminiPart, bool) {
	switch p := part.(type) {
	case ir.ImagePart:
		sig := ReplayablePartSignature(p.Signature, issuer)
		if p.Source.Type == ir.ImageSourceBase64 {
			return GeminiPart{
				InlineData:       &GeminiInlineData{MimeType: p.Source.MediaType, Data: p.Source.Data},
				ThoughtSignature: sig,
			}, true
		}
		if p.Source.Type == ir.ImageSourceURL && httpURLRe.MatchString(p.Source.URL) {
			return GeminiPart{
				FileData:         &GeminiFileData{FileURI: p.Source.URL},
				ThoughtSignature: sig,
			}, true
		}
	case ir.FilePart:
		sig := ReplayablePartSignature(p.Signature, issuer)
		if p.Source.Type == ir.FileSourceBase64 {
			return GeminiPart{
				InlineData:       &GeminiInlineData{MimeType: p.Source.MediaType, Data: p.Source.Data},
				ThoughtSignature: sig,
			}, true
		}
		if p.Source.Type == ir.FileSourceURL && httpURLRe.MatchString(p.Source.URL) {
			return GeminiPart{
				FileData:         &GeminiFileData{FileURI: p.Source.URL},
				ThoughtSignature: sig,
			}, true
		}
	}
	return GeminiPart{}, false
}

func toFunctionResponseParts(tr ir.ToolResultPart, names map[string]string, issuer string) []GeminiPart {
	var texts []string
	for _, entry := range tr.Content {
		if tp, ok := entry.(ir.TextPart); ok {
			texts = append(texts, tp.Text)
		}
	}
	joined := strings.Join(texts, "\n\n")
	var result any = joined
	var parsed any
	if err := json.Unmarshal([]byte(joined), &parsed); err == nil && parsed != nil {
		result = parsed
	}
	fnName := names[tr.CallID]
	if fnName == "" {
		fnName = tr.CallID
	}
	parts := []GeminiPart{{
		FunctionResponse: &GeminiFunctionResponse{
			ID:       tr.CallID,
			Name:     fnName,
			Response: map[string]any{"result": result},
		},
	}}
	for _, entry := range tr.Content {
		if media, ok := mediaToGeminiPart(entry, issuer); ok {
			parts = append(parts, media)
		}
	}
	return parts
}

func thinkingToGeminiPart(part ir.ThinkingPart, issuer string) GeminiPart {
	sig := ""
	if part.Signature != "" && part.SignedText != nil && *part.SignedText == part.Text && ThoughtIssuerMatches(part, issuer) {
		sig = part.Signature
	}
	return GeminiPart{
		Text:             ir.StringPtr(part.Text),
		Thought:          true,
		ThoughtSignature: sig,
	}
}

func parseArgsObject(raw string) map[string]any {
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err == nil && args != nil {
		return args
	}
	return map[string]any{}
}

// EncodeRequest encodes RequestIR into a Gemini generateContent JSON payload.
func EncodeRequest(req *ir.RequestIR, opts wire.RequestEncodeOptions) ([]byte, error) {
	names := make(map[string]string)
	for _, turn := range req.Turns {
		for _, p := range turn.Parts {
			if tc, ok := p.(ir.ToolCallPart); ok {
				names[tc.ID] = tc.Name
			}
		}
	}

	var contents []GeminiContent
	var pendingResults []GeminiPart
	flushResults := func() {
		if len(pendingResults) == 0 {
			return
		}
		contents = append(contents, GeminiContent{Role: "user", Parts: pendingResults})
		pendingResults = nil
	}

	for _, turn := range req.Turns {
		switch turn.Role {
		case ir.RoleTool:
			for _, p := range turn.Parts {
				if tr, ok := p.(ir.ToolResultPart); ok {
					pendingResults = append(pendingResults, toFunctionResponseParts(tr, names, opts.Issuer)...)
				}
			}

		case ir.RoleUser:
			var parts []GeminiPart
			for _, p := range turn.Parts {
				switch part := p.(type) {
				case ir.ToolResultPart:
					pendingResults = append(pendingResults, toFunctionResponseParts(part, names, opts.Issuer)...)
				case ir.TextPart:
					parts = append(parts, GeminiPart{Text: ir.StringPtr(part.Text)})
				case ir.ImagePart, ir.FilePart:
					if media, ok := mediaToGeminiPart(part, opts.Issuer); ok {
						parts = append(parts, media)
					}
				}
			}
			if len(pendingResults) > 0 {
				merged := append(pendingResults, parts...)
				contents = append(contents, GeminiContent{Role: "user", Parts: merged})
				pendingResults = nil
			} else if len(parts) > 0 {
				contents = append(contents, GeminiContent{Role: "user", Parts: parts})
			}

		case ir.RoleAssistant:
			flushResults()
			var parts []GeminiPart
			for _, p := range turn.Parts {
				switch part := p.(type) {
				case ir.ThinkingPart:
					parts = append(parts, thinkingToGeminiPart(part, opts.Issuer))
				case ir.TextPart:
					parts = append(parts, GeminiPart{
						Text:             ir.StringPtr(part.Text),
						ThoughtSignature: ReplayablePartSignature(part.Signature, opts.Issuer),
					})
				case ir.ImagePart, ir.FilePart:
					if media, ok := mediaToGeminiPart(part, opts.Issuer); ok {
						parts = append(parts, media)
					}
				case ir.ToolCallPart:
					parts = append(parts, GeminiPart{
						FunctionCall: &GeminiFunctionCall{
							ID:   part.ID,
							Name: part.Name,
							Args: parseArgsObject(part.Arguments),
						},
						ThoughtSignature: ReplayablePartSignature(part.Signature, opts.Issuer),
					})
				}
			}
			if len(parts) > 0 {
				contents = append(contents, GeminiContent{Role: "model", Parts: parts})
			}
		}
	}
	flushResults()

	out := map[string]any{
		"contents": contents,
	}
	if req.Model != "" {
		out["model"] = req.Model
	}
	if opts.Stream != nil {
		out["stream"] = *opts.Stream
	}

	var sysTexts []string
	for _, inst := range req.Instructions {
		for _, p := range inst.Parts {
			sysTexts = append(sysTexts, p.Text)
		}
	}
	if sys := strings.Join(sysTexts, "\n\n"); sys != "" {
		out["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": sys}},
		}
	}

	var tools []map[string]any
	if len(req.Tools) > 0 {
		decls := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			d := map[string]any{
				"name":       t.Name,
				"parameters": t.Parameters,
			}
			if t.Description != "" {
				d["description"] = t.Description
			}
			decls = append(decls, d)
		}
		tools = append(tools, map[string]any{"functionDeclarations": decls})
	}
	if req.Generation != nil && req.Generation.WebSearch {
		tools = append(tools, map[string]any{"google_search": map[string]any{}})
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}

	if req.ToolChoice != nil {
		fc := map[string]any{}
		switch req.ToolChoice.Type {
		case ir.ToolChoiceNone:
			fc["mode"] = "NONE"
		case ir.ToolChoiceRequired:
			fc["mode"] = "ANY"
		case ir.ToolChoiceTool:
			fc["mode"] = "ANY"
			fc["allowedFunctionNames"] = []string{req.ToolChoice.Name}
		case ir.ToolChoiceAllowed:
			if req.ToolChoice.Mode == "required" {
				fc["mode"] = "ANY"
			} else {
				fc["mode"] = "AUTO"
			}
			fc["allowedFunctionNames"] = req.ToolChoice.Names
		default:
			fc["mode"] = "AUTO"
		}
		out["toolConfig"] = map[string]any{"functionCallingConfig": fc}
	}

	if gen := req.Generation; gen != nil {
		cfg := map[string]any{}
		if gen.MaxOutputTokens != nil {
			cfg["maxOutputTokens"] = *gen.MaxOutputTokens
		}
		if gen.Temperature != nil {
			cfg["temperature"] = *gen.Temperature
		}
		if gen.TopP != nil {
			cfg["topP"] = *gen.TopP
		}
		if gen.TopK != nil {
			cfg["topK"] = *gen.TopK
		}
		if len(gen.StopSequences) > 0 {
			cfg["stopSequences"] = gen.StopSequences
		}
		if gen.Reasoning != nil {
			tc := map[string]any{}
			if gen.Reasoning.BudgetTokens != nil {
				tc["thinkingBudget"] = *gen.Reasoning.BudgetTokens
			} else if gen.Reasoning.Mode == "disabled" {
				tc["thinkingBudget"] = 0
			}
			if gen.Reasoning.Effort == "none" {
				tc["thinkingBudget"] = 0
			} else if lv := effortToGeminiLevel(gen.Reasoning.Effort); lv != "" {
				tc["thinkingLevel"] = lv
			}
			if gen.Reasoning.Display != "" {
				tc["includeThoughts"] = gen.Reasoning.Display == "summarized"
			}
			if len(tc) > 0 {
				cfg["thinkingConfig"] = tc
			}
		}
		if gen.TextFormat != nil {
			switch gen.TextFormat.Type {
			case ir.TextFormatJSONObject:
				cfg["responseMimeType"] = "application/json"
			case ir.TextFormatJSONSchema:
				cfg["responseMimeType"] = "application/json"
				schema := gen.TextFormat.JSONSchema
				if inner, ok := schema["schema"].(map[string]any); ok {
					schema = inner
				}
				cfg["responseSchema"] = schema
			}
		}
		if len(cfg) > 0 {
			out["generationConfig"] = cfg
		}
	}
	return json.Marshal(out)
}

func stopFromGemini(finishReason string, hasToolCalls bool) *ir.Stop {
	switch finishReason {
	case "":
		return &ir.Stop{Reason: ir.StopUnknown}
	case "STOP":
		if hasToolCalls {
			return &ir.Stop{Reason: ir.StopToolCalls, Raw: finishReason}
		}
		return &ir.Stop{Reason: ir.StopComplete, Raw: finishReason}
	case "MAX_TOKENS":
		return &ir.Stop{Reason: ir.StopMaxTokens, Raw: finishReason}
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "BLOCKLIST":
		return &ir.Stop{Reason: ir.StopRefusal, Raw: finishReason}
	case "MALFORMED_FUNCTION_CALL":
		return &ir.Stop{Reason: ir.StopError, Raw: finishReason}
	default:
		return &ir.Stop{Reason: ir.StopComplete, Raw: finishReason}
	}
}

func geminiFinishReason(stop *ir.Stop) string {
	if stop == nil {
		return "STOP"
	}
	switch stop.Reason {
	case ir.StopMaxTokens:
		return "MAX_TOKENS"
	case ir.StopRefusal:
		return "SAFETY"
	default:
		return "STOP"
	}
}

func decodeGeminiUsage(u *GeminiUsageMetadata) *ir.Usage {
	if u == nil {
		return nil
	}
	out := &ir.Usage{
		Source:          ir.UsageSourceReported,
		InputTokens:     u.PromptTokenCount,
		OutputTokens:    u.CandidatesTokenCount,
		TotalTokens:     u.TotalTokenCount,
		CacheReadTokens: u.CachedContentTokenCount,
		ReasoningTokens: u.ThoughtsTokenCount,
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

func encodeGeminiUsage(u *ir.Usage) *GeminiUsageMetadata {
	if u == nil {
		return nil
	}
	out := &GeminiUsageMetadata{
		PromptTokenCount:        u.InputTokens,
		CandidatesTokenCount:    u.OutputTokens,
		TotalTokenCount:         u.TotalTokens,
		CachedContentTokenCount: u.CacheReadTokens,
		ThoughtsTokenCount:      u.ReasoningTokens,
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
	return out
}

// DecodeResult parses a non-streaming GeminiGenerateContentResponse JSON into ResultIR.
func DecodeResult(raw []byte, opts wire.ResultDecodeOptions) (*ir.ResultIR, error) {
	var resp GeminiGenerateContentResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("gemini decode result: %w", err)
	}
	var parts []ir.Part
	hasTools := false
	var candidate *GeminiCandidate
	if len(resp.Candidates) > 0 {
		candidate = &resp.Candidates[0]
		if candidate.Content != nil {
			for _, p := range candidate.Content.Parts {
				decoded := decodeGeminiPart(p, opts.Issuer, true, opts.Provenance)
				if decoded == nil {
					continue
				}
				if decoded.PartKind() == ir.PartKindToolCall {
					hasTools = true
				}
				parts = append(parts, decoded)
			}
		}
	}

	var stop *ir.Stop
	switch {
	case candidate != nil:
		stop = stopFromGemini(candidate.FinishReason, hasTools)
	case resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "":
		stop = &ir.Stop{Reason: ir.StopRefusal, Raw: resp.PromptFeedback.BlockReason}
	default:
		stop = &ir.Stop{Reason: ir.StopUnknown}
	}

	id := resp.ResponseID
	if id == "" {
		id = "gemini-response"
	}
	return &ir.ResultIR{
		ID:     ir.SanitizeID(id),
		Model:  resp.ModelVersion,
		Source: ir.Source{Wire: ir.WireGemini, Issuer: opts.Issuer},
		Parts:  parts,
		Stop:   stop,
		Usage:  decodeGeminiUsage(resp.UsageMetadata),
	}, nil
}

// EncodeResult encodes ResultIR into a GeminiGenerateContentResponse JSON payload.
func EncodeResult(res *ir.ResultIR, opts wire.ResultEncodeOptions) ([]byte, error) {
	parts := make([]GeminiPart, 0, len(res.Parts))
	for _, p := range res.Parts {
		switch part := p.(type) {
		case ir.TextPart:
			parts = append(parts, GeminiPart{
				Text:             ir.StringPtr(part.Text),
				ThoughtSignature: ReplayablePartSignature(part.Signature, opts.Issuer),
			})
		case ir.ImagePart, ir.FilePart:
			if media, ok := mediaToGeminiPart(part, opts.Issuer); ok {
				parts = append(parts, media)
			}
		case ir.ThinkingPart:
			parts = append(parts, thinkingToGeminiPart(part, opts.Issuer))
		case ir.ToolCallPart:
			parts = append(parts, GeminiPart{
				FunctionCall: &GeminiFunctionCall{
					ID:   part.ID,
					Name: part.Name,
					Args: parseArgsObject(part.Arguments),
				},
				ThoughtSignature: ReplayablePartSignature(part.Signature, opts.Issuer),
			})
		}
	}

	resp := GeminiGenerateContentResponse{
		Candidates: []GeminiCandidate{{
			Index:        0,
			Content:      &GeminiContent{Role: "model", Parts: parts},
			FinishReason: geminiFinishReason(res.Stop),
		}},
		UsageMetadata: encodeGeminiUsage(res.Usage),
		ModelVersion:  res.Model,
		ResponseID:    res.ID,
	}
	return json.Marshal(resp)
}
