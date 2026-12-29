package ir

import "fmt"

// WireCapabilities describes baseline semantic features natively supported by a wire protocol.
type WireCapabilities struct {
	Images           bool
	ToolResultImages bool
	Files            bool
	FileIDs          bool
	SignedThinking   bool
	SealedReasoning  bool
	CacheControl     bool
	NamespaceTools   bool
	AllowedTools     bool
	StructuredOutput bool
	WebSearch        bool
	ServerToolUse    bool
	WebSearchResults bool
}

// WireCapabilitiesMask allows a target profile to selectively override baseline wire capabilities.
type WireCapabilitiesMask struct {
	Images           *bool
	ToolResultImages *bool
	Files            *bool
	FileIDs          *bool
	SignedThinking   *bool
	SealedReasoning  *bool
	CacheControl     *bool
	NamespaceTools   *bool
	AllowedTools     *bool
	StructuredOutput *bool
	WebSearch        *bool
	ServerToolUse    *bool
	WebSearchResults *bool
}

func (c WireCapabilities) applyMask(m *WireCapabilitiesMask) WireCapabilities {
	if m == nil {
		return c
	}
	if m.Images != nil {
		c.Images = *m.Images
	}
	if m.ToolResultImages != nil {
		c.ToolResultImages = *m.ToolResultImages
	}
	if m.Files != nil {
		c.Files = *m.Files
	}
	if m.FileIDs != nil {
		c.FileIDs = *m.FileIDs
	}
	if m.SignedThinking != nil {
		c.SignedThinking = *m.SignedThinking
	}
	if m.SealedReasoning != nil {
		c.SealedReasoning = *m.SealedReasoning
	}
	if m.CacheControl != nil {
		c.CacheControl = *m.CacheControl
	}
	if m.NamespaceTools != nil {
		c.NamespaceTools = *m.NamespaceTools
	}
	if m.AllowedTools != nil {
		c.AllowedTools = *m.AllowedTools
	}
	if m.StructuredOutput != nil {
		c.StructuredOutput = *m.StructuredOutput
	}
	if m.WebSearch != nil {
		c.WebSearch = *m.WebSearch
	}
	if m.ServerToolUse != nil {
		c.ServerToolUse = *m.ServerToolUse
	}
	if m.WebSearchResults != nil {
		c.WebSearchResults = *m.WebSearchResults
	}
	return c
}

// DefaultWireCapabilities returns the canonical capability baseline for wire.
func DefaultWireCapabilities(wire Wire) WireCapabilities {
	switch wire {
	case WireChat:
		return WireCapabilities{
			StructuredOutput: true,
			Images:           true,
			ToolResultImages: true,
			SealedReasoning:  true,
		}
	case WireMessages:
		return WireCapabilities{
			StructuredOutput: true,
			Images:           true,
			ToolResultImages: true,
			SignedThinking:   true,
			SealedReasoning:  true,
			CacheControl:     true,
			WebSearch:        true,
			ServerToolUse:    true,
			WebSearchResults: true,
		}
	case WireResponses:
		return WireCapabilities{
			StructuredOutput: true,
			Images:           true,
			ToolResultImages: true,
			Files:            true,
			FileIDs:          true,
			SealedReasoning:  true,
			NamespaceTools:   true,
			AllowedTools:     true,
			WebSearch:        true,
			ServerToolUse:    true,
			WebSearchResults: true,
		}
	case WireGemini:
		return WireCapabilities{
			StructuredOutput: true,
			Images:           true,
			Files:            true,
			SignedThinking:   true,
			AllowedTools:     true,
			WebSearch:        true,
		}
	default:
		return WireCapabilities{}
	}
}

// CacheControlPolicy specifies who owns prompt cache breakpoints on the target wire.
type CacheControlPolicy string

const (
	CacheControlCaller CacheControlPolicy = "caller"
	CacheControlTarget CacheControlPolicy = "target"
)

// TargetProfile describes the destination wire and target-specific overrides for PlanTranslation.
// Unlike copilot-api's global state lookup, SupportedEfforts is explicitly injected here so
// polywire/proto stays completely pure and stateless.
type TargetProfile struct {
	Wire                    Wire
	ProviderID              string
	Model                   string
	Issuer                  string
	SupportedEfforts        []string
	ReplayReasoningText     bool
	PreserveReasoningEffort bool
	Supports                *WireCapabilitiesMask
	CacheControlPolicy      CacheControlPolicy
	OrchestratedWebSearch   bool
}

// RequestFeatureKind enumerates semantic features scanned during preflight.
type RequestFeatureKind string

const (
	FeatureImage            RequestFeatureKind = "image"
	FeatureToolResultImage  RequestFeatureKind = "tool_result_image"
	FeatureFile             RequestFeatureKind = "file"
	FeatureFileID           RequestFeatureKind = "file_id"
	FeatureSignedThinking   RequestFeatureKind = "signed_thinking"
	FeatureUnsignedThinking RequestFeatureKind = "unsigned_thinking"
	FeatureSealedReasoning  RequestFeatureKind = "sealed_reasoning"
	FeaturePartSignature    RequestFeatureKind = "part_signature"
	FeatureCacheControl     RequestFeatureKind = "cache_control"
	FeatureNamespaceTool    RequestFeatureKind = "namespace_tool"
	FeatureAllowedTools     RequestFeatureKind = "allowed_tools"
	FeatureWebSearch        RequestFeatureKind = "web_search"
	FeatureServerToolUse    RequestFeatureKind = "server_tool_use"
	FeatureWebSearchResult  RequestFeatureKind = "web_search_result"
	FeatureReasoningEffort  RequestFeatureKind = "reasoning_effort"
	FeatureServiceTier      RequestFeatureKind = "service_tier"
	FeatureStructuredOutput RequestFeatureKind = "structured_output"
)

// RequestFeature describes one feature instance extracted from RequestIR.
type RequestFeature struct {
	Kind            RequestFeatureKind
	Path            string
	Current         bool
	Source          *Source
	Replayable      *bool
	SealedBy        Wire
	SignatureWire   Wire
	SignatureIssuer string
}

func scanPartSignature(sig *PartSignature, path string, current bool, out *[]RequestFeature) {
	if sig == nil {
		return
	}
	src := &Source{Wire: sig.By, Issuer: sig.Issuer}
	*out = append(*out, RequestFeature{
		Kind:            FeaturePartSignature,
		Path:            path + ".signature",
		Current:         current,
		Source:          src,
		SignatureWire:   sig.By,
		SignatureIssuer: sig.Issuer,
	})
}

func scanPart(part Part, path string, current bool, out *[]RequestFeature) {
	switch p := part.(type) {
	case ImagePart:
		*out = append(*out, RequestFeature{Kind: FeatureImage, Path: path, Current: current})
		scanPartSignature(p.Signature, path, current, out)
	case FilePart:
		*out = append(*out, RequestFeature{Kind: FeatureFile, Path: path, Current: current})
		if p.Source.Type == FileSourceFileID {
			*out = append(*out, RequestFeature{
				Kind:    FeatureFileID,
				Path:    path,
				Current: current,
				Source:  &Source{Wire: WireResponses, Issuer: p.Source.Issuer},
			})
		}
		scanPartSignature(p.Signature, path, current, out)
	case ThinkingPart:
		if p.Text != "" || p.Signature != "" || p.Sealed == nil {
			kind := FeatureUnsignedThinking
			if p.Signature != "" {
				kind = FeatureSignedThinking
			}
			replayable := p.Signature == "" || p.SignedText == nil || *p.SignedText == p.Text
			src := p.Source
			*out = append(*out, RequestFeature{
				Kind:       kind,
				Path:       path,
				Current:    current,
				Source:     &src,
				Replayable: &replayable,
			})
		}
		if p.Sealed != nil {
			*out = append(*out, RequestFeature{
				Kind:     FeatureSealedReasoning,
				Path:     path + ".sealed",
				Current:  current,
				Source:   &Source{Wire: p.Sealed.By, Issuer: p.Sealed.Issuer},
				SealedBy: p.Sealed.By,
			})
		}
	case TextPart:
		if p.CacheControl != nil {
			*out = append(*out, RequestFeature{Kind: FeatureCacheControl, Path: path, Current: current})
		}
		scanPartSignature(p.Signature, path, current, out)
	case ToolCallPart:
		scanPartSignature(p.Signature, path, current, out)
	case ToolResultPart:
		for i, entry := range p.Content {
			contentPath := fmt.Sprintf("%s.content[%d]", path, i)
			if img, ok := entry.(ImagePart); ok {
				*out = append(*out, RequestFeature{Kind: FeatureToolResultImage, Path: contentPath, Current: current})
				scanPartSignature(img.Signature, contentPath, current, out)
			} else {
				scanPart(entry, contentPath, current, out)
			}
		}
	case ServerToolUsePart:
		*out = append(*out, RequestFeature{Kind: FeatureServerToolUse, Path: path, Current: current})
	case WebSearchResultPart:
		*out = append(*out, RequestFeature{Kind: FeatureWebSearchResult, Path: path, Current: current})
	}
}

// InspectRequestFeatures scans req and returns all semantic features relevant to capability preflight.
func InspectRequestFeatures(req *RequestIR) []RequestFeature {
	if req == nil {
		return nil
	}
	var features []RequestFeature
	for i, inst := range req.Instructions {
		for j, part := range inst.Parts {
			scanPart(part, fmt.Sprintf("instructions[%d].parts[%d]", i, j), false, &features)
		}
	}
	lastTurn := len(req.Turns) - 1
	for i, turn := range req.Turns {
		for j, part := range turn.Parts {
			scanPart(part, fmt.Sprintf("turns[%d].parts[%d]", i, j), i == lastTurn, &features)
		}
	}
	for i, tool := range req.Tools {
		if tool.Namespace != "" {
			features = append(features, RequestFeature{
				Kind:    FeatureNamespaceTool,
				Path:    fmt.Sprintf("tools[%d]", i),
				Current: true,
			})
		}
	}
	if req.ToolChoice != nil && req.ToolChoice.Type == ToolChoiceAllowed {
		features = append(features, RequestFeature{
			Kind:    FeatureAllowedTools,
			Path:    "toolChoice",
			Current: true,
		})
	}
	if req.Generation != nil {
		if req.Generation.TextFormat != nil && req.Generation.TextFormat.Type != TextFormatText {
			features = append(features, RequestFeature{
				Kind:    FeatureStructuredOutput,
				Path:    "generation.textFormat",
				Current: true,
			})
		}
		if req.Generation.WebSearch {
			features = append(features, RequestFeature{
				Kind:    FeatureWebSearch,
				Path:    "generation.webSearch",
				Current: true,
			})
		}
		if req.Generation.Reasoning != nil && req.Generation.Reasoning.Effort != "" {
			features = append(features, RequestFeature{
				Kind:    FeatureReasoningEffort,
				Path:    "generation.reasoning.effort",
				Current: true,
			})
		}
		if req.Generation.ServiceTier != "" {
			features = append(features, RequestFeature{
				Kind:    FeatureServiceTier,
				Path:    "generation.serviceTier",
				Current: true,
			})
		}
	}
	return features
}

func appendLoss(records *[]LossRecord, target Wire, feature RequestFeature, action LossAction, reason LossReason) {
	if action == LossPreserve {
		return
	}
	*records = append(*records, LossRecord{
		Path:       feature.Path,
		Feature:    string(feature.Kind),
		Action:     action,
		Reason:     reason,
		ReasonCode: LossReasonCode(reason),
		Target:     target,
		Stage:      StagePreflight,
	})
}

func validateAllowedTools(choice *ToolChoice, req *RequestIR) LossReason {
	if choice == nil || choice.Type != ToolChoiceAllowed {
		return ""
	}
	declared := make(map[string]struct{}, len(req.Tools))
	for _, t := range req.Tools {
		declared[t.Name] = struct{}{}
	}
	for _, name := range choice.Names {
		if _, ok := declared[name]; !ok {
			return ReasonUndeclaredAllowedTool
		}
	}
	if choice.Mode == "required" && len(choice.Names) == 0 {
		return ReasonEmptyRequiredTools
	}
	return ""
}

// PlanTranslation evaluates semantic portability of req onto target before sending upstream.
func PlanTranslation(req *RequestIR, target TargetProfile) ConversionPlan {
	caps := DefaultWireCapabilities(target.Wire).applyMask(target.Supports)
	records := make([]LossRecord, 0, len(req.DecodeLosses))
	for _, dl := range req.DecodeLosses {
		records = append(records, LossRecord{
			Path:       dl.Path,
			Feature:    dl.Feature,
			Action:     dl.Action,
			Reason:     dl.Reason,
			ReasonCode: LossReasonCode(dl.Reason),
			Target:     target.Wire,
			Stage:      StageDecode,
		})
	}

	if errReason := validateAllowedTools(req.ToolChoice, req); errReason != "" {
		appendLoss(&records, target.Wire, RequestFeature{
			Kind:    FeatureAllowedTools,
			Path:    "toolChoice",
			Current: true,
		}, LossReject, errReason)
	}

	declaredNames := make(map[string]struct{}, len(req.Tools))
	for i, tool := range req.Tools {
		targetName := tool.Name
		if caps.NamespaceTools {
			orig := tool.OriginalName
			if orig == "" {
				orig = tool.Name
			}
			targetName = tool.Namespace + "\x00" + orig
		}
		if _, exists := declaredNames[targetName]; exists {
			appendLoss(&records, target.Wire, RequestFeature{
				Kind:    FeatureNamespaceTool,
				Path:    fmt.Sprintf("tools[%d]", i),
				Current: true,
			}, LossReject, ReasonToolNameCollision)
		}
		declaredNames[targetName] = struct{}{}
	}

	for _, feature := range InspectRequestFeatures(req) {
		recordFeatureLoss(&records, target, feature, req, caps)
	}

	accepted := true
	for _, r := range records {
		if r.Action == LossReject {
			accepted = false
			break
		}
	}
	return ConversionPlan{
		Accepted: accepted,
		Source:   req.Source.Wire,
		Target:   target.Wire,
		Losses:   LossReport{Records: records},
	}
}

func recordFeatureLoss(records *[]LossRecord, target TargetProfile, f RequestFeature, req *RequestIR, caps WireCapabilities) {
	switch f.Kind {
	case FeatureStructuredOutput:
		isMsgJSONObject := target.Wire == WireMessages &&
			req.Generation != nil &&
			req.Generation.TextFormat != nil &&
			req.Generation.TextFormat.Type == TextFormatJSONObject
		if !caps.StructuredOutput || isMsgJSONObject {
			appendLoss(records, target.Wire, f, LossReject, ReasonStructuredOutputUnsupported)
		}
	case FeatureServiceTier:
		tier := ""
		if req.Generation != nil {
			tier = req.Generation.ServiceTier
		}
		supported := (target.Wire == WireMessages && ReadAnthropicServiceTier(tier) != "") ||
			((target.Wire == WireChat || target.Wire == WireResponses) && ReadOpenAIServiceTier(tier) != "")
		if !supported {
			appendLoss(records, target.Wire, f, LossDrop, ReasonServiceTierUnsupported)
		}
	case FeatureImage, FeatureToolResultImage, FeatureFile, FeatureFileID:
		recordMediaLoss(records, target, f, caps)
	case FeatureSignedThinking, FeatureUnsignedThinking, FeatureSealedReasoning, FeaturePartSignature, FeatureCacheControl:
		recordReasoningLoss(records, target, f, caps)
	case FeatureNamespaceTool, FeatureAllowedTools, FeatureWebSearch, FeatureServerToolUse, FeatureWebSearchResult:
		recordToolLoss(records, target, f, req, caps)
	case FeatureReasoningEffort:
		recordEffortLoss(records, target, f, req)
	}
}

func recordMediaLoss(records *[]LossRecord, target TargetProfile, f RequestFeature, caps WireCapabilities) {
	switch f.Kind {
	case FeatureImage:
		if !caps.Images {
			appendLoss(records, target.Wire, f, LossReject, ReasonImagesUnsupported)
		}
	case FeatureToolResultImage:
		if !caps.ToolResultImages || !caps.Images {
			appendLoss(records, target.Wire, f, LossReject, ReasonToolResultImagesUnsupported)
		} else if target.Wire == WireChat {
			appendLoss(records, target.Wire, f, LossTransform, ReasonToolImageRepositioned)
		}
	case FeatureFile:
		if !caps.Files {
			appendLoss(records, target.Wire, f, LossReject, ReasonFilesUnsupported)
		}
	case FeatureFileID:
		srcIssuer := ""
		if f.Source != nil {
			srcIssuer = f.Source.Issuer
		}
		if !caps.FileIDs || target.Issuer == "" || target.Issuer != srcIssuer {
			appendLoss(records, target.Wire, f, LossReject, ReasonFileIDIssuerMismatch)
		}
	}
}

func recordReasoningLoss(records *[]LossRecord, target TargetProfile, f RequestFeature, caps WireCapabilities) {
	if target.ReplayReasoningText &&
		(target.Wire == WireResponses || target.Wire == WireMessages) &&
		(f.Kind == FeatureSignedThinking || f.Kind == FeatureUnsignedThinking) {
		if f.Kind == FeatureSignedThinking {
			appendLoss(records, target.Wire, f, LossTransform, ReasonSignatureNotReplayed)
		}
		return
	}
	srcWire := Wire("")
	srcIssuer := ""
	if f.Source != nil {
		srcWire = f.Source.Wire
		srcIssuer = f.Source.Issuer
	}
	if target.Wire == WireResponses &&
		(f.Kind == FeatureSignedThinking || f.Kind == FeatureUnsignedThinking) &&
		srcWire != WireResponses {
		appendLoss(records, target.Wire, f, LossDrop, ReasonForeignReasoningDropped)
		return
	}

	switch f.Kind {
	case FeatureSignedThinking:
		if ((target.Wire == WireGemini && srcWire != WireGemini) ||
			(target.Wire == WireMessages && srcWire == WireGemini)) && caps.SignedThinking {
			appendLoss(records, target.Wire, f, LossDrop, ReasonSignatureWireMismatch)
		} else if target.Wire == WireMessages || target.Wire == WireGemini {
			if f.Replayable != nil && !*f.Replayable {
				appendLoss(records, target.Wire, f, LossDrop, ReasonSignedTextChanged)
			} else if target.Issuer != "" && srcIssuer != "" && target.Issuer != srcIssuer {
				appendLoss(records, target.Wire, f, LossDrop, ReasonSignatureIssuerMismatch)
			}
		} else {
			appendLoss(records, target.Wire, f, LossTransform, ReasonSignatureNotReplayed)
		}
	case FeatureUnsignedThinking:
		if target.Wire == WireMessages || target.Wire == WireGemini {
			appendLoss(records, target.Wire, f, LossDrop, ReasonUnsignedThinkingDropped)
		}
	case FeatureSealedReasoning:
		if target.ReplayReasoningText {
			appendLoss(records, target.Wire, f, LossDrop, ReasonSealedReasoningDropped)
		} else if !caps.SealedReasoning || target.Wire != f.SealedBy {
			appendLoss(records, target.Wire, f, LossDrop, ReasonSealedReasoningWireMismatch)
		} else if target.Issuer != "" && srcIssuer != "" && target.Issuer != srcIssuer {
			appendLoss(records, target.Wire, f, LossDrop, ReasonSealedReasoningIssuerMismatch)
		}
	case FeaturePartSignature:
		if target.Wire != f.SignatureWire {
			appendLoss(records, target.Wire, f, LossDrop, ReasonSignatureWireMismatch)
		} else if target.Issuer != "" && f.SignatureIssuer != "" && target.Issuer != f.SignatureIssuer {
			appendLoss(records, target.Wire, f, LossDrop, ReasonPartSignatureIssuerMismatch)
		}
	case FeatureCacheControl:
		if !caps.CacheControl && target.CacheControlPolicy != CacheControlTarget {
			appendLoss(records, target.Wire, f, LossDrop, ReasonCacheBreakpointUnsupported)
		} else if target.CacheControlPolicy == CacheControlTarget {
			appendLoss(records, target.Wire, f, LossTransform, ReasonTargetManagedCache)
		}
	}
}

func recordToolLoss(records *[]LossRecord, target TargetProfile, f RequestFeature, req *RequestIR, caps WireCapabilities) {
	switch f.Kind {
	case FeatureNamespaceTool:
		if !caps.NamespaceTools {
			appendLoss(records, target.Wire, f, LossTransform, ReasonNamespaceFlattened)
		}
	case FeatureAllowedTools:
		if !caps.AllowedTools && req.ToolChoice != nil && req.ToolChoice.Type == ToolChoiceAllowed {
			if target.Wire == WireChat {
				appendLoss(records, target.Wire, f, LossTransform, ReasonAllowedToolsFiltered)
			} else {
				appendLoss(records, target.Wire, f, LossReject, ReasonAllowedToolSubsetUnsupported)
			}
		}
	case FeatureWebSearch:
		if !caps.WebSearch {
			if target.OrchestratedWebSearch {
				appendLoss(records, target.Wire, f, LossTransform, ReasonWebSearchOrchestrated)
			} else {
				appendLoss(records, target.Wire, f, LossReject, ReasonWebSearchUnsupported)
			}
		}
	case FeatureServerToolUse:
		if !caps.ServerToolUse {
			if f.Current {
				appendLoss(records, target.Wire, f, LossReject, ReasonServerToolUseUnsupported)
			} else {
				appendLoss(records, target.Wire, f, LossDrop, ReasonServerToolUseHistoryDropped)
			}
		}
	case FeatureWebSearchResult:
		if !caps.WebSearchResults {
			if f.Current {
				appendLoss(records, target.Wire, f, LossReject, ReasonWebSearchResultsUnsupported)
			} else {
				appendLoss(records, target.Wire, f, LossDrop, ReasonWebSearchResultsHistoryDropped)
			}
		}
	}
}

func recordEffortLoss(records *[]LossRecord, target TargetProfile, f RequestFeature, req *RequestIR) {
	if req.Generation == nil || req.Generation.Reasoning == nil {
		return
	}
	effort := req.Generation.Reasoning.Effort
	if target.Wire == WireMessages {
		if effort == "minimal" || (!target.PreserveReasoningEffort && (effort == "xhigh" || effort == "max")) {
			appendLoss(records, target.Wire, f, LossTransform, ReasonEffortMappedToMessages)
		} else if effort == "none" || effort == "auto" {
			appendLoss(records, target.Wire, f, LossTransform, ReasonEffortOmittedForMessages)
		}
	} else if target.Wire == WireResponses {
		if effort == "" || effort == "none" || effort == "auto" {
			return
		}
		supported := false
		if len(target.SupportedEfforts) > 0 {
			for _, lv := range target.SupportedEfforts {
				if lv == effort {
					supported = true
					break
				}
			}
		} else {
			supported = effort == "low" || effort == "medium" || effort == "high"
		}
		if !supported {
			appendLoss(records, target.Wire, f, LossReject, ReasonEffortUnsupportedByResponses)
		}
	}
}
