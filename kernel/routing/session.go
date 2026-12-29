package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

var claudeSessionSuffix = regexp.MustCompile(`(?i)_session_([a-f0-9-]+)$`)

const responseContinuationPrefix = "responses:"

func ResponseContinuationSessionID(responseID string) string {
	if responseID == "" {
		return ""
	}
	return responseContinuationPrefix + responseID
}

func IsResponseContinuationSession(sessionID string) bool {
	return strings.HasPrefix(sessionID, responseContinuationPrefix)
}

type SessionIDs struct {
	PrimaryID  string
	FallbackID string
	TurnKey    string
}

type turn struct {
	Role   string
	Text   string
	IsTool bool
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:24]
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asArray(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func contentText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	parts := asArray(v)
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		m := asMap(part)
		if m == nil {
			continue
		}
		for _, key := range []string{"text", "input_text", "output_text"} {
			if s := asString(m[key]); s != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(s)
			}
		}
	}
	return b.String()
}

func toolish(m map[string]any) bool {
	for _, key := range []string{"tool_call_id", "tool_use_id"} {
		if asString(m[key]) != "" {
			return true
		}
	}
	role := strings.ToLower(asString(m["role"]))
	if role == "tool" || role == "function" {
		return true
	}
	for _, part := range asArray(m["content"]) {
		pm := asMap(part)
		if pm == nil {
			continue
		}
		typ := strings.ToLower(asString(pm["type"]))
		if strings.Contains(typ, "tool") {
			return true
		}
	}
	return false
}

func appendTurn(out []turn, role string, content any, isTool bool) []turn {
	text := contentText(content)
	if text == "" {
		return out
	}
	return append(out, turn{Role: strings.ToLower(role), Text: trunc(text, 2000), IsTool: isTool})
}

func extractTurns(payload map[string]any) []turn {
	out := make([]turn, 0)
	for _, key := range []string{"messages", "input"} {
		if key == "input" {
			if text := asString(payload[key]); text != "" {
				return appendTurn(out, "user", text, false)
			}
		}
		for _, item := range asArray(payload[key]) {
			m := asMap(item)
			if m == nil {
				continue
			}
			role := asString(m["role"])
			if role == "" {
				if typ := asString(m["type"]); strings.Contains(typ, "message") {
					role = "user"
				}
			}
			if role == "" {
				continue
			}
			out = appendTurn(out, role, m["content"], toolish(m))
		}
		if len(out) > 0 {
			return out
		}
	}
	for _, item := range asArray(payload["contents"]) {
		m := asMap(item)
		if m == nil {
			continue
		}
		role := asString(m["role"])
		if role == "model" {
			role = "assistant"
		}
		var parts []any
		for _, p := range asArray(m["parts"]) {
			if pm := asMap(p); pm != nil {
				parts = append(parts, map[string]any{"text": asString(pm["text"]), "type": func() string {
					if pm["functionResponse"] != nil || pm["functionCall"] != nil {
						return "tool_result"
					}
					return "text"
				}()})
			}
		}
		isTool := false
		for _, p := range asArray(m["parts"]) {
			pm := asMap(p)
			if pm != nil && (pm["functionResponse"] != nil || pm["functionCall"] != nil) {
				isTool = true
			}
		}
		out = appendTurn(out, role, parts, isTool)
	}
	return out
}

func systemPrompt(payload map[string]any, turns []turn) string {
	if s := asString(payload["instructions"]); s != "" {
		return trunc(s, 100)
	}
	switch sys := payload["system"].(type) {
	case string:
		return trunc(sys, 100)
	case []any:
		return trunc(contentText(sys), 100)
	}
	for _, t := range turns {
		if t.Role == "system" || t.Role == "developer" {
			return trunc(t.Text, 100)
		}
	}
	return ""
}

func conversationHash(payload map[string]any) (primary, fallback string) {
	turns := extractTurns(payload)
	if len(turns) == 0 {
		return "", ""
	}
	var firstUser, firstAssistant string
	for _, t := range turns {
		if firstUser == "" && t.Role == "user" && !t.IsTool {
			firstUser = t.Text
			continue
		}
		if firstUser != "" && t.Role == "assistant" {
			firstAssistant = t.Text
			break
		}
	}
	if firstUser == "" {
		return "", ""
	}
	base := systemPrompt(payload, turns) + "\n" + firstUser
	fallback = "polywire:conv:" + shortHash(base)
	if firstAssistant != "" {
		primary = "polywire:conv:" + shortHash(base+"\n"+firstAssistant)
	} else {
		primary = fallback
	}
	return primary, fallback
}

func turnHash(payload map[string]any) string {
	turns := extractTurns(payload)
	if len(turns) == 0 {
		return ""
	}
	lastUser := -1
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "user" && !turns[i].IsTool {
			lastUser = i
			break
		}
	}
	if lastUser < 0 {
		return ""
	}
	raw, err := json.Marshal(turns[:lastUser+1])
	if err != nil {
		return ""
	}
	return "polywire:turn:" + shortHash(trunc(string(raw), 4000)+"|latest:"+shortHash(turns[lastUser].Text))
}

func headerValue(headers http.Header, names ...string) string {
	if len(headers) == 0 {
		return ""
	}
	lower := make(map[string]string, len(headers))
	for k, vals := range headers {
		if len(vals) > 0 {
			lower[strings.ToLower(k)] = strings.TrimSpace(vals[0])
		}
	}
	for _, name := range names {
		if v := lower[strings.ToLower(name)]; v != "" {
			return v
		}
	}
	return ""
}

// ExtractSessionIDs finds stable conversation identity without using per-request trace IDs.
// Deliberately ignores x-client-request-id, which is usually unique per HTTP request.
func ExtractSessionIDs(headers http.Header, rawBody []byte) SessionIDs {
	if len(rawBody) == 0 {
		return SessionIDs{PrimaryID: headerValue(headers,
			"x-session-id", "session_id", "session-id", "x-claude-code-session-id",
			"x-antigravity-session-id", "x-windsurf-session-id", "x-grok-conv-id", "prompt_cache_key")}
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return SessionIDs{}
	}
	meta := asMap(payload["metadata"])
	userID := ""
	metadataUserID := asString(meta["user_id"])
	if match := claudeSessionSuffix.FindStringSubmatch(metadataUserID); len(match) == 2 {
		userID = match[1]
	} else if strings.HasPrefix(metadataUserID, "{") {
		var parsed struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(metadataUserID), &parsed) == nil {
			userID = strings.TrimSpace(parsed.SessionID)
		}
	}
	if userID == "" {
		userID = metadataUserID
	}
	primary := ""
	if v := asString(payload["previous_response_id"]); v != "" {
		primary = ResponseContinuationSessionID(v)
	}
	if primary == "" {
		primary = userID
	}
	if primary == "" {
		primary = headerValue(headers,
			"x-session-id", "session_id", "session-id", "x-claude-code-session-id",
			"x-antigravity-session-id", "x-windsurf-session-id", "x-grok-conv-id", "prompt_cache_key")
	}
	if primary == "" {
		primary = asString(payload["prompt_cache_key"])
	}
	if primary == "" {
		primary = asString(meta["prompt_cache_key"])
	}
	if primary == "" {
		if v := asString(payload["conversation_id"]); v != "" {
			primary = "conv:" + v
		}
	}
	var fallback string
	if primary == "" {
		primary, fallback = conversationHash(payload)
	}
	return SessionIDs{PrimaryID: primary, FallbackID: fallback, TurnKey: turnHash(payload)}
}
