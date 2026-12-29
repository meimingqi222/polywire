package chat

import (
	"encoding/json"
	"strings"

	"github.com/meimingqi222/polywire/proto/ir"
)

// ChatCompletionsPayload models OpenAI /v1/chat/completions request payloads while preserving unknown keys.
type ChatCompletionsPayload struct {
	Model               string           `json:"model"`
	Messages            []Message        `json:"messages"`
	MaxTokens           *int             `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64         `json:"temperature,omitempty"`
	TopP                *float64         `json:"top_p,omitempty"`
	Stop                json.RawMessage  `json:"stop,omitempty"`
	Stream              *bool            `json:"stream,omitempty"`
	Tools               []Tool           `json:"tools,omitempty"`
	ToolChoice          json.RawMessage  `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool            `json:"parallel_tool_calls,omitempty"`
	ResponseFormat      json.RawMessage  `json:"response_format,omitempty"`
	ServiceTier         string           `json:"service_tier,omitempty"`
	User                string           `json:"user,omitempty"`
	PromptCacheKey      string           `json:"prompt_cache_key,omitempty"`
	Store               *bool            `json:"store,omitempty"`
	Metadata            map[string]any   `json:"metadata,omitempty"`
	ReasoningEffort     string           `json:"reasoning_effort,omitempty"`
	Reasoning           *ReasoningObject `json:"reasoning,omitempty"`
	Thinking            *ThinkingSwitch  `json:"thinking,omitempty"`
	Plugins             []PluginDecl     `json:"plugins,omitempty"`
	Extra               ir.ExtraFields   `json:"-"`
}

type ReasoningObject struct {
	Effort string `json:"effort,omitempty"`
}

type ThinkingSwitch struct {
	Type         string `json:"type"`
	BudgetTokens *int   `json:"budget_tokens,omitempty"`
}

type PluginDecl struct {
	ID string `json:"id"`
}

type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
}

type Message struct {
	Role               string            `json:"role"`
	Content            json.RawMessage   `json:"content"`
	Name               string            `json:"name,omitempty"`
	ToolCallID         string            `json:"tool_call_id,omitempty"`
	ToolCalls          []ToolCall        `json:"tool_calls,omitempty"`
	Images             []ImagePart       `json:"images,omitempty"`
	Refusal            string            `json:"refusal,omitempty"`
	ReasoningContent   string            `json:"reasoning_content,omitempty"`
	ReasoningText      string            `json:"reasoning_text,omitempty"`
	Reasoning          string            `json:"reasoning,omitempty"`
	Thinking           string            `json:"thinking,omitempty"`
	ReasoningOpaque    string            `json:"reasoning_opaque,omitempty"`
	ThinkingSignature  string            `json:"thinking_signature,omitempty"`
	ReasoningSignature string            `json:"reasoning_signature,omitempty"`
	Signature          string            `json:"signature,omitempty"`
	ReasoningDetails   []json.RawMessage `json:"reasoning_details,omitempty"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type ImagePart struct {
	Type     string   `json:"type"`
	ImageURL ImageURL `json:"image_url"`
}

type ContentPart struct {
	Type         string           `json:"type"`
	Text         string           `json:"text,omitempty"`
	ImageURL     *ImageURL        `json:"image_url,omitempty"`
	File         *FileObject      `json:"file,omitempty"`
	CacheControl *ir.CacheControl `json:"cache_control,omitempty"`
	Signature    string           `json:"signature,omitempty"`
	Reasoning    string           `json:"reasoning,omitempty"`
	Thinking     json.RawMessage  `json:"thinking,omitempty"`
	Summary      string           `json:"summary,omitempty"`
}

type FileObject struct {
	FileData string `json:"file_data"`
	Filename string `json:"filename,omitempty"`
}

// ChatCompletionResponse models non-streaming OpenAI chat completion responses.
type ChatCompletionResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   *Usage   `json:"usage,omitempty"`
}

type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	Logprobs     any     `json:"logprobs"`
	FinishReason *string `json:"finish_reason"`
}

type ChatCompletionChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []ChunkChoice `json:"choices"`
	Usage   *Usage        `json:"usage,omitempty"`
}

type ChunkChoice struct {
	Index        int        `json:"index"`
	Delta        ChunkDelta `json:"delta"`
	Logprobs     any        `json:"logprobs"`
	FinishReason *string    `json:"finish_reason"`
}

type ChunkDelta struct {
	Role               string            `json:"role,omitempty"`
	Content            json.RawMessage   `json:"content,omitempty"`
	Refusal            string            `json:"refusal,omitempty"`
	ToolCalls          []ChunkToolCall   `json:"tool_calls,omitempty"`
	Images             []ImagePart       `json:"images,omitempty"`
	ReasoningContent   string            `json:"reasoning_content,omitempty"`
	ReasoningText      string            `json:"reasoning_text,omitempty"`
	Reasoning          string            `json:"reasoning,omitempty"`
	Thinking           string            `json:"thinking,omitempty"`
	ReasoningOpaque    string            `json:"reasoning_opaque,omitempty"`
	ThinkingSignature  string            `json:"thinking_signature,omitempty"`
	ReasoningSignature string            `json:"reasoning_signature,omitempty"`
	Signature          string            `json:"signature,omitempty"`
	ReasoningDetails   []json.RawMessage `json:"reasoning_details,omitempty"`
}

type ChunkToolCall struct {
	Index    int              `json:"index"`
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function ToolCallFunction `json:"function"`
}

type Usage struct {
	PromptTokens            int                      `json:"prompt_tokens"`
	CompletionTokens        int                      `json:"completion_tokens"`
	TotalTokens             int                      `json:"total_tokens,omitempty"`
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	ContextWindow           *ContextWindowWire       `json:"context_window,omitempty"`
	UsageStatus             string                   `json:"usage_status,omitempty"`
}

type PromptTokensDetails struct {
	CachedTokens             *int                 `json:"cached_tokens,omitempty"`
	CacheCreationInputTokens *int                 `json:"cache_creation_input_tokens,omitempty"`
	CacheCreation            *CacheCreationDetail `json:"cache_creation,omitempty"`
}

type CacheCreationDetail struct {
	Ephemeral5mInputTokens *int `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens *int `json:"ephemeral_1h_input_tokens,omitempty"`
}

type CompletionTokensDetails struct {
	ReasoningTokens *int `json:"reasoning_tokens,omitempty"`
}

type ContextWindowWire struct {
	UsedTokens int `json:"used_tokens"`
	MaxTokens  int `json:"max_tokens"`
}

// ExtractReasoningTextAlias returns the first non-empty reasoning text alias matching copilot-api priority.
func ExtractReasoningTextAlias(reasoningText, reasoningContent, reasoning, thinking string) string {
	if reasoningText != "" {
		return reasoningText
	}
	if reasoningContent != "" {
		return reasoningContent
	}
	if reasoning != "" {
		return reasoning
	}
	return thinking
}

// ExtractSignatureAlias returns the first non-empty thinking signature alias.
func ExtractSignatureAlias(reasoningOpaque, thinkingSig, reasoningSig, sig string) string {
	if reasoningOpaque != "" {
		return reasoningOpaque
	}
	if thinkingSig != "" {
		return thinkingSig
	}
	if reasoningSig != "" {
		return reasoningSig
	}
	return sig
}

// ExtractReasoningBlockText extracts text from a reasoning content part or reasoning_details item.
func ExtractReasoningBlockText(part ContentPart) string {
	if part.Text != "" {
		return part.Text
	}
	if part.Reasoning != "" {
		return part.Reasoning
	}
	if len(part.Thinking) > 0 {
		var s string
		if err := json.Unmarshal(part.Thinking, &s); err == nil && s != "" {
			return s
		}
		var arr []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(part.Thinking, &arr); err == nil && len(arr) > 0 {
			var b strings.Builder
			for _, item := range arr {
				b.WriteString(item.Text)
			}
			if b.Len() > 0 {
				return b.String()
			}
		}
	}
	return part.Summary
}

func buildCacheCreationDetail(cacheWrite, cacheWrite1h *int) *CacheCreationDetail {
	if cacheWrite1h == nil || *cacheWrite1h <= 0 {
		return nil
	}
	ephem1h := *cacheWrite1h
	var ephem5m int
	if cacheWrite != nil && *cacheWrite > ephem1h {
		ephem5m = *cacheWrite - ephem1h
	}
	return &CacheCreationDetail{
		Ephemeral5mInputTokens: ir.IntPtr(ephem5m),
		Ephemeral1hInputTokens: ir.IntPtr(ephem1h),
	}
}
