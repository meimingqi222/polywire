package dispatch

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const maxUpstreamErrorSummaryBytes = 512

// SummarizeUpstreamErrorBody extracts a concise, human-readable message from an upstream
// error response. Providers use several shapes (OpenAI-style error.message, Anthropic
// error.message, CodeBuddy message/msg, plain text, etc.); preserving the message lets
// the gateway explain why a credential was cooled down instead of reporting a bare status.
func SummarizeUpstreamErrorBody(body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	if msg := extractJSONErrorMessage(trimmed); msg != "" {
		return truncateErrorSummary(msg)
	}
	return truncateErrorSummary(trimmed)
}

func extractJSONErrorMessage(raw string) string {
	var root any
	if json.Unmarshal([]byte(raw), &root) != nil {
		return ""
	}
	switch v := root.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if e, ok := v["error"]; ok {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return findErrorMessage(v, 0)
	case []any:
		for _, item := range v {
			if s := findErrorMessage(item, 0); s != "" {
				return s
			}
		}
	}
	return ""
}

func findErrorMessage(node any, depth int) string {
	if depth > 6 {
		return ""
	}
	obj, ok := node.(map[string]any)
	if !ok {
		return ""
	}
	// Prefer standard message fields over arbitrary nested values.
	for _, key := range []string{"message", "msg", "detail", "error_description", "errorMessage", "error_msg"} {
		v, exists := obj[key]
		if !exists {
			continue
		}
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case map[string]any:
			if s := findErrorMessage(t, depth+1); s != "" {
				return s
			}
		}
	}
	// Some providers wrap the useful message under "error" as an object.
	if e, ok := obj["error"]; ok {
		switch t := e.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case map[string]any:
			if s := findErrorMessage(t, depth+1); s != "" {
				return s
			}
		}
	}
	for _, child := range obj {
		if s := findErrorMessage(child, depth+1); s != "" {
			return s
		}
	}
	return ""
}

func truncateErrorSummary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxUpstreamErrorSummaryBytes {
		return s
	}
	b := []byte(s)
	cut := maxUpstreamErrorSummaryBytes
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return string(b[:cut]) + "…"
}
