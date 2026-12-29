package ir

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
)

// SanitizeID sanitizes tool call / block IDs to satisfy Anthropic's ^[a-zA-Z0-9_-]+$ constraint.
// Valid IDs are returned unchanged; invalid IDs have offending runes replaced with '_' plus
// a deterministic base36 hash suffix matching copilot-api's sanitizeId().
func SanitizeID(id string) string {
	if id == "" {
		return id
	}
	valid := true
	for i := 0; i < len(id); i++ {
		if !isValidIDByte(id[i]) {
			valid = false
			break
		}
	}
	if valid {
		return id
	}

	var b strings.Builder
	b.Grow(len(id) + 8)
	var acc uint32
	for _, r := range id {
		if r < 128 && isValidIDByte(byte(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		acc = (acc*31 + uint32(r)) & 0xfffffff
	}
	b.WriteByte('_')
	b.WriteString(strconv.FormatUint(uint64(acc), 36))
	result := b.String()

	if strings.Trim(result, "_") == "" {
		var rnd [6]byte
		_, _ = rand.Read(rnd[:])
		return "id_" + hex.EncodeToString(rnd[:])
	}
	return result
}

func isValidIDByte(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '-'
}

// ReadOpenAIServiceTier returns the canonical OpenAI service tier if valid, else "".
func ReadOpenAIServiceTier(value string) string {
	switch value {
	case "auto", "default", "flex", "fast", "priority", "ultrafast", "scale":
		return value
	default:
		return ""
	}
}

// ReadAnthropicServiceTier returns the canonical Anthropic service tier if valid, else "".
func ReadAnthropicServiceTier(value string) string {
	switch value {
	case "auto", "standard_only":
		return value
	default:
		return ""
	}
}

// EffortRank orders standard reasoning effort levels from weakest to strongest.
var EffortRank = []string{
	"none",
	"minimal",
	"low",
	"medium",
	"high",
	"xhigh",
	"max",
	"ultra",
}

// EffortRankIndex returns the index of level in EffortRank, or -1 if unknown.
func EffortRankIndex(level string) int {
	for i, candidate := range EffortRank {
		if candidate == level {
			return i
		}
	}
	return -1
}

// IsReasoningLevel reports whether level is a sendable reasoning effort tier (minimal..max).
func IsReasoningLevel(level string) bool {
	idx := EffortRankIndex(level)
	return idx > 0 && idx < len(EffortRank)-1
}

// NearestEffort finds the closest effort tier in levels to want.
// Ties prefer the stronger tier, and want is never clamped down to "none".
func NearestEffort(want string, levels []string) string {
	if len(levels) == 0 {
		return want
	}
	at := EffortRankIndex(want)
	if at < 0 {
		return want
	}
	for _, lv := range levels {
		if lv == want {
			return want
		}
	}

	best := want
	bestDist := len(EffortRank)
	for _, lv := range levels {
		idx := EffortRankIndex(lv)
		if idx < 0 || lv == "none" {
			continue
		}
		dist := idx - at
		if dist < 0 {
			dist = -dist
		}
		if dist < bestDist || (dist == bestDist && idx > at) {
			best = lv
			bestDist = dist
		}
	}
	return best
}

// LevelToBudget maps discrete effort levels to numeric thinking token budgets.
var LevelToBudget = map[string]int{
	"none":    0,
	"minimal": 512,
	"low":     1024,
	"medium":  8192,
	"high":    24576,
	"xhigh":   32768,
	"max":     32768,
}

// BudgetToLevel maps a numeric thinking budget to the nearest effort level.
func BudgetToLevel(budget int) string {
	switch {
	case budget < 0:
		return ""
	case budget == 0:
		return "none"
	case budget <= 512:
		return "minimal"
	case budget <= 1024:
		return "low"
	case budget <= 8192:
		return "medium"
	case budget <= 24576:
		return "high"
	default:
		return "xhigh"
	}
}
