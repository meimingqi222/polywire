package ir

import "encoding/json"

// Wire identifies one of the public wire protocols supported by the star-topology IR.
type Wire string

const (
	WireChat      Wire = "chat"
	WireMessages  Wire = "messages"
	WireResponses Wire = "responses"
	WireGemini    Wire = "gemini"
)

// AllWires lists every supported public wire protocol.
var AllWires = []Wire{WireChat, WireMessages, WireResponses, WireGemini}

// IsWire reports whether v is a known IR wire protocol.
func IsWire(v string) bool {
	switch Wire(v) {
	case WireChat, WireMessages, WireResponses, WireGemini:
		return true
	default:
		return false
	}
}

// Source records the wire and issuer provenance of a message, thinking block, or response.
type Source struct {
	Wire       Wire   `json:"wire"`
	Issuer     string `json:"issuer,omitempty"`
	ProviderID string `json:"provider_id,omitempty"`
	Model      string `json:"model,omitempty"`
}

// CacheControl represents an explicit prompt cache breakpoint (e.g. Anthropic ephemeral cache).
type CacheControl struct {
	Type string `json:"type"`          // "ephemeral"
	TTL  string `json:"ttl,omitempty"` // "5m" | "1h"
}

// PartSignature attaches a wire-issued signature (such as Gemini thoughtSignature) to a part.
type PartSignature struct {
	Value  string `json:"value"`
	By     Wire   `json:"by"`
	Issuer string `json:"issuer,omitempty"`
}

// SealedReasoning carries a wire-native opaque reasoning block verbatim.
// Only the issuing wire and issuer may replay Payload back upstream.
type SealedReasoning struct {
	By      Wire            `json:"by"` // "chat" | "messages" | "responses"
	Issuer  string          `json:"issuer,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// PartKind enumerates the eight canonical IR content part variants.
type PartKind string

const (
	PartKindText            PartKind = "text"
	PartKindImage           PartKind = "image"
	PartKindFile            PartKind = "file"
	PartKindThinking        PartKind = "thinking"
	PartKindToolCall        PartKind = "tool_call"
	PartKindToolResult      PartKind = "tool_result"
	PartKindServerToolUse   PartKind = "server_tool_use"
	PartKindWebSearchResult PartKind = "web_search_result"
)

// Part is the sealed union of all IR content parts.
type Part interface {
	PartKind() PartKind
	isIRPart()
}

// ToolResultContent is the sealed union of parts allowed inside ToolResultPart.Content.
type ToolResultContent interface {
	Part
	isToolResultContent()
}

// TextPart represents visible text content.
type TextPart struct {
	Text         string         `json:"text"`
	ID           string         `json:"id,omitempty"`
	CacheControl *CacheControl  `json:"cache_control,omitempty"`
	Signature    *PartSignature `json:"signature,omitempty"`
}

func (TextPart) PartKind() PartKind   { return PartKindText }
func (TextPart) isIRPart()            {}
func (TextPart) isToolResultContent() {}

// ImageSourceType discriminates URL vs base64 inline image data.
type ImageSourceType string

const (
	ImageSourceURL    ImageSourceType = "url"
	ImageSourceBase64 ImageSourceType = "base64"
)

// ImageSource holds either an image URL or base64 data.
type ImageSource struct {
	Type      ImageSourceType `json:"type"`
	URL       string          `json:"url,omitempty"`
	Detail    string          `json:"detail,omitempty"` // "low" | "high" | "auto"
	MediaType string          `json:"media_type,omitempty"`
	Data      string          `json:"data,omitempty"`
}

// ImagePart carries input or generated image content.
type ImagePart struct {
	Source    ImageSource    `json:"source"`
	ID        string         `json:"id,omitempty"`
	Signature *PartSignature `json:"signature,omitempty"`
}

func (ImagePart) PartKind() PartKind   { return PartKindImage }
func (ImagePart) isIRPart()            {}
func (ImagePart) isToolResultContent() {}

// FileSourceType discriminates URL, base64, and issuer-scoped file_id sources.
type FileSourceType string

const (
	FileSourceURL    FileSourceType = "url"
	FileSourceBase64 FileSourceType = "base64"
	FileSourceFileID FileSourceType = "file_id"
)

// FileSource holds file content or an upstream file identifier.
type FileSource struct {
	Type      FileSourceType `json:"type"`
	URL       string         `json:"url,omitempty"`
	Data      string         `json:"data,omitempty"`
	MediaType string         `json:"media_type,omitempty"`
	Name      string         `json:"name,omitempty"`
	FileID    string         `json:"file_id,omitempty"`
	Issuer    string         `json:"issuer,omitempty"`
}

// FilePart carries non-image attachment content.
type FilePart struct {
	Source    FileSource     `json:"source"`
	ID        string         `json:"id,omitempty"`
	Signature *PartSignature `json:"signature,omitempty"`
}

func (FilePart) PartKind() PartKind   { return PartKindFile }
func (FilePart) isIRPart()            {}
func (FilePart) isToolResultContent() {}

// ThinkingPart carries readable and/or sealed reasoning with provenance.
// A signature is replayable only with unchanged text to its issuing wire & issuer.
type ThinkingPart struct {
	Text       string           `json:"text,omitempty"`
	ID         string           `json:"id,omitempty"`
	Signature  string           `json:"signature,omitempty"`
	SignedText *string          `json:"signed_text,omitempty"`
	Sealed     *SealedReasoning `json:"sealed,omitempty"`
	Source     Source           `json:"source"`
}

func (ThinkingPart) PartKind() PartKind { return PartKindThinking }
func (ThinkingPart) isIRPart()          {}

// ResponsesToolType tracks Responses-specific client tool call shapes.
type ResponsesToolType string

const (
	ResponsesToolCustom     ResponsesToolType = "custom"
	ResponsesToolToolSearch ResponsesToolType = "tool_search"
)

// ToolCallPart represents a client-executed tool/function call.
type ToolCallPart struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Arguments     string            `json:"arguments"`
	Namespace     string            `json:"namespace,omitempty"`
	OriginalName  string            `json:"original_name,omitempty"`
	ResponsesType ResponsesToolType `json:"responses_type,omitempty"`
	Signature     *PartSignature    `json:"signature,omitempty"`
}

func (ToolCallPart) PartKind() PartKind { return PartKindToolCall }
func (ToolCallPart) isIRPart()          {}

// ToolResultPart carries the caller's execution result for a ToolCallPart.
type ToolResultPart struct {
	CallID  string              `json:"call_id"`
	Content []ToolResultContent `json:"content"`
	IsError bool                `json:"is_error,omitempty"`
	ID      string              `json:"id,omitempty"`
}

func (ToolResultPart) PartKind() PartKind { return PartKindToolResult }
func (ToolResultPart) isIRPart()          {}

// ServerToolUsePart represents a tool executed upstream on the caller's behalf (e.g. web_search).
type ServerToolUsePart struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input string `json:"input"`
}

func (ServerToolUsePart) PartKind() PartKind { return PartKindServerToolUse }
func (ServerToolUsePart) isIRPart()          {}

// WebSearchResult describes one search hit returned by upstream web search.
type WebSearchResult struct {
	URL              string `json:"url"`
	Title            string `json:"title,omitempty"`
	PageAge          string `json:"page_age,omitempty"`
	EncryptedContent string `json:"encrypted_content,omitempty"`
}

// WebSearchResultPart carries upstream search results linked to a ServerToolUsePart.
type WebSearchResultPart struct {
	ToolUseID string            `json:"tool_use_id"`
	Results   []WebSearchResult `json:"results"`
}

func (WebSearchResultPart) PartKind() PartKind { return PartKindWebSearchResult }
func (WebSearchResultPart) isIRPart()          {}

// Instruction represents a top-level system or developer instruction block.
type Instruction struct {
	Role   string     `json:"role"` // "system" | "developer"
	Parts  []TextPart `json:"parts"`
	Source *Source    `json:"source,omitempty"`
}

// TurnRole enumerates conversation turn roles.
type TurnRole string

const (
	RoleUser      TurnRole = "user"
	RoleAssistant TurnRole = "assistant"
	RoleTool      TurnRole = "tool"
)

// Turn represents one conversational turn in RequestIR.
type Turn struct {
	Role   TurnRole `json:"role"`
	Parts  []Part   `json:"parts"`
	Source *Source  `json:"source,omitempty"`
}

// Tool declares a client-callable tool.
type Tool struct {
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Parameters    map[string]any    `json:"parameters,omitempty"`
	Strict        *bool             `json:"strict,omitempty"`
	Namespace     string            `json:"namespace,omitempty"`
	OriginalName  string            `json:"original_name,omitempty"`
	ResponsesType ResponsesToolType `json:"responses_type,omitempty"`
}

// ToolChoiceType enumerates IR tool selection strategies.
type ToolChoiceType string

const (
	ToolChoiceAuto     ToolChoiceType = "auto"
	ToolChoiceNone     ToolChoiceType = "none"
	ToolChoiceRequired ToolChoiceType = "required"
	ToolChoiceTool     ToolChoiceType = "tool"
	ToolChoiceAllowed  ToolChoiceType = "allowed"
)

// ToolChoice specifies how the model should select tools.
type ToolChoice struct {
	Type  ToolChoiceType `json:"type"`
	Name  string         `json:"name,omitempty"`  // when Type == ToolChoiceTool
	Mode  string         `json:"mode,omitempty"`  // "auto" | "required" when Type == ToolChoiceAllowed
	Names []string       `json:"names,omitempty"` // when Type == ToolChoiceAllowed
}

// ReasoningOptions captures model reasoning/thinking preferences.
type ReasoningOptions struct {
	Mode         string `json:"mode,omitempty"`   // "enabled" | "disabled" | "adaptive"
	Effort       string `json:"effort,omitempty"` // "none"|"minimal"|"low"|"medium"|"high"|"xhigh"|"max"|"auto"
	BudgetTokens *int   `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"` // "summarized" | "omitted"
	Summary      string `json:"summary,omitempty"` // "auto" | "concise" | "detailed"
}

// TextFormatType enumerates structured output formats.
type TextFormatType string

const (
	TextFormatText       TextFormatType = "text"
	TextFormatJSONObject TextFormatType = "json_object"
	TextFormatJSONSchema TextFormatType = "json_schema"
)

// TextFormat captures response_format / text.format / output_config.format.
type TextFormat struct {
	Type       TextFormatType `json:"type"`
	JSONSchema map[string]any `json:"json_schema,omitempty"`
}

// WebSearchOptions carries client-declared server-side web search constraints.
type WebSearchOptions struct {
	WireType       string   `json:"wire_type,omitempty"`
	MaxUses        *int     `json:"max_uses,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	BlockedDomains []string `json:"blocked_domains,omitempty"`
}

// GenerationOptions groups sampling, reasoning, format, caching, and continuity controls.
type GenerationOptions struct {
	MaxOutputTokens    *int              `json:"max_output_tokens,omitempty"`
	Temperature        *float64          `json:"temperature,omitempty"`
	TopP               *float64          `json:"top_p,omitempty"`
	TopK               *int              `json:"top_k,omitempty"`
	StopSequences      []string          `json:"stop_sequences,omitempty"`
	ParallelToolCalls  *bool             `json:"parallel_tool_calls,omitempty"`
	MaxToolCalls       *int              `json:"max_tool_calls,omitempty"`
	Reasoning          *ReasoningOptions `json:"reasoning,omitempty"`
	TextFormat         *TextFormat       `json:"text_format,omitempty"`
	ServiceTier        string            `json:"service_tier,omitempty"`
	Store              *bool             `json:"store,omitempty"`
	Background         *bool             `json:"background,omitempty"`
	PreviousResponseID string            `json:"previous_response_id,omitempty"`
	Truncation         string            `json:"truncation,omitempty"` // "auto" | "disabled"
	Metadata           map[string]any    `json:"metadata,omitempty"`
	User               string            `json:"user,omitempty"`
	PromptCacheKey     string            `json:"prompt_cache_key,omitempty"`
	WebSearch          bool              `json:"web_search,omitempty"`
	WebSearchOptions   *WebSearchOptions `json:"web_search_options,omitempty"`
}

// DecodeLoss records information that the source decoder could not preserve into IR.
type DecodeLoss struct {
	Path    string     `json:"path"`
	Feature string     `json:"feature"`
	Action  LossAction `json:"action"` // "drop" | "transform"
	Reason  LossReason `json:"reason"`
}

// RequestIR is the canonical wire-neutral request representation.
type RequestIR struct {
	Model        string             `json:"model"`
	Source       Source             `json:"source"`
	Instructions []Instruction      `json:"instructions,omitempty"`
	Turns        []Turn             `json:"turns"`
	Tools        []Tool             `json:"tools,omitempty"`
	ToolChoice   *ToolChoice        `json:"tool_choice,omitempty"`
	Generation   *GenerationOptions `json:"generation,omitempty"`
	DecodeLosses []DecodeLoss       `json:"decode_losses,omitempty"`
}

// UsageSource identifies whether token usage is upstream-reported, estimated, or mixed.
type UsageSource string

const (
	UsageSourceReported  UsageSource = "reported"
	UsageSourceEstimated UsageSource = "estimated"
	UsageSourceMixed     UsageSource = "mixed"
)

// ContextWindowMetadata carries optional context window utilization reported by some upstreams.
type ContextWindowMetadata struct {
	UsedTokens  *int `json:"used_tokens,omitempty"`
	LimitTokens *int `json:"limit_tokens,omitempty"`
}

// Usage stores normalized token counts. Absent fields stay nil; never fabricated as zero.
type Usage struct {
	Source            UsageSource            `json:"source"`
	ContextWindow     *ContextWindowMetadata `json:"context_window,omitempty"`
	UsagePending      *bool                  `json:"usage_pending,omitempty"`
	InputTokens       *int                   `json:"input_tokens,omitempty"`
	OutputTokens      *int                   `json:"output_tokens,omitempty"`
	CacheReadTokens   *int                   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  *int                   `json:"cache_write_tokens,omitempty"`
	CacheWrite1hToken *int                   `json:"cache_write_1h_tokens,omitempty"`
	ReasoningTokens   *int                   `json:"reasoning_tokens,omitempty"`
	TotalTokens       *int                   `json:"total_tokens,omitempty"`
	Raw               map[string]any         `json:"raw,omitempty"`
}

// StopReason enumerates canonical completion termination reasons.
type StopReason string

const (
	StopComplete   StopReason = "complete"
	StopMaxTokens  StopReason = "max_tokens"
	StopToolCalls  StopReason = "tool_calls"
	StopSequence   StopReason = "stop_sequence"
	StopRefusal    StopReason = "refusal"
	StopPause      StopReason = "pause"
	StopError      StopReason = "error"
	StopIncomplete StopReason = "incomplete"
	StopUnknown    StopReason = "unknown"
)

// Stop holds the normalized termination reason and optional raw upstream value.
type Stop struct {
	Reason StopReason `json:"reason"`
	Raw    string     `json:"raw,omitempty"`
}

// ErrorInfo represents a wire-neutral error payload.
type ErrorInfo struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
}

// ResultStatus enumerates high-level response completion states.
type ResultStatus string

const (
	StatusCompleted  ResultStatus = "completed"
	StatusIncomplete ResultStatus = "incomplete"
	StatusFailed     ResultStatus = "failed"
)

// ResultIR is the canonical wire-neutral non-streaming response representation.
type ResultIR struct {
	ID        string       `json:"id"`
	Model     string       `json:"model"`
	Source    Source       `json:"source"`
	Parts     []Part       `json:"parts"`
	Stop      *Stop        `json:"stop,omitempty"`
	Usage     *Usage       `json:"usage,omitempty"`
	Status    ResultStatus `json:"status,omitempty"`
	Error     *ErrorInfo   `json:"error,omitempty"`
	CreatedAt int64        `json:"created_at,omitempty"`
}

// DeltaKind enumerates incremental part delta types.
type DeltaKind string

const (
	DeltaText          DeltaKind = "text"
	DeltaThinking      DeltaKind = "thinking"
	DeltaSignature     DeltaKind = "signature"
	DeltaSealed        DeltaKind = "sealed"
	DeltaToolArguments DeltaKind = "tool_arguments"
)

// PartDelta carries one incremental update to an open part in a stream.
type PartDelta struct {
	Type   DeltaKind        `json:"type"`
	Text   string           `json:"text,omitempty"`
	By     Wire             `json:"by,omitempty"`
	Issuer string           `json:"issuer,omitempty"`
	Sealed *SealedReasoning `json:"sealed,omitempty"`
}

// StreamEventType enumerates the eight canonical streaming events.
type StreamEventType string

const (
	EventMessageStart StreamEventType = "message_start"
	EventPartStart    StreamEventType = "part_start"
	EventPartDelta    StreamEventType = "part_delta"
	EventPartEnd      StreamEventType = "part_end"
	EventUsage        StreamEventType = "usage"
	EventHeartbeat    StreamEventType = "heartbeat"
	EventMessageEnd   StreamEventType = "message_end"
	EventError        StreamEventType = "error"
)

// StreamEvent represents one incremental event in a translated response stream.
type StreamEvent struct {
	Type      StreamEventType `json:"type"`
	ID        string          `json:"id,omitempty"`
	Model     string          `json:"model,omitempty"`
	Source    *Source         `json:"source,omitempty"`
	CreatedAt int64           `json:"created_at,omitempty"`

	PartID string     `json:"part_id,omitempty"`
	Index  int        `json:"index,omitempty"`
	Part   Part       `json:"part,omitempty"`
	Delta  *PartDelta `json:"delta,omitempty"`

	Usage  *Usage       `json:"usage,omitempty"`
	Stop   *Stop        `json:"stop,omitempty"`
	Status ResultStatus `json:"status,omitempty"`
	Error  *ErrorInfo   `json:"error,omitempty"`
}

// LossAction describes how a non-portable feature is handled.
type LossAction string

const (
	LossPreserve   LossAction = "preserve"
	LossTransform  LossAction = "transform"
	LossSynthesize LossAction = "synthesize"
	LossDrop       LossAction = "drop"
	LossReject     LossAction = "reject"
)

// LossStage identifies where in the pipeline a loss was recorded.
type LossStage string

const (
	StageDecode         LossStage = "decode"
	StagePreflight      LossStage = "preflight"
	StageEncodeRequest  LossStage = "encode_request"
	StageDecodeResponse LossStage = "decode_response"
	StageEncodeResponse LossStage = "encode_response"
)

// LossRecord captures metadata-only translation loss diagnostics.
// It MUST NEVER contain prompt text, image bytes, signatures, or ciphertext.
type LossRecord struct {
	Path       string     `json:"path"`
	Feature    string     `json:"feature"`
	Action     LossAction `json:"action"`
	Reason     LossReason `json:"reason"`
	ReasonCode string     `json:"reason_code"`
	Target     Wire       `json:"target"`
	Stage      LossStage  `json:"stage"`
}

// LossReport aggregates all non-preserve translation losses for a plan or request.
type LossReport struct {
	Records []LossRecord `json:"records"`
}

// ConversionPlan is the pure preflight output of PlanTranslation.
type ConversionPlan struct {
	Accepted bool       `json:"accepted"`
	Source   Wire       `json:"source"`
	Target   Wire       `json:"target"`
	Losses   LossReport `json:"losses"`
}

// IntPtr is a small helper returning a pointer to v.
func IntPtr(v int) *int { return &v }

// Float64Ptr is a small helper returning a pointer to v.
func Float64Ptr(v float64) *float64 { return &v }

// BoolPtr is a small helper returning a pointer to v.
func BoolPtr(v bool) *bool { return &v }

// StringPtr is a small helper returning a pointer to v.
func StringPtr(v string) *string { return &v }
