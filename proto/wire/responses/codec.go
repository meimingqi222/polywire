package responses

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

var (
	dataURLRe             = regexp.MustCompile(`(?s)^data:([^;,]+);base64,(.+)$`)
	responsesSearchToolRe = regexp.MustCompile(`^web_search(?:_preview)?(?:_\d{4}_\d{2}_\d{2})?$`)
)

// NewResponseID avoids collisions with missing or recycled upstream IDs.
func NewResponseID() string { return "resp_" + rand.Text() }

// Codec implements wire.WireCodec for OpenAI Responses API (/v1/responses).
type Codec struct{}

func NewCodec() Codec { return Codec{} }

func (Codec) Wire() ir.Wire { return ir.WireResponses }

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

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asIntPtr(v any) *int {
	if f, ok := v.(float64); ok {
		i := int(f)
		return &i
	}
	return nil
}

func asFloatPtr(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}

func asBoolPtr(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

// GetReasoningText extracts readable reasoning text from a Responses reasoning item
// (checking both summary[].text and content[].text).
func GetReasoningText(item map[string]any) string {
	var parts []string
	for _, entry := range asSlice(item["summary"]) {
		if m := asMap(entry); m != nil {
			if t := asString(m["text"]); t != "" {
				parts = append(parts, t)
			}
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	for _, entry := range asSlice(item["content"]) {
		if m := asMap(entry); m != nil {
			if t := asString(m["text"]); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func flatToolName(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "__" + name
}

func customToolParameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"input": map[string]any{
				"type":        "string",
				"description": "The tool's free-form input, the whole of it, exactly as it is to be run.",
			},
		},
		"required":             []string{"input"},
		"additionalProperties": false,
	}
}

func customToolDescription(tm map[string]any) string {
	own := strings.TrimSpace(asString(tm["description"]))
	var sb strings.Builder
	if own != "" {
		sb.WriteString(own)
		sb.WriteString("\n\n")
	}
	sb.WriteString("Put the tool's whole free-form input, as it is to be run, in the `input` string; it is passed on as written, so it is not itself JSON.")
	if format := asMap(tm["format"]); format != nil {
		def := strings.TrimSpace(asString(format["definition"]))
		if asString(format["type"]) == "grammar" && def != "" {
			syntax := asString(format["syntax"])
			if syntax == "" {
				syntax = "the"
			}
			sb.WriteString("\n\nThe input follows this ")
			sb.WriteString(syntax)
			sb.WriteString(" grammar:\n")
			sb.WriteString(def)
		}
	}
	return sb.String()
}

func customToolInputFromArgs(args string) string {
	var raw any
	if err := json.Unmarshal([]byte(args), &raw); err == nil {
		if s, ok := raw.(string); ok {
			return s
		}
		if obj, ok := raw.(map[string]any); ok {
			if inp, ok := obj["input"].(string); ok {
				return inp
			}
		}
	}
	return args
}

func customToolArgsFromInput(input string) string {
	b, _ := json.Marshal(map[string]string{"input": input})
	return string(b)
}

func imagePartFromGenerationCall(item map[string]any) (ir.ImagePart, bool) {
	result := asString(item["result"])
	if result == "" {
		return ir.ImagePart{}, false
	}
	id := asString(item["id"])
	if strings.HasPrefix(result, "http://") || strings.HasPrefix(result, "https://") {
		return ir.ImagePart{
			ID:     id,
			Source: ir.ImageSource{Type: ir.ImageSourceURL, URL: result},
		}, true
	}
	if m := dataURLRe.FindStringSubmatch(result); len(m) == 3 {
		return ir.ImagePart{
			ID: id,
			Source: ir.ImageSource{
				Type:      ir.ImageSourceBase64,
				MediaType: m[1],
				Data:      m[2],
			},
		}, true
	}
	mediaType := "image/png"
	if fmtVal := strings.ToLower(asString(item["output_format"])); fmtVal != "" {
		switch fmtVal {
		case "jpeg", "jpg":
			mediaType = "image/jpeg"
		case "webp":
			mediaType = "image/webp"
		}
	}
	return ir.ImagePart{
		ID: id,
		Source: ir.ImageSource{
			Type:      ir.ImageSourceBase64,
			MediaType: mediaType,
			Data:      result,
		},
	}, true
}

func responsesImageCall(part ir.ImagePart, id string) map[string]any {
	res := part.Source.URL
	if part.Source.Type == ir.ImageSourceBase64 {
		res = part.Source.Data
	}
	return map[string]any{
		"type":   "image_generation_call",
		"id":     id,
		"status": "completed",
		"result": res,
	}
}

func decodeResponsesContent(val any, path string, losses *[]ir.DecodeLoss) ([]ir.Part, error) {
	if s, ok := val.(string); ok {
		return []ir.Part{ir.TextPart{Text: s}}, nil
	}
	arr := asSlice(val)
	if arr == nil {
		return nil, nil
	}
	var parts []ir.Part
	for i, rawPart := range arr {
		m := asMap(rawPart)
		if m == nil {
			return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses content part"}
		}
		typ := asString(m["type"])
		switch typ {
		case "input_text", "output_text", "text":
			txt, ok := m["text"].(string)
			if !ok {
				return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses text content"}
			}
			parts = append(parts, ir.TextPart{Text: txt})
		case "refusal":
			ref, ok := m["refusal"].(string)
			if !ok {
				return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses text content"}
			}
			parts = append(parts, ir.TextPart{Text: ref})
		case "input_image":
			url := asString(m["image_url"])
			fileID := asString(m["file_id"])
			if url != "" {
				detail := asString(m["detail"])
				if detail != "auto" && detail != "low" && detail != "high" {
					detail = ""
				}
				if match := dataURLRe.FindStringSubmatch(url); len(match) == 3 {
					parts = append(parts, ir.ImagePart{
						Source: ir.ImageSource{Type: ir.ImageSourceBase64, MediaType: match[1], Data: match[2]},
					})
				} else {
					parts = append(parts, ir.ImagePart{
						Source: ir.ImageSource{Type: ir.ImageSourceURL, URL: url, Detail: detail},
					})
				}
			} else if fileID != "" {
				parts = append(parts, ir.FilePart{Source: ir.FileSource{Type: ir.FileSourceFileID, FileID: fileID}})
			} else {
				return nil, &wire.ErrPayloadUnsupported{Reason: "Responses input_image has no usable source"}
			}
		case "input_file":
			fileID := asString(m["file_id"])
			fileURL := asString(m["file_url"])
			fileData := asString(m["file_data"])
			switch {
			case fileID != "":
				parts = append(parts, ir.FilePart{Source: ir.FileSource{Type: ir.FileSourceFileID, FileID: fileID}})
			case fileURL != "":
				parts = append(parts, ir.FilePart{Source: ir.FileSource{Type: ir.FileSourceURL, URL: fileURL}})
			case fileData != "":
				match := dataURLRe.FindStringSubmatch(fileData)
				if len(match) != 3 {
					return nil, &wire.ErrPayloadUnsupported{Reason: "Unsupported Responses input_file data encoding"}
				}
				parts = append(parts, ir.FilePart{
					Source: ir.FileSource{
						Type:      ir.FileSourceBase64,
						MediaType: match[1],
						Data:      match[2],
						Name:      asString(m["filename"]),
					},
				})
			default:
				return nil, &wire.ErrPayloadUnsupported{Reason: "Responses input_file has no usable source"}
			}
		default:
			if losses != nil {
				feat := typ
				if feat == "" {
					feat = "unknown"
				}
				*losses = append(*losses, ir.DecodeLoss{
					Path:    fmt.Sprintf("%s[%d]", path, i),
					Feature: feat,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonContentBlockDropped,
				})
			}
		}
	}
	return parts, nil
}

// DecodeRequest parses an OpenAI Responses request payload JSON into RequestIR.
func DecodeRequest(raw []byte, opts wire.RequestDecodeOptions) (*ir.RequestIR, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("responses decode request: %w", err)
	}
	req := &ir.RequestIR{
		Model:  asString(body["model"]),
		Source: ir.Source{Wire: ir.WireResponses, Issuer: opts.Issuer},
	}
	if inst := asString(body["instructions"]); inst != "" {
		req.Instructions = append(req.Instructions, ir.Instruction{
			Role:  "system",
			Parts: []ir.TextPart{{Text: inst}},
		})
	}

	var losses []ir.DecodeLoss
	var liftedTools []map[string]any
	var configUpdateEffort string
	isLite := false

	// Decode input (string or item array)
	if inpStr, ok := body["input"].(string); ok {
		req.Turns = append(req.Turns, ir.Turn{
			Role:   ir.RoleUser,
			Parts:  []ir.Part{ir.TextPart{Text: inpStr}},
			Source: &ir.Source{Wire: ir.WireResponses},
		})
	} else if items := asSlice(body["input"]); items != nil {
		for _, rawItem := range items {
			if m := asMap(rawItem); m != nil && asString(m["type"]) == "additional_tools" {
				isLite = true
				break
			}
		}
		for i, rawItem := range items {
			item := asMap(rawItem)
			if item == nil {
				continue
			}
			typ := asString(item["type"])
			role := asString(item["role"])
			path := fmt.Sprintf("input[%d]", i)

			switch {
			case typ == "" || typ == "message":
				parts, err := decodeResponsesContent(item["content"], path+".content", &losses)
				if err != nil {
					return nil, err
				}
				if role == "system" || role == "developer" {
					if len(req.Turns) == 0 {
						var textParts []ir.TextPart
						for _, p := range parts {
							if tp, ok := p.(ir.TextPart); ok {
								textParts = append(textParts, tp)
							}
						}
						req.Instructions = append(req.Instructions, ir.Instruction{Role: role, Parts: textParts})
					} else {
						losses = append(losses, ir.DecodeLoss{
							Path:    path,
							Feature: "instruction",
							Action:  ir.LossTransform,
							Reason:  ir.ReasonInstructionInlined,
						})
						req.Turns = append(req.Turns, ir.Turn{Role: ir.RoleUser, Parts: parts, Source: &ir.Source{Wire: ir.WireResponses}})
					}
				} else if role == "assistant" {
					appendOrMergeAssistantTurn(&req.Turns, parts)
				} else {
					req.Turns = append(req.Turns, ir.Turn{Role: ir.RoleUser, Parts: parts, Source: &ir.Source{Wire: ir.WireResponses}})
				}

			case typ == "reasoning":
				text := GetReasoningText(item)
				var sealed *ir.SealedReasoning
				if enc := asString(item["encrypted_content"]); enc != "" {
					b, _ := json.Marshal(item)
					sealed = ir.WithSealedIssuer(opts.Provenance, &ir.SealedReasoning{
						By:      ir.WireResponses,
						Issuer:  opts.Issuer,
						Payload: b,
					})
				}
				srcIssuer := opts.Issuer
				if srcIssuer == "" && sealed != nil {
					srcIssuer = sealed.Issuer
				}
				appendOrMergeAssistantTurn(&req.Turns, []ir.Part{ir.ThinkingPart{
					Text:   text,
					ID:     asString(item["id"]),
					Sealed: sealed,
					Source: ir.Source{Wire: ir.WireResponses, Issuer: srcIssuer},
				}})

			case typ == "function_call":
				callID := asString(item["call_id"])
				if callID == "" {
					callID = asString(item["id"])
				}
				ns := asString(item["namespace"])
				if isLite && ns == "functions" {
					ns = ""
				}
				origName := asString(item["name"])
				args := asString(item["arguments"])
				if args == "" {
					args = "{}"
				}
				appendOrMergeAssistantTurn(&req.Turns, []ir.Part{ir.ToolCallPart{
					ID:           callID,
					Name:         flatToolName(ns, origName),
					Arguments:    args,
					Namespace:    ns,
					OriginalName: origName,
				}})

			case typ == "custom_tool_call":
				callID := asString(item["call_id"])
				if callID == "" {
					callID = asString(item["id"])
				}
				ns := asString(item["namespace"])
				if isLite && ns == "functions" {
					ns = ""
				}
				origName := asString(item["name"])
				appendOrMergeAssistantTurn(&req.Turns, []ir.Part{ir.ToolCallPart{
					ID:            callID,
					Name:          flatToolName(ns, origName),
					Arguments:     customToolArgsFromInput(asString(item["input"])),
					Namespace:     ns,
					OriginalName:  origName,
					ResponsesType: ir.ResponsesToolCustom,
				}})

			case typ == "function_call_output" || typ == "custom_tool_call_output":
				callID := asString(item["call_id"])
				parts, err := decodeResponsesContent(item["output"], path+".output", &losses)
				if err != nil {
					return nil, err
				}
				var trContent []ir.ToolResultContent
				for _, p := range parts {
					if trc, ok := p.(ir.ToolResultContent); ok {
						trContent = append(trContent, trc)
					}
				}
				req.Turns = append(req.Turns, ir.Turn{
					Role:   ir.RoleTool,
					Parts:  []ir.Part{ir.ToolResultPart{CallID: callID, Content: trContent}},
					Source: &ir.Source{Wire: ir.WireResponses},
				})

			case typ == "additional_tools":
				for _, rawTool := range asSlice(item["tools"]) {
					tm := asMap(rawTool)
					if tm == nil {
						continue
					}
					if asString(tm["type"]) == "namespace" && asString(tm["name"]) == "functions" {
						for _, nested := range asSlice(tm["tools"]) {
							if nm := asMap(nested); nm != nil {
								liftedTools = append(liftedTools, nm)
							}
						}
					} else {
						liftedTools = append(liftedTools, tm)
					}
				}

			case typ == "tool_search_call":
				callID := asString(item["call_id"])
				if callID == "" {
					return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses tool_search_call"}
				}
				args := "{}"
				if s, ok := item["arguments"].(string); ok {
					if s != "" {
						args = s
					}
				} else if item["arguments"] != nil {
					if b, err := json.Marshal(item["arguments"]); err == nil {
						args = string(b)
					}
				}
				appendOrMergeAssistantTurn(&req.Turns, []ir.Part{ir.ToolCallPart{
					ID:            callID,
					Name:          "tool_search",
					Arguments:     args,
					OriginalName:  "tool_search",
					ResponsesType: ir.ResponsesToolToolSearch,
				}})

			case typ == "tool_search_output":
				callID := asString(item["call_id"])
				var found []map[string]any
				var foundNames []string
				for _, rawTool := range asSlice(item["tools"]) {
					tm := asMap(rawTool)
					if tm == nil {
						continue
					}
					found = append(found, tm)
					name := asString(tm["name"])
					if name == "" {
						continue
					}
					if asString(tm["type"]) == "namespace" {
						for _, nested := range asSlice(tm["tools"]) {
							if nm := asMap(nested); nm != nil {
								if nn := asString(nm["name"]); nn != "" {
									foundNames = append(foundNames, flatToolName(name, nn))
								}
							}
						}
					} else {
						foundNames = append(foundNames, name)
					}
				}
				liftedTools = append(liftedTools, found...)
				if callID != "" {
					summary := "No tools matched the search."
					if len(foundNames) > 0 {
						summary = "These tools are now available to call: " + strings.Join(foundNames, ", ")
					}
					req.Turns = append(req.Turns, ir.Turn{
						Role: ir.RoleTool,
						Parts: []ir.Part{ir.ToolResultPart{
							CallID:  callID,
							Content: []ir.ToolResultContent{ir.TextPart{Text: summary}},
						}},
						Source: &ir.Source{Wire: ir.WireResponses},
					})
				}

			case typ == "configuration_update":
				if rObj := asMap(item["reasoning"]); rObj != nil {
					if eff := asString(rObj["effort"]); eff != "" {
						configUpdateEffort = eff
					}
				}

			case typ == "agent_message":
				parts, err := decodeResponsesContent(item["content"], path+".content", &losses)
				if err != nil {
					return nil, err
				}
				if len(parts) > 0 {
					req.Turns = append(req.Turns, ir.Turn{
						Role:   ir.RoleUser,
						Parts:  parts,
						Source: &ir.Source{Wire: ir.WireResponses},
					})
				}

			case typ == "image_generation_call":
				if img, ok := imagePartFromGenerationCall(item); ok {
					appendOrMergeAssistantTurn(&req.Turns, []ir.Part{img})
				}

			case typ == "web_search_call":
				id := asString(item["id"])
				if id == "" {
					id = asString(item["call_id"])
				}
				if id != "" {
					actJSON, _ := json.Marshal(item["action"])
					if len(actJSON) == 0 || string(actJSON) == "null" {
						actJSON = []byte("{}")
					}
					var parts []ir.Part
					parts = append(parts, ir.ServerToolUsePart{ID: id, Name: "web_search", Input: string(actJSON)})
					if act := asMap(item["action"]); act != nil {
						var results []ir.WebSearchResult
						for _, rawSrc := range asSlice(act["sources"]) {
							sm := asMap(rawSrc)
							if sm == nil {
								continue
							}
							if u := asString(sm["url"]); u != "" {
								results = append(results, ir.WebSearchResult{URL: u, Title: asString(sm["title"])})
							}
						}
						if len(results) > 0 {
							parts = append(parts, ir.WebSearchResultPart{ToolUseID: id, Results: results})
						}
					}
					appendOrMergeAssistantTurn(&req.Turns, parts)
				}

			case typ == "compaction_trigger":
				return nil, &wire.ErrPayloadUnsupported{Reason: "Unsupported Responses input item: compaction_trigger"}

			case typ == "compaction" || typ == "compaction_summary":
				losses = append(losses, ir.DecodeLoss{
					Path:    path,
					Feature: typ,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonCompactionDropped,
				})

			default:
				losses = append(losses, ir.DecodeLoss{
					Path:    path,
					Feature: typ,
					Action:  ir.LossDrop,
					Reason:  ir.ReasonInputItemDropped,
				})
			}
		}
	}

	// Decode tools & web_search
	gen := &ir.GenerationOptions{
		MaxOutputTokens:    asIntPtr(body["max_output_tokens"]),
		Temperature:        asFloatPtr(body["temperature"]),
		TopP:               asFloatPtr(body["top_p"]),
		MaxToolCalls:       asIntPtr(body["max_tool_calls"]),
		ParallelToolCalls:  asBoolPtr(body["parallel_tool_calls"]),
		Store:              asBoolPtr(body["store"]),
		Background:         asBoolPtr(body["background"]),
		PreviousResponseID: asString(body["previous_response_id"]),
		Truncation:         asString(body["truncation"]),
		User:               asString(body["user"]),
		PromptCacheKey:     asString(body["prompt_cache_key"]),
		ServiceTier:        ir.ReadOpenAIServiceTier(asString(body["service_tier"])),
	}
	if md := asMap(body["metadata"]); md != nil {
		gen.Metadata = md
	}

	usedTools := make(map[string]struct{})
	addTool := func(tm map[string]any, ns string, lifted bool) error {
		orig := asString(tm["name"])
		if orig == "" && asString(tm["type"]) == "tool_search" {
			orig = "tool_search"
		}
		if orig == "" {
			return &wire.ErrPayloadUnsupported{Reason: "Responses function tool has no name"}
		}
		flat := flatToolName(ns, orig)
		if _, dup := usedTools[flat]; dup {
			if lifted {
				return nil
			}
			return &wire.ErrPayloadUnsupported{Reason: fmt.Sprintf("Responses tool name collision: %s", flat)}
		}
		usedTools[flat] = struct{}{}
		t := ir.Tool{
			Name:         flat,
			Description:  asString(tm["description"]),
			Parameters:   asMap(tm["parameters"]),
			Strict:       asBoolPtr(tm["strict"]),
			Namespace:    ns,
			OriginalName: orig,
		}
		switch asString(tm["type"]) {
		case "custom":
			t.Description = customToolDescription(tm)
			t.Parameters = customToolParameters()
			t.ResponsesType = ir.ResponsesToolCustom
		case "tool_search":
			if t.Parameters == nil {
				t.Parameters = map[string]any{"type": "object"}
			}
			t.ResponsesType = ir.ResponsesToolToolSearch
		}
		req.Tools = append(req.Tools, t)
		return nil
	}

	type rawToolEntry struct {
		raw    any
		lifted bool
	}
	var allRawTools []rawToolEntry
	for _, rt := range asSlice(body["tools"]) {
		allRawTools = append(allRawTools, rawToolEntry{raw: rt, lifted: false})
	}
	for _, lt := range liftedTools {
		allRawTools = append(allRawTools, rawToolEntry{raw: lt, lifted: true})
	}

	for i, entry := range allRawTools {
		tm := asMap(entry.raw)
		if tm == nil {
			return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses tool"}
		}
		typ := asString(tm["type"])
		switch {
		case typ == "function" || typ == "custom":
			if err := addTool(tm, "", entry.lifted); err != nil {
				return nil, err
			}
		case typ == "tool_search" && asString(tm["execution"]) == "client":
			if err := addTool(tm, "", entry.lifted); err != nil {
				return nil, err
			}
		case typ == "namespace":
			ns := asString(tm["name"])
			nested := asSlice(tm["tools"])
			if ns == "" || nested == nil {
				return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses namespace tool"}
			}
			for j, rawNested := range nested {
				nm := asMap(rawNested)
				if nm == nil {
					return nil, &wire.ErrPayloadUnsupported{Reason: "Malformed Responses namespace member"}
				}
				ntyp := asString(nm["type"])
				if ntyp == "function" || ntyp == "custom" {
					if err := addTool(nm, ns, entry.lifted); err != nil {
						return nil, err
					}
				} else {
					losses = append(losses, ir.DecodeLoss{
						Path:    fmt.Sprintf("tools[%d].tools[%d]", i, j),
						Feature: ntyp + "_tool",
						Action:  ir.LossDrop,
						Reason:  ir.ReasonHostedToolDropped,
					})
				}
			}
		case strings.HasPrefix(typ, "web_search"):
			gen.WebSearch = true
			wsOpts := &ir.WebSearchOptions{WireType: typ, MaxUses: asIntPtr(tm["max_uses"])}
			for _, d := range asSlice(tm["allowed_domains"]) {
				if ds := asString(d); ds != "" {
					wsOpts.AllowedDomains = append(wsOpts.AllowedDomains, ds)
				}
			}
			gen.WebSearchOptions = wsOpts
		default:
			losses = append(losses, ir.DecodeLoss{
				Path:    fmt.Sprintf("tools[%d]", i),
				Feature: typ + "_tool",
				Action:  ir.LossDrop,
				Reason:  ir.ReasonHostedToolDropped,
			})
		}
	}

	// Decode tool_choice
	if tcRaw, hasTC := body["tool_choice"]; hasTC && tcRaw != nil {
		if s, ok := tcRaw.(string); ok {
			switch s {
			case "auto":
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAuto}
			case "none":
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceNone}
			case "required":
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceRequired}
			default:
				return nil, &wire.ErrPayloadUnsupported{Reason: fmt.Sprintf("Unsupported Responses tool_choice: %s", s)}
			}
		} else if tcm := asMap(tcRaw); tcm != nil {
			typ := asString(tcm["type"])
			switch typ {
			case "tool_search":
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceTool, Name: "tool_search"}
			case "function", "custom":
				name := asString(tcm["name"])
				if name == "" {
					return nil, &wire.ErrPayloadUnsupported{Reason: "Responses function tool_choice has no name"}
				}
				ns := asString(tcm["namespace"])
				if isLite && ns == "functions" {
					ns = ""
				}
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceTool, Name: flatToolName(ns, name)}
			case "allowed_tools":
				mode := asString(tcm["mode"])
				if mode != "auto" && mode != "required" {
					return nil, &wire.ErrPayloadUnsupported{Reason: "Invalid Responses allowed_tools mode"}
				}
				var names []string
				for _, entry := range asSlice(tcm["tools"]) {
					em := asMap(entry)
					if em == nil {
						continue
					}
					et := asString(em["type"])
					if et == "tool_search" {
						names = append(names, "tool_search")
						continue
					}
					if n := asString(em["name"]); n != "" {
						ns := asString(em["namespace"])
						if isLite && ns == "functions" {
							ns = ""
						}
						names = append(names, flatToolName(ns, n))
					}
				}
				req.ToolChoice = &ir.ToolChoice{Type: ir.ToolChoiceAllowed, Mode: mode, Names: names}
			default:
				return nil, &wire.ErrPayloadUnsupported{Reason: fmt.Sprintf("Unsupported Responses tool_choice: %s", typ)}
			}
		}
	}

	// Text format & reasoning options
	if textObj := asMap(body["text"]); textObj != nil {
		if fmtObj := asMap(textObj["format"]); fmtObj != nil {
			switch asString(fmtObj["type"]) {
			case "text":
				gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatText}
			case "json_object":
				gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatJSONObject}
			case "json_schema":
				schemaCopy := make(map[string]any, len(fmtObj))
				for k, v := range fmtObj {
					if k != "type" {
						schemaCopy[k] = v
					}
				}
				gen.TextFormat = &ir.TextFormat{Type: ir.TextFormatJSONSchema, JSONSchema: schemaCopy}
			}
		}
	}
	if rObj := asMap(body["reasoning"]); rObj != nil {
		effort := asString(rObj["effort"])
		summary := asString(rObj["summary"])
		if configUpdateEffort != "" {
			effort = configUpdateEffort
		}
		if effort != "" || summary != "" {
			gen.Reasoning = &ir.ReasoningOptions{Effort: effort, Summary: summary}
		}
	} else if configUpdateEffort != "" {
		gen.Reasoning = &ir.ReasoningOptions{Effort: configUpdateEffort}
	}

	if len(losses) > 0 {
		req.DecodeLosses = losses
	}
	req.Generation = gen
	return req, nil
}

func appendOrMergeAssistantTurn(turns *[]ir.Turn, parts []ir.Part) {
	if len(parts) == 0 {
		return
	}
	if len(*turns) > 0 && (*turns)[len(*turns)-1].Role == ir.RoleAssistant {
		(*turns)[len(*turns)-1].Parts = append((*turns)[len(*turns)-1].Parts, parts...)
		return
	}
	*turns = append(*turns, ir.Turn{
		Role:   ir.RoleAssistant,
		Parts:  parts,
		Source: &ir.Source{Wire: ir.WireResponses},
	})
}

func encodeResponsesContent(parts []ir.Part, textType string) []map[string]any {
	var out []map[string]any
	for _, p := range parts {
		switch part := p.(type) {
		case ir.TextPart:
			out = append(out, map[string]any{"type": textType, "text": part.Text})
		case ir.ImagePart:
			if part.Source.Type == ir.ImageSourceURL {
				m := map[string]any{"type": "input_image", "image_url": part.Source.URL}
				if part.Source.Detail != "" {
					m["detail"] = part.Source.Detail
				}
				out = append(out, m)
			} else {
				out = append(out, map[string]any{
					"type":      "input_image",
					"image_url": fmt.Sprintf("data:%s;base64,%s", part.Source.MediaType, part.Source.Data),
				})
			}
		case ir.FilePart:
			switch part.Source.Type {
			case ir.FileSourceFileID:
				out = append(out, map[string]any{"type": "input_file", "file_id": part.Source.FileID})
			case ir.FileSourceURL:
				out = append(out, map[string]any{"type": "input_file", "file_url": part.Source.URL})
			default:
				m := map[string]any{
					"type":      "input_file",
					"file_data": fmt.Sprintf("data:%s;base64,%s", part.Source.MediaType, part.Source.Data),
				}
				if part.Source.Name != "" {
					m["filename"] = part.Source.Name
				}
				out = append(out, m)
			}
		}
	}
	return out
}

func splitToolResultTurns(turns []ir.Turn) []ir.Turn {
	var out []ir.Turn
	for _, turn := range turns {
		if turn.Role != ir.RoleUser {
			out = append(out, turn)
			continue
		}
		hasTR := false
		for _, p := range turn.Parts {
			if _, ok := p.(ir.ToolResultPart); ok {
				hasTR = true
				break
			}
		}
		if !hasTR {
			out = append(out, turn)
			continue
		}
		var buf []ir.Part
		for _, p := range turn.Parts {
			if _, ok := p.(ir.ToolResultPart); !ok {
				buf = append(buf, p)
				continue
			}
			if len(buf) > 0 {
				cp := turn
				cp.Parts = buf
				out = append(out, cp)
				buf = nil
			}
			cp := turn
			cp.Role = ir.RoleTool
			cp.Parts = []ir.Part{p}
			out = append(out, cp)
		}
		if len(buf) > 0 {
			cp := turn
			cp.Parts = buf
			out = append(out, cp)
		}
	}
	return out
}

// EncodeRequest encodes RequestIR into an OpenAI Responses request JSON payload.
func EncodeRequest(req *ir.RequestIR, opts wire.RequestEncodeOptions) ([]byte, error) {
	items := make([]map[string]any, 0, len(req.Turns))

	customCallIDs := make(map[string]bool)
	for _, turn := range req.Turns {
		if turn.Role != ir.RoleAssistant {
			continue
		}
		for _, p := range turn.Parts {
			if tc, ok := p.(ir.ToolCallPart); ok {
				if restoreToolMeta(tc, req).ResponsesType == ir.ResponsesToolCustom {
					customCallIDs[tc.ID] = true
				}
			}
		}
	}

	for _, turn := range splitToolResultTurns(req.Turns) {
		if turn.Role == ir.RoleTool {
			for _, p := range turn.Parts {
				tr, ok := p.(ir.ToolResultPart)
				if !ok {
					continue
				}
				contentParts := make([]ir.Part, 0, len(tr.Content))
				for _, c := range tr.Content {
					contentParts = append(contentParts, c)
				}
				encoded := encodeResponsesContent(contentParts, "input_text")
				var output any = encoded
				if len(encoded) == 1 && encoded[0]["type"] == "input_text" {
					output = encoded[0]["text"]
				}
				outType := "function_call_output"
				if customCallIDs[tr.CallID] {
					outType = "custom_tool_call_output"
				}
				items = append(items, map[string]any{
					"type":    outType,
					"call_id": tr.CallID,
					"output":  output,
				})
			}
			continue
		}

		replayImages := turn.Role == ir.RoleAssistant && turn.Source != nil && turn.Source.Wire == ir.WireResponses
		textType := "input_text"
		if turn.Role == ir.RoleAssistant {
			textType = "output_text"
		}

		var contentParts []ir.Part
		for _, p := range turn.Parts {
			if img, ok := p.(ir.ImagePart); ok && replayImages && img.ID != "" {
				items = append(items, responsesImageCall(img, img.ID))
				continue
			}
			if turn.Role == ir.RoleAssistant {
				if tp, ok := p.(ir.ThinkingPart); ok {
					if opts.ReplayReasoningText {
						if tp.Text != "" {
							items = append(items, map[string]any{
								"type":    "reasoning",
								"summary": []any{},
								"content": []map[string]any{{"type": "reasoning_text", "text": tp.Text}},
							})
						}
						continue
					}
					if tp.Sealed != nil && tp.Sealed.By == ir.WireResponses && tp.Source.Wire == ir.WireResponses && ir.SealedReplayable(tp.Sealed, ir.WireResponses, opts.Issuer) {
						var sealedMap map[string]any
						if json.Unmarshal(tp.Sealed.Payload, &sealedMap) == nil && sealedMap["type"] == "reasoning" && asString(sealedMap["encrypted_content"]) != "" {
							items = append(items, sealedMap)
							continue
						}
					}
					if tp.Source.Wire == ir.WireResponses && tp.Text != "" {
						items = append(items, map[string]any{
							"type":    "reasoning",
							"summary": []map[string]any{{"type": "summary_text", "text": tp.Text}},
						})
					}
					continue
				}
			}
			contentParts = append(contentParts, p)
		}

		encodedContent := encodeResponsesContent(contentParts, textType)
		if len(encodedContent) > 0 {
			items = append(items, map[string]any{"role": string(turn.Role), "content": encodedContent})
		} else if turn.Role == ir.RoleUser {
			items = append(items, map[string]any{"role": "user", "content": ""})
		}

		for _, p := range turn.Parts {
			tc, ok := p.(ir.ToolCallPart)
			if !ok {
				continue
			}
			tc = restoreToolMeta(tc, req)
			name := tc.OriginalName
			if name == "" {
				name = tc.Name
			}
			var item map[string]any
			if tc.ResponsesType == ir.ResponsesToolCustom {
				item = map[string]any{
					"type":    "custom_tool_call",
					"call_id": tc.ID,
					"name":    name,
					"input":   customToolInputFromArgs(tc.Arguments),
				}
			} else {
				item = map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      name,
					"arguments": tc.Arguments,
				}
			}
			if tc.Namespace != "" {
				item["namespace"] = tc.Namespace
			}
			items = append(items, item)
		}
	}

	payload := map[string]any{
		"model": req.Model,
		"input": items,
	}
	if opts.Stream != nil {
		payload["stream"] = *opts.Stream
	}
	if len(req.Instructions) > 0 {
		var texts []string
		for _, inst := range req.Instructions {
			for _, p := range inst.Parts {
				texts = append(texts, p.Text)
			}
		}
		payload["instructions"] = strings.Join(texts, "\n\n")
	}

	gen := req.Generation
	var encodedTools []map[string]any
	if gen != nil && gen.WebSearch {
		wt := "web_search"
		if gen.WebSearchOptions != nil && responsesSearchToolRe.MatchString(gen.WebSearchOptions.WireType) {
			wt = gen.WebSearchOptions.WireType
		}
		wsTool := map[string]any{"type": wt}
		if gen.WebSearchOptions != nil {
			if gen.WebSearchOptions.MaxUses != nil {
				wsTool["max_uses"] = *gen.WebSearchOptions.MaxUses
			}
			if len(gen.WebSearchOptions.AllowedDomains) > 0 {
				wsTool["allowed_domains"] = gen.WebSearchOptions.AllowedDomains
			}
		}
		encodedTools = append(encodedTools, wsTool)
	}

	nsBuckets := make(map[string][]map[string]any)
	var nsOrder []string
	for _, t := range req.Tools {
		name := t.OriginalName
		if name == "" {
			name = t.Name
		}
		var tm map[string]any
		if t.ResponsesType == ir.ResponsesToolCustom {
			tm = map[string]any{
				"type": "custom",
				"name": name,
			}
			if t.Description != "" {
				tm["description"] = t.Description
			}
		} else {
			tm = map[string]any{
				"type": "function",
				"name": name,
			}
			if t.Description != "" {
				tm["description"] = t.Description
			}
			if t.Parameters != nil {
				tm["parameters"] = t.Parameters
			}
			if t.Strict != nil {
				tm["strict"] = *t.Strict
			}
		}
		if t.Namespace != "" {
			if _, ok := nsBuckets[t.Namespace]; !ok {
				nsOrder = append(nsOrder, t.Namespace)
			}
			nsBuckets[t.Namespace] = append(nsBuckets[t.Namespace], tm)
		} else {
			encodedTools = append(encodedTools, tm)
		}
	}
	for _, ns := range nsOrder {
		encodedTools = append(encodedTools, map[string]any{
			"type":  "namespace",
			"name":  ns,
			"tools": nsBuckets[ns],
		})
	}
	if len(encodedTools) > 0 {
		payload["tools"] = encodedTools
	}

	if req.ToolChoice != nil {
		switch req.ToolChoice.Type {
		case ir.ToolChoiceAuto, ir.ToolChoiceNone, ir.ToolChoiceRequired:
			payload["tool_choice"] = string(req.ToolChoice.Type)
		case ir.ToolChoiceTool:
			tc := map[string]any{"type": "function", "name": req.ToolChoice.Name}
			for _, t := range req.Tools {
				if t.Name == req.ToolChoice.Name {
					if t.ResponsesType == ir.ResponsesToolCustom {
						tc["type"] = "custom"
					}
					if t.OriginalName != "" {
						tc["name"] = t.OriginalName
					}
					if t.Namespace != "" {
						tc["namespace"] = t.Namespace
					}
					break
				}
			}
			payload["tool_choice"] = tc
		case ir.ToolChoiceAllowed:
			allowed := make([]map[string]any, 0, len(req.ToolChoice.Names))
			for _, n := range req.ToolChoice.Names {
				entry := map[string]any{"type": "function", "name": n}
				for _, t := range req.Tools {
					if t.Name == n {
						if t.ResponsesType == ir.ResponsesToolCustom {
							entry["type"] = "custom"
						}
						if t.OriginalName != "" {
							entry["name"] = t.OriginalName
						}
						if t.Namespace != "" {
							entry["namespace"] = t.Namespace
						}
						break
					}
				}
				allowed = append(allowed, entry)
			}
			if req.ToolChoice.Mode == "required" && len(allowed) == 0 {
				return nil, &wire.ErrPayloadUnsupported{Reason: string(ir.ReasonEmptyRequiredTools)}
			}
			payload["tool_choice"] = map[string]any{
				"type":  "allowed_tools",
				"mode":  req.ToolChoice.Mode,
				"tools": allowed,
			}
		}
	}

	if gen != nil {
		if tier := ir.ReadOpenAIServiceTier(gen.ServiceTier); tier != "" {
			payload["service_tier"] = tier
		}
		if gen.MaxOutputTokens != nil {
			payload["max_output_tokens"] = *gen.MaxOutputTokens
		}
		if gen.Temperature != nil {
			payload["temperature"] = *gen.Temperature
		}
		if gen.TopP != nil {
			payload["top_p"] = *gen.TopP
		}
		if gen.MaxToolCalls != nil {
			payload["max_tool_calls"] = *gen.MaxToolCalls
		}
		if gen.ParallelToolCalls != nil {
			payload["parallel_tool_calls"] = *gen.ParallelToolCalls
		}
		if gen.Store != nil {
			payload["store"] = *gen.Store
		}
		if gen.Background != nil {
			payload["background"] = *gen.Background
		}
		if gen.PreviousResponseID != "" {
			payload["previous_response_id"] = gen.PreviousResponseID
		}
		if gen.Truncation != "" {
			payload["truncation"] = gen.Truncation
		}
		if gen.Metadata != nil {
			payload["metadata"] = gen.Metadata
		}
		if gen.User != "" {
			payload["user"] = gen.User
		}
		if gen.PromptCacheKey != "" {
			payload["prompt_cache_key"] = gen.PromptCacheKey
		}
		if gen.TextFormat != nil {
			switch gen.TextFormat.Type {
			case ir.TextFormatText:
				payload["text"] = map[string]any{"format": map[string]any{"type": "text"}}
			case ir.TextFormatJSONObject:
				payload["text"] = map[string]any{"format": map[string]any{"type": "json_object"}}
			case ir.TextFormatJSONSchema:
				schema := gen.TextFormat.JSONSchema
				if inner, ok := gen.TextFormat.JSONSchema["schema"].(map[string]any); ok {
					schema = inner
				}
				name, _ := gen.TextFormat.JSONSchema["name"].(string)
				if name == "" {
					name = "response"
				}
				fmtObj := map[string]any{
					"type":   "json_schema",
					"name":   name,
					"schema": schema,
				}
				if desc, ok := gen.TextFormat.JSONSchema["description"].(string); ok && desc != "" {
					fmtObj["description"] = desc
				}
				if strict, ok := gen.TextFormat.JSONSchema["strict"].(bool); ok {
					fmtObj["strict"] = strict
				}
				payload["text"] = map[string]any{"format": fmtObj}
			}
		}
		if gen.Reasoning != nil && gen.Reasoning.Effort != "" && gen.Reasoning.Effort != "none" && gen.Reasoning.Effort != "auto" {
			summary := gen.Reasoning.Summary
			if summary == "" {
				summary = "auto"
			}
			payload["reasoning"] = map[string]any{
				"effort":  gen.Reasoning.Effort,
				"summary": summary,
			}
		}
	}
	return json.Marshal(payload)
}

func decodeResponsesUsage(raw map[string]any) *ir.Usage {
	if raw == nil {
		return nil
	}
	u := &ir.Usage{
		Source:       ir.UsageSourceReported,
		InputTokens:  asIntPtr(raw["input_tokens"]),
		OutputTokens: asIntPtr(raw["output_tokens"]),
		TotalTokens:  asIntPtr(raw["total_tokens"]),
	}
	if asString(raw["usage_status"]) == "pending" {
		u.UsagePending = ir.BoolPtr(true)
	}
	if cw := asMap(raw["context_window"]); cw != nil {
		u.ContextWindow = &ir.ContextWindowMetadata{
			UsedTokens:  asIntPtr(cw["used_tokens"]),
			LimitTokens: asIntPtr(cw["max_tokens"]),
		}
	}
	if inDet := asMap(raw["input_tokens_details"]); inDet != nil {
		u.CacheReadTokens = asIntPtr(inDet["cached_tokens"])
		u.CacheWriteTokens = asIntPtr(inDet["cache_creation_input_tokens"])
		if cc := asMap(inDet["cache_creation"]); cc != nil {
			u.CacheWrite1hToken = asIntPtr(cc["ephemeral_1h_input_tokens"])
		}
	}
	if outDet := asMap(raw["output_tokens_details"]); outDet != nil {
		u.ReasoningTokens = asIntPtr(outDet["reasoning_tokens"])
	}
	return u
}

func encodeResponsesUsage(u *ir.Usage) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{}
	if u.InputTokens != nil {
		out["input_tokens"] = *u.InputTokens
	}
	if u.OutputTokens != nil {
		out["output_tokens"] = *u.OutputTokens
	}
	if u.TotalTokens != nil {
		out["total_tokens"] = *u.TotalTokens
	} else if u.InputTokens != nil && u.OutputTokens != nil {
		out["total_tokens"] = *u.InputTokens + *u.OutputTokens
	}
	if u.UsagePending != nil && *u.UsagePending {
		out["usage_status"] = "pending"
	}
	if u.ContextWindow != nil && u.ContextWindow.UsedTokens != nil && u.ContextWindow.LimitTokens != nil {
		out["context_window"] = map[string]any{
			"used_tokens": *u.ContextWindow.UsedTokens,
			"max_tokens":  *u.ContextWindow.LimitTokens,
		}
	}
	if u.CacheReadTokens != nil || u.CacheWriteTokens != nil {
		inDet := map[string]any{}
		if u.CacheReadTokens != nil {
			inDet["cached_tokens"] = *u.CacheReadTokens
		}
		if u.CacheWriteTokens != nil {
			inDet["cache_creation_input_tokens"] = *u.CacheWriteTokens
		}
		if u.CacheWrite1hToken != nil && *u.CacheWrite1hToken > 0 {
			ephem1h := *u.CacheWrite1hToken
			ephem5m := 0
			if u.CacheWriteTokens != nil && *u.CacheWriteTokens > ephem1h {
				ephem5m = *u.CacheWriteTokens - ephem1h
			}
			inDet["cache_creation"] = map[string]any{
				"ephemeral_5m_input_tokens": ephem5m,
				"ephemeral_1h_input_tokens": ephem1h,
			}
		}
		out["input_tokens_details"] = inDet
	}
	if u.ReasoningTokens != nil {
		out["output_tokens_details"] = map[string]any{
			"reasoning_tokens": *u.ReasoningTokens,
		}
	}
	return out
}

func decodeResponsesStop(resp map[string]any) *ir.Stop {
	status := asString(resp["status"])
	if status == "failed" {
		errMap := asMap(resp["error"])
		return &ir.Stop{Reason: ir.StopError, Raw: asString(errMap["type"])}
	}
	if inc := asMap(resp["incomplete_details"]); inc != nil {
		if asString(inc["reason"]) == "max_output_tokens" {
			return &ir.Stop{Reason: ir.StopMaxTokens, Raw: "max_output_tokens"}
		}
	}
	if status == "incomplete" {
		inc := asMap(resp["incomplete_details"])
		return &ir.Stop{Reason: ir.StopIncomplete, Raw: asString(inc["reason"])}
	}
	for _, rawItem := range asSlice(resp["output"]) {
		item := asMap(rawItem)
		if item == nil {
			continue
		}
		for _, c := range asSlice(item["content"]) {
			if cm := asMap(c); cm != nil && asString(cm["type"]) == "refusal" {
				return &ir.Stop{Reason: ir.StopRefusal, Raw: "refusal"}
			}
		}
	}
	for _, rawItem := range asSlice(resp["output"]) {
		if item := asMap(rawItem); item != nil {
			switch asString(item["type"]) {
			case "function_call", "custom_tool_call", "tool_search_call":
				return &ir.Stop{Reason: ir.StopToolCalls}
			}
		}
	}
	return &ir.Stop{Reason: ir.StopComplete, Raw: status}
}

// DecodeResult parses a non-streaming OpenAI Responses JSON object into ResultIR.
func DecodeResult(raw []byte, opts wire.ResultDecodeOptions) (*ir.ResultIR, error) {
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("responses decode result: %w", err)
	}
	return decodeResponsesMap(resp, opts), nil
}

func decodeResponsesMap(resp map[string]any, opts wire.ResultDecodeOptions) *ir.ResultIR {
	model := asString(resp["model"])
	if model == "" {
		model = opts.Model
	}
	src := ir.Source{Wire: ir.WireResponses, Model: model, Issuer: opts.Issuer}
	var parts []ir.Part

	for _, rawItem := range asSlice(resp["output"]) {
		item := asMap(rawItem)
		if item == nil {
			continue
		}
		switch asString(item["type"]) {
		case "reasoning":
			var sealed *ir.SealedReasoning
			if enc := asString(item["encrypted_content"]); enc != "" {
				b, _ := json.Marshal(item)
				sealed = ir.WithSealedIssuer(opts.Provenance, &ir.SealedReasoning{
					By:      ir.WireResponses,
					Issuer:  opts.Issuer,
					Payload: b,
				})
				if opts.Provenance != nil && sealed.Issuer != "" {
					opts.Provenance.RememberSealedOrigin(sealed)
				}
			}
			parts = append(parts, ir.ThinkingPart{
				Text:   GetReasoningText(item),
				ID:     asString(item["id"]),
				Sealed: sealed,
				Source: src,
			})

		case "message":
			for _, rawPart := range asSlice(item["content"]) {
				pm := asMap(rawPart)
				if pm == nil {
					continue
				}
				pt := asString(pm["type"])
				if (pt == "" || pt == "output_text" || pt == "text") && pm["text"] != nil {
					if t, ok := pm["text"].(string); ok {
						parts = append(parts, ir.TextPart{Text: t})
					}
				} else if pt == "refusal" {
					if r, ok := pm["refusal"].(string); ok {
						parts = append(parts, ir.TextPart{Text: r})
					}
				}
			}

		case "image_generation_call":
			if img, ok := imagePartFromGenerationCall(item); ok {
				parts = append(parts, img)
			}

		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			name := asString(item["name"])
			if callID != "" && name != "" {
				ns := asString(item["namespace"])
				args := asString(item["arguments"])
				if args == "" {
					args = "{}"
				}
				parts = append(parts, ir.ToolCallPart{
					ID:           callID,
					Name:         flatToolName(ns, name),
					Arguments:    args,
					Namespace:    ns,
					OriginalName: name,
				})
			}

		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			name := asString(item["name"])
			if callID != "" && name != "" {
				ns := asString(item["namespace"])
				parts = append(parts, ir.ToolCallPart{
					ID:            callID,
					Name:          flatToolName(ns, name),
					Arguments:     customToolArgsFromInput(asString(item["input"])),
					Namespace:     ns,
					OriginalName:  name,
					ResponsesType: ir.ResponsesToolCustom,
				})
			}

		case "web_search_call":
			id := asString(item["id"])
			if id == "" {
				id = asString(item["call_id"])
			}
			if id != "" {
				actJSON, _ := json.Marshal(item["action"])
				if len(actJSON) == 0 || string(actJSON) == "null" {
					actJSON = []byte("{}")
				}
				parts = append(parts, ir.ServerToolUsePart{ID: id, Name: "web_search", Input: string(actJSON)})
				if act := asMap(item["action"]); act != nil {
					var results []ir.WebSearchResult
					for _, rawSrc := range asSlice(act["sources"]) {
						if sm := asMap(rawSrc); sm != nil {
							if u := asString(sm["url"]); u != "" {
								results = append(results, ir.WebSearchResult{URL: u, Title: asString(sm["title"])})
							}
						}
					}
					if len(results) > 0 {
						parts = append(parts, ir.WebSearchResultPart{ToolUseID: id, Results: results})
					}
				}
			}
		}
	}

	status := ir.StatusCompleted
	switch asString(resp["status"]) {
	case "incomplete":
		status = ir.StatusIncomplete
	case "failed":
		status = ir.StatusFailed
	}

	var createdAt int64
	if f, ok := resp["created_at"].(float64); ok {
		createdAt = int64(f)
	}

	return &ir.ResultIR{
		ID:        asString(resp["id"]),
		Model:     model,
		Source:    src,
		Parts:     parts,
		Stop:      decodeResponsesStop(resp),
		Usage:     decodeResponsesUsage(asMap(resp["usage"])),
		Status:    status,
		CreatedAt: createdAt,
	}
}

func restoreToolMeta(tc ir.ToolCallPart, req *ir.RequestIR) ir.ToolCallPart {
	if req == nil {
		return tc
	}
	for _, t := range req.Tools {
		if t.Name == tc.Name {
			if tc.Namespace == "" && t.Namespace != "" {
				tc.Namespace = t.Namespace
			}
			if tc.OriginalName == "" && t.OriginalName != "" {
				tc.OriginalName = t.OriginalName
			}
			if tc.ResponsesType == "" && t.ResponsesType != "" {
				tc.ResponsesType = t.ResponsesType
			}
			break
		}
	}
	return tc
}

func encodeWebSearchCallItem(stu ir.ServerToolUsePart, results []ir.WebSearchResult) map[string]any {
	action := map[string]any{"type": "search"}
	if stu.Input != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(stu.Input), &parsed) == nil && parsed != nil {
			for k, v := range parsed {
				action[k] = v
			}
		}
	}
	if len(results) > 0 {
		sources := make([]map[string]any, 0, len(results))
		for _, r := range results {
			entry := map[string]any{"type": "url", "url": r.URL}
			if r.Title != "" {
				entry["title"] = r.Title
			}
			sources = append(sources, entry)
		}
		action["sources"] = sources
	}
	return map[string]any{
		"type":   "web_search_call",
		"id":     stu.ID,
		"status": "completed",
		"action": action,
	}
}

// EncodeResult encodes ResultIR into an OpenAI Responses JSON payload.
func EncodeResult(res *ir.ResultIR, opts wire.ResultEncodeOptions) ([]byte, error) {
	respID := res.ID
	if respID == "" {
		respID = NewResponseID()
	}
	wsResultsByID := make(map[string][]ir.WebSearchResult)
	for _, p := range res.Parts {
		if wsr, ok := p.(ir.WebSearchResultPart); ok {
			wsResultsByID[wsr.ToolUseID] = append(wsResultsByID[wsr.ToolUseID], wsr.Results...)
		}
	}

	var output []map[string]any
	var textParts []map[string]any
	var allText strings.Builder
	flushMessage := func() {
		if len(textParts) == 0 {
			return
		}
		output = append(output, map[string]any{
			"type":    "message",
			"id":      fmt.Sprintf("msg_%s_%d", respID, len(output)),
			"role":    "assistant",
			"content": textParts,
		})
		textParts = nil
	}

	for i, p := range res.Parts {
		switch part := p.(type) {
		case ir.TextPart:
			allText.WriteString(part.Text)
			textParts = append(textParts, map[string]any{
				"type": "output_text",
				"text": part.Text,
			})

		case ir.ThinkingPart:
			flushMessage()
			if part.Sealed != nil && part.Sealed.By == ir.WireResponses && part.Source.Wire == ir.WireResponses {
				var sm map[string]any
				if json.Unmarshal(part.Sealed.Payload, &sm) == nil && sm["type"] == "reasoning" && asString(sm["encrypted_content"]) != "" {
					if asString(sm["id"]) == "" {
						id := part.ID
						if id == "" {
							id = fmt.Sprintf("rs_%s_%d", respID, i)
						}
						sm["id"] = id
					}
					output = append(output, sm)
					continue
				}
			}
			if part.Sealed != nil && part.Text == "" && part.Signature == "" {
				continue
			}
			id := part.ID
			if id == "" {
				id = fmt.Sprintf("rs_%s_%d", respID, i)
			}
			summary := []map[string]any{}
			if part.Text != "" {
				summary = append(summary, map[string]any{"type": "summary_text", "text": part.Text})
			}
			output = append(output, map[string]any{
				"type":    "reasoning",
				"id":      id,
				"summary": summary,
			})

		case ir.ToolCallPart:
			flushMessage()
			tc := restoreToolMeta(part, opts.Request)
			name := tc.OriginalName
			if name == "" {
				name = tc.Name
			}
			if tc.ResponsesType == ir.ResponsesToolCustom {
				item := map[string]any{
					"type":    "custom_tool_call",
					"id":      fmt.Sprintf("ctc_%s_%d", respID, i),
					"call_id": tc.ID,
					"name":    name,
					"input":   customToolInputFromArgs(tc.Arguments),
				}
				if tc.Namespace != "" {
					item["namespace"] = tc.Namespace
				}
				output = append(output, item)
			} else {
				item := map[string]any{
					"type":      "function_call",
					"id":        fmt.Sprintf("fc_%s_%d", respID, i),
					"call_id":   tc.ID,
					"name":      name,
					"arguments": tc.Arguments,
					"status":    "completed",
				}
				if tc.Namespace != "" {
					item["namespace"] = tc.Namespace
				}
				output = append(output, item)
			}

		case ir.ServerToolUsePart:
			flushMessage()
			output = append(output, encodeWebSearchCallItem(part, wsResultsByID[part.ID]))

		case ir.ImagePart:
			flushMessage()
			id := part.ID
			if id == "" {
				id = fmt.Sprintf("img_%s_%d", respID, i)
			}
			output = append(output, responsesImageCall(part, id))
		}
	}
	flushMessage()
	if output == nil {
		output = []map[string]any{}
	}

	status := "completed"
	var incompleteDetails map[string]any
	if res.Status == ir.StatusFailed || (res.Stop != nil && res.Stop.Reason == ir.StopError) {
		status = "failed"
	} else if res.Status == ir.StatusIncomplete || (res.Stop != nil && (res.Stop.Reason == ir.StopMaxTokens || res.Stop.Reason == ir.StopIncomplete)) {
		status = "incomplete"
		reason := "incomplete"
		if res.Stop != nil && res.Stop.Reason == ir.StopMaxTokens {
			reason = "max_output_tokens"
		}
		incompleteDetails = map[string]any{"reason": reason}
	}

	createdAt := res.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}
	out := map[string]any{
		"id":          respID,
		"object":      "response",
		"created_at":  createdAt,
		"model":       res.Model,
		"status":      status,
		"output":      output,
		"output_text": allText.String(),
	}
	if incompleteDetails != nil {
		out["incomplete_details"] = incompleteDetails
	}
	if u := encodeResponsesUsage(res.Usage); u != nil {
		out["usage"] = u
	}
	return json.Marshal(out)
}
