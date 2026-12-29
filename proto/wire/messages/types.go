package messages

import (
	"encoding/json"

	"github.com/meimingqi222/polywire/proto/ir"
)

// EmptyTextPlaceholder is injected when an Anthropic turn would otherwise serialize empty.
const EmptyTextPlaceholder = "(no content)"

const defaultMaxTokens = 64000

// MessagesPayload models Anthropic /v1/messages request payloads.
type MessagesPayload struct {
	Model           string            `json:"model"`
	Messages        []Message         `json:"messages"`
	MaxTokens       int               `json:"max_tokens"`
	System          json.RawMessage   `json:"system,omitempty"`
	StopSequences   []string          `json:"stop_sequences,omitempty"`
	Stream          *bool             `json:"stream,omitempty"`
	Temperature     *float64          `json:"temperature,omitempty"`
	TopP            *float64          `json:"top_p,omitempty"`
	TopK            *int              `json:"top_k,omitempty"`
	Metadata        *RequestMetadata  `json:"metadata,omitempty"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	ToolChoice      *ToolChoice       `json:"tool_choice,omitempty"`
	Thinking        *ThinkingConfig   `json:"thinking,omitempty"`
	OutputConfig    *OutputConfig     `json:"output_config,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	ServiceTier     string            `json:"service_tier,omitempty"`
}

type RequestMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

type Message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type TextBlock struct {
	Type         string           `json:"type"`
	Text         string           `json:"text"`
	CacheControl *ir.CacheControl `json:"cache_control,omitempty"`
}

type ImageSource struct {
	Type      string `json:"type"` // "base64" | "url"
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type ImageBlock struct {
	Type   string      `json:"type"`
	Source ImageSource `json:"source"`
}

type ThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature,omitempty"`
}

type RedactedThinkingBlock struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

type ToolUseBlock struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type ToolResultBlock struct {
	Type      string          `json:"type"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error,omitempty"`
}

type ServerToolUseBlock struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type WebSearchResultEntry struct {
	Type             string `json:"type"`
	URL              string `json:"url"`
	Title            string `json:"title,omitempty"`
	PageAge          string `json:"page_age,omitempty"`
	EncryptedContent string `json:"encrypted_content,omitempty"`
}

type WebSearchToolResultBlock struct {
	Type      string                 `json:"type"`
	ToolUseID string                 `json:"tool_use_id"`
	Content   []WebSearchResultEntry `json:"content"`
}

type ToolDecl struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type ServerToolDecl struct {
	Type           string   `json:"type"`
	Name           string   `json:"name"`
	MaxUses        *int     `json:"max_uses,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	BlockedDomains []string `json:"blocked_domains,omitempty"`
}

type ToolChoice struct {
	Type                   string `json:"type"` // "auto" | "any" | "none" | "tool"
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty"`
}

type ThinkingConfig struct {
	Type         string `json:"type"` // "enabled" | "disabled" | "adaptive"
	BudgetTokens *int   `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

type OutputFormat struct {
	Type   string         `json:"type"` // "json_schema"
	Schema map[string]any `json:"schema"`
}

type OutputConfig struct {
	Effort string        `json:"effort,omitempty"`
	Format *OutputFormat `json:"format,omitempty"`
}

type CacheCreationUsage struct {
	Ephemeral5mInputTokens *int `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens *int `json:"ephemeral_1h_input_tokens,omitempty"`
}

type ContextWindowWire struct {
	UsedTokens int `json:"used_tokens"`
	MaxTokens  int `json:"max_tokens"`
}

type Usage struct {
	InputTokens              int                 `json:"input_tokens"`
	OutputTokens             int                 `json:"output_tokens"`
	CacheCreationInputTokens *int                `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     *int                `json:"cache_read_input_tokens,omitempty"`
	CacheCreation            *CacheCreationUsage `json:"cache_creation,omitempty"`
	ContextWindow            *ContextWindowWire  `json:"context_window,omitempty"`
	UsageStatus              string              `json:"usage_status,omitempty"`
}

// MessagesResponse models non-streaming Anthropic /v1/messages responses.
type MessagesResponse struct {
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	Role         string            `json:"role"`
	Model        string            `json:"model"`
	Content      []json.RawMessage `json:"content"`
	StopReason   string            `json:"stop_reason"`
	StopSequence *string           `json:"stop_sequence"`
	Usage        Usage             `json:"usage"`
}
