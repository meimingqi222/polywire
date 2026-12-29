package ir

// LossReason is a controlled human-readable reason sentence carried by LossRecord
// and surfaced to clients on rejection. Every reason maps to one stable low-cardinality code.
type LossReason string

const (
	ReasonUndeclaredAllowedTool          LossReason = "allowed_tools names an undeclared tool"
	ReasonEmptyRequiredTools             LossReason = "required allowed_tools set is empty"
	ReasonToolNameCollision              LossReason = "tool names collide after target mapping"
	ReasonImagesUnsupported              LossReason = "target cannot receive images"
	ReasonToolResultImagesUnsupported    LossReason = "target cannot receive tool-result images"
	ReasonToolImageRepositioned          LossReason = "move image to the following user content while retaining call order"
	ReasonFilesUnsupported               LossReason = "target cannot receive file content"
	ReasonFileIDIssuerMismatch           LossReason = "file ID cannot be resolved by this target"
	ReasonSignedTextChanged              LossReason = "thinking text changed after signing"
	ReasonSignatureIssuerMismatch        LossReason = "thinking signature belongs to another issuer"
	ReasonSignatureWireMismatch          LossReason = "signature is not valid for the target wire"
	ReasonSignatureNotReplayed           LossReason = "target cannot replay Anthropic signature; retain readable reasoning only"
	ReasonUnsignedThinkingDropped        LossReason = "historical thinking without a valid signature cannot be replayed"
	ReasonForeignReasoningDropped        LossReason = "Responses cannot replay historical thinking from another wire"
	ReasonSealedReasoningWireMismatch    LossReason = "sealed reasoning belongs to another wire"
	ReasonSealedReasoningIssuerMismatch  LossReason = "sealed reasoning belongs to another issuer"
	ReasonSealedReasoningDropped         LossReason = "target cannot replay sealed reasoning as readable text"
	ReasonPartSignatureIssuerMismatch    LossReason = "part signature belongs to another issuer"
	ReasonCacheBreakpointUnsupported     LossReason = "target has no explicit cache breakpoint"
	ReasonTargetManagedCache             LossReason = "target places its own cache breakpoints"
	ReasonNamespaceFlattened             LossReason = "flatten namespace with a reversible request-level mapping"
	ReasonAllowedToolSubsetUnsupported   LossReason = "target cannot enforce allowed tool subset"
	ReasonAllowedToolsFiltered           LossReason = "filter declarations before applying target tool choice"
	ReasonWebSearchUnsupported           LossReason = "target has no native or orchestrated web search"
	ReasonWebSearchOrchestrated          LossReason = "proxy runs the search loop against a search-capable account"
	ReasonServerToolUseUnsupported       LossReason = "target cannot perform a server-side tool call"
	ReasonServerToolUseHistoryDropped    LossReason = "historical server tool call cannot be replayed to this target"
	ReasonWebSearchResultsUnsupported    LossReason = "target cannot receive web search results"
	ReasonWebSearchResultsHistoryDropped LossReason = "historical web search results cannot be replayed to this target"
	ReasonEffortMappedToMessages         LossReason = "reasoning effort mapped to nearest Messages level"
	ReasonEffortOmittedForMessages       LossReason = "reasoning effort represented by omitted Messages thinking config"
	ReasonEffortUnsupportedByResponses   LossReason = "Responses target cannot express requested reasoning effort"
	ReasonServiceTierUnsupported         LossReason = "target wire cannot express the requested service tier"
	ReasonStructuredOutputUnsupported    LossReason = "target wire codec cannot encode the requested structured output format"

	// Decode-stage losses
	ReasonCompactionDropped   LossReason = "opaque compaction summary cannot be replayed to another issuer"
	ReasonHostedToolDropped   LossReason = "hosted tool cannot be offered to a translated target"
	ReasonInputItemDropped    LossReason = "input item has no equivalent on the target wire"
	ReasonContentBlockDropped LossReason = "content block has no equivalent on the target wire"
	ReasonChatFileNotDataURL  LossReason = "Chat file part is not a base64 data URL"
	ReasonInstructionInlined  LossReason = "mid-conversation instruction kept in place as a user reminder"
)

var lossReasonCodes = map[LossReason]string{
	ReasonUndeclaredAllowedTool:          "undeclared_allowed_tool",
	ReasonEmptyRequiredTools:             "empty_required_tools",
	ReasonToolNameCollision:              "tool_name_collision",
	ReasonImagesUnsupported:              "images_unsupported",
	ReasonToolResultImagesUnsupported:    "tool_result_images_unsupported",
	ReasonToolImageRepositioned:          "tool_image_repositioned",
	ReasonFilesUnsupported:               "files_unsupported",
	ReasonFileIDIssuerMismatch:           "file_id_issuer_mismatch",
	ReasonSignedTextChanged:              "signed_text_changed",
	ReasonSignatureIssuerMismatch:        "signature_issuer_mismatch",
	ReasonSignatureWireMismatch:          "signature_wire_mismatch",
	ReasonSignatureNotReplayed:           "signature_not_replayed",
	ReasonUnsignedThinkingDropped:        "unsigned_thinking_dropped",
	ReasonForeignReasoningDropped:        "foreign_reasoning_dropped",
	ReasonSealedReasoningWireMismatch:    "sealed_reasoning_wire_mismatch",
	ReasonSealedReasoningIssuerMismatch:  "sealed_reasoning_issuer_mismatch",
	ReasonSealedReasoningDropped:         "sealed_reasoning_dropped",
	ReasonPartSignatureIssuerMismatch:    "part_signature_issuer_mismatch",
	ReasonCacheBreakpointUnsupported:     "cache_breakpoint_unsupported",
	ReasonTargetManagedCache:             "target_managed_cache",
	ReasonNamespaceFlattened:             "namespace_flattened",
	ReasonAllowedToolSubsetUnsupported:   "allowed_tool_subset_unsupported",
	ReasonAllowedToolsFiltered:           "allowed_tools_filtered",
	ReasonWebSearchUnsupported:           "web_search_unsupported",
	ReasonWebSearchOrchestrated:          "web_search_orchestrated",
	ReasonServerToolUseUnsupported:       "server_tool_use_unsupported",
	ReasonServerToolUseHistoryDropped:    "server_tool_use_history_dropped",
	ReasonWebSearchResultsUnsupported:    "web_search_results_unsupported",
	ReasonWebSearchResultsHistoryDropped: "web_search_results_history_dropped",
	ReasonEffortMappedToMessages:         "effort_mapped_to_messages",
	ReasonEffortOmittedForMessages:       "effort_omitted_for_messages",
	ReasonEffortUnsupportedByResponses:   "effort_unsupported_by_responses",
	ReasonServiceTierUnsupported:         "service_tier_unsupported",
	ReasonStructuredOutputUnsupported:    "structured_output_unsupported",
	ReasonCompactionDropped:              "compaction_dropped",
	ReasonHostedToolDropped:              "hosted_tool_dropped",
	ReasonInputItemDropped:               "input_item_dropped",
	ReasonContentBlockDropped:            "content_block_dropped",
	ReasonChatFileNotDataURL:             "chat_file_not_data_url",
	ReasonInstructionInlined:             "instruction_inlined",
}

// LossReasonCode returns the stable low-cardinality telemetry code for reason.
func LossReasonCode(reason LossReason) string {
	if code, ok := lossReasonCodes[reason]; ok {
		return code
	}
	return "unspecified"
}
