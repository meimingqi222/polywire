package ir

func intVal(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneContextWindow(cw *ContextWindowMetadata) *ContextWindowMetadata {
	if cw == nil {
		return nil
	}
	return &ContextWindowMetadata{
		UsedTokens:  cloneIntPtr(cw.UsedTokens),
		LimitTokens: cloneIntPtr(cw.LimitTokens),
	}
}

// MergeUsage merges cumulative usage snapshots from a single stream without
// letting missing or placeholder zeros overwrite counts reported earlier.
func MergeUsage(previous *Usage, next Usage) Usage {
	hasReportedInfo := next.UsagePending != nil ||
		intVal(next.InputTokens) > 0 ||
		intVal(next.OutputTokens) > 0 ||
		intVal(next.CacheReadTokens) > 0 ||
		intVal(next.CacheWriteTokens) > 0 ||
		intVal(next.CacheWrite1hToken) > 0 ||
		intVal(next.ReasoningTokens) > 0 ||
		intVal(next.TotalTokens) > 0

	source := next.Source
	if previous != nil && previous.Source == UsageSourceEstimated && !hasReportedInfo {
		source = UsageSourceEstimated
	}

	var merged Usage
	if previous != nil {
		merged = Usage{
			Source:            source,
			ContextWindow:     cloneContextWindow(previous.ContextWindow),
			UsagePending:      cloneBoolPtr(previous.UsagePending),
			InputTokens:       cloneIntPtr(previous.InputTokens),
			OutputTokens:      cloneIntPtr(previous.OutputTokens),
			CacheReadTokens:   cloneIntPtr(previous.CacheReadTokens),
			CacheWriteTokens:  cloneIntPtr(previous.CacheWriteTokens),
			CacheWrite1hToken: cloneIntPtr(previous.CacheWrite1hToken),
			ReasoningTokens:   cloneIntPtr(previous.ReasoningTokens),
			TotalTokens:       cloneIntPtr(previous.TotalTokens),
			Raw:               previous.Raw,
		}
	} else {
		merged.Source = source
	}

	if next.ContextWindow != nil {
		merged.ContextWindow = cloneContextWindow(next.ContextWindow)
	}
	if next.Raw != nil {
		merged.Raw = next.Raw
	}

	previousIsReported := previous != nil &&
		previous.Source != UsageSourceEstimated &&
		(previous.UsagePending == nil || !*previous.UsagePending)
	if previousIsReported && next.UsagePending != nil && *next.UsagePending {
		return merged
	}

	if next.UsagePending != nil {
		merged.UsagePending = cloneBoolPtr(next.UsagePending)
	} else if merged.UsagePending != nil && *merged.UsagePending &&
		(next.InputTokens != nil || next.OutputTokens != nil) {
		merged.UsagePending = nil
	}

	pending := next.UsagePending != nil && *next.UsagePending
	mergeCount := func(dst **int, src *int) {
		if src != nil && (pending || *src > 0 || *dst == nil) {
			*dst = cloneIntPtr(src)
		}
	}

	mergeCount(&merged.InputTokens, next.InputTokens)
	mergeCount(&merged.OutputTokens, next.OutputTokens)
	mergeCount(&merged.CacheReadTokens, next.CacheReadTokens)
	mergeCount(&merged.CacheWriteTokens, next.CacheWriteTokens)
	mergeCount(&merged.CacheWrite1hToken, next.CacheWrite1hToken)
	mergeCount(&merged.ReasoningTokens, next.ReasoningTokens)
	mergeCount(&merged.TotalTokens, next.TotalTokens)

	return merged
}
