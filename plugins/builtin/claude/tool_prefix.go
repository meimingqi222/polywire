package claude

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/meimingqi222/polywire/proto/wire"
)

var anthropicBuiltinToolNames = map[string]bool{
	"web_search":     true,
	"code_execution": true,
	"text_editor":    true,
	"computer":       true,
}

// ApplyToolPrefix unconditionally prepends `_` to non-builtin tool names (matching Claude Code wire behavior).
func ApplyToolPrefix(name string) string {
	if name == "" || anthropicBuiltinToolNames[strings.ToLower(name)] {
		return name
	}
	return "_" + name
}

// StripToolPrefix removes exactly one leading `_` prefix from a tool name.
func StripToolPrefix(name string) string {
	if strings.HasPrefix(name, "_") {
		return name[1:]
	}
	return name
}

// prefixRequestTools mutates tools[*].name, tool_choice.name, and historical assistant tool_use block names in payload.
func prefixRequestTools(payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// Built-in server tools declare a non-"custom" type (e.g. web_search_20250305)
			if t, _ := m["type"].(string); t != "" && t != "custom" {
				continue
			}
			if name, ok := m["name"].(string); ok && name != "" {
				m["name"] = ApplyToolPrefix(name)
			}
		}
	}
	if tc, ok := payload["tool_choice"].(map[string]any); ok {
		if name, ok := tc["name"].(string); ok && name != "" {
			tc["name"] = ApplyToolPrefix(name)
		}
	}
	if msgs, ok := payload["messages"].([]any); ok {
		for _, msg := range msgs {
			mm, ok := msg.(map[string]any)
			if !ok {
				continue
			}
			blocks, ok := mm["content"].([]any)
			if !ok {
				continue
			}
			for _, blk := range blocks {
				bm, ok := blk.(map[string]any)
				if !ok {
					continue
				}
				if bm["type"] == "tool_use" {
					if name, ok := bm["name"].(string); ok && name != "" {
						bm["name"] = ApplyToolPrefix(name)
					}
				}
			}
		}
	}
}

// stripResponseToolPrefixes strips one leading `_` from content[*].name on non-streaming Messages JSON responses.
func stripResponseToolPrefixes(body []byte) ([]byte, error) {
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		return body, nil
	}
	blocks, ok := top["content"].([]any)
	if !ok {
		return body, nil
	}
	changed := false
	for _, blk := range blocks {
		bm, ok := blk.(map[string]any)
		if !ok {
			continue
		}
		if bm["type"] == "tool_use" {
			if name, ok := bm["name"].(string); ok && strings.HasPrefix(name, "_") {
				bm["name"] = StripToolPrefix(name)
				changed = true
			}
		}
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(top)
}

// toolPrefixStripStreamTransformer strips one leading `_` from streaming SSE content_block_start tool_use names
// synchronously with zero goroutines.
type toolPrefixStripStreamTransformer struct{}

func (t *toolPrefixStripStreamTransformer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	if len(frame.Data) == 0 || !bytes.Contains(frame.Data, []byte(`"tool_use"`)) {
		return []wire.SSEFrame{frame}, nil
	}
	var ev map[string]any
	if err := json.Unmarshal(frame.Data, &ev); err != nil {
		return []wire.SSEFrame{frame}, nil
	}
	if ev["type"] == "content_block_start" {
		if cb, ok := ev["content_block"].(map[string]any); ok && cb["type"] == "tool_use" {
			if name, ok := cb["name"].(string); ok && strings.HasPrefix(name, "_") {
				cb["name"] = StripToolPrefix(name)
				if out, err := json.Marshal(ev); err == nil {
					frame.Data = out
				}
			}
		}
	}
	return []wire.SSEFrame{frame}, nil
}

func (t *toolPrefixStripStreamTransformer) Flush() ([]wire.SSEFrame, error) { return nil, nil }
