package xai

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"regexp"
	"strings"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	maxEncryptedContentLength = 8 * 1024 * 1024
	minEncryptedContentBytes  = 32
	minEncryptedEntropyRatio  = 0.85
)

var (
	providerCachePrefixRe = regexp.MustCompile(`^(?:claude|anthropic|gemini|openai|codex)#`)
	standardBase64Re      = regexp.MustCompile(`^[A-Za-z0-9+/]+$`)
)

// NamespaceToolRef records the original namespace and short name of a flattened tool.
type NamespaceToolRef struct {
	Namespace string
	Name      string
}

type xaiState struct {
	namespaceRefs map[string]NamespaceToolRef
}

// Dialect implements xAI Responses sanitization and namespace tool flattening/restoration.
type Dialect struct {
	// SupportsReasoningEffort optionally decides whether a model accepts reasoning.effort.
	// When nil, reasoning.effort is preserved.
	SupportsReasoningEffort func(model string) bool
}

func New() Dialect { return Dialect{} }

func (Dialect) Name() string { return "xai" }

func (Dialect) Traits() dialect.TranslationTraits { return dialect.TranslationTraits{} }

// QualifyNamespaceToolName builds xAI's flattened qualified tool name (`<ns>__<name>`).
func QualifyNamespaceToolName(namespaceName, toolName string) string {
	ns := strings.TrimSpace(namespaceName)
	name := strings.TrimSpace(toolName)
	if ns == "" || name == "" || strings.HasPrefix(name, "mcp__") {
		return name
	}
	prefix := ns
	if !strings.HasSuffix(prefix, "__") {
		prefix += "__"
	}
	if strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

// IsValidEncryptedContent validates the transport shape and entropy of xAI encrypted reasoning/compaction blobs.
func IsValidEncryptedContent(value string) bool {
	if value == "" || value != strings.TrimSpace(value) {
		return false
	}
	if len(value) > maxEncryptedContentLength {
		return false
	}
	if strings.Contains(value, "=") || !standardBase64Re.MatchString(value) {
		return false
	}
	if len(value)%4 == 1 {
		return false
	}
	if strings.HasPrefix(value, "gAAAA") || providerCachePrefixRe.MatchString(value) {
		return false
	}
	if len(value) == 4340 || len(value) == 12946 {
		return false
	}
	decoded, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil || len(decoded) < minEncryptedContentBytes {
		return false
	}
	if base64.RawStdEncoding.EncodeToString(decoded) != value {
		return false
	}
	return byteEntropyRatio(decoded) >= minEncryptedEntropyRatio
}

func byteEntropyRatio(data []byte) float64 {
	var counts [256]uint32
	for _, b := range data {
		counts[b]++
	}
	n := float64(len(data))
	entropy := 0.0
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		entropy -= p * math.Log2(p)
	}
	maxSymbols := len(data)
	if maxSymbols > 256 {
		maxSymbols = 256
	}
	if maxSymbols <= 1 {
		return 0
	}
	return entropy / math.Log2(float64(maxSymbols))
}

func (d Dialect) TransformRequest(ctx dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireResponses {
		return raw, nil, nil
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw, nil, err
	}

	// stop is Chat Completions-only; xAI Responses rejects it.
	delete(body, "stop")

	// Strip reasoning.effort when the model does not support it
	model := ctx.Model
	if model == "" {
		model, _ = body["model"].(string)
	}
	if d.SupportsReasoningEffort != nil && !d.SupportsReasoningEffort(model) {
		if r, ok := body["reasoning"].(map[string]any); ok {
			delete(r, "effort")
			if len(r) == 0 {
				delete(body, "reasoning")
			}
		}
	}

	// Collect & flatten namespace tools
	refs := collectAndFlattenNamespaceTools(body)
	normalizeNamespaceToolChoice(body)
	normalizeInputNamespaceToolCalls(body)
	sanitizeInputReasoningItems(body)

	out, err := json.Marshal(body)
	return out, &xaiState{namespaceRefs: refs}, err
}

func (Dialect) TransformResult(state dialect.State, w ir.Wire, raw []byte) ([]byte, error) {
	if w != ir.WireResponses {
		return raw, nil
	}
	st, ok := state.(*xaiState)
	if !ok || st == nil || len(st.namespaceRefs) == 0 {
		return raw, nil
	}
	return restoreNamespaceInJSON(raw, st.namespaceRefs), nil
}

type xaiStreamRestorer struct {
	refs map[string]NamespaceToolRef
}

func (r xaiStreamRestorer) Transform(frame wire.SSEFrame) ([]wire.SSEFrame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) || len(r.refs) == 0 {
		return []wire.SSEFrame{frame}, nil
	}
	updated := restoreNamespaceInJSON(frame.Data, r.refs)
	return []wire.SSEFrame{{Event: frame.Event, Data: updated, ID: frame.ID}}, nil
}

func (xaiStreamRestorer) Flush() ([]wire.SSEFrame, error) { return nil, nil }

func (Dialect) WrapStream(state dialect.State, w ir.Wire) wire.StreamFrameTransformer {
	if w != ir.WireResponses {
		return dialect.PassThroughStreamTransformer{}
	}
	st, ok := state.(*xaiState)
	if !ok || st == nil || len(st.namespaceRefs) == 0 {
		return dialect.PassThroughStreamTransformer{}
	}
	return xaiStreamRestorer{refs: st.namespaceRefs}
}

func collectAndFlattenNamespaceTools(body map[string]any) map[string]NamespaceToolRef {
	refs := make(map[string]NamespaceToolRef)
	rawTools, ok := body["tools"].([]any)
	if !ok {
		return refs
	}
	flattened := make([]any, 0, len(rawTools))
	for _, entry := range rawTools {
		tm, ok := entry.(map[string]any)
		if !ok || tm["type"] != "namespace" {
			flattened = append(flattened, entry)
			continue
		}
		ns, _ := tm["name"].(string)
		nested, _ := tm["tools"].([]any)
		for _, nt := range nested {
			nm, ok := nt.(map[string]any)
			if !ok {
				continue
			}
			origName, _ := nm["name"].(string)
			qualified := QualifyNamespaceToolName(ns, origName)
			if qualified == "" {
				continue
			}
			refs[qualified] = NamespaceToolRef{Namespace: strings.TrimSpace(ns), Name: strings.TrimSpace(origName)}
			cp := make(map[string]any, len(nm))
			for k, v := range nm {
				cp[k] = v
			}
			cp["name"] = qualified
			flattened = append(flattened, cp)
		}
	}
	body["tools"] = flattened
	return refs
}

func normalizeNamespaceToolChoice(body map[string]any) {
	choice, ok := body["tool_choice"].(map[string]any)
	if !ok {
		return
	}
	qualify := func(entry map[string]any) {
		if entry["type"] != "function" && entry["type"] != "custom" {
			return
		}
		ns, _ := entry["namespace"].(string)
		name, _ := entry["name"].(string)
		if strings.TrimSpace(ns) == "" || strings.TrimSpace(name) == "" {
			return
		}
		entry["name"] = QualifyNamespaceToolName(ns, name)
		delete(entry, "namespace")
	}
	if choice["type"] == "function" || choice["type"] == "custom" {
		qualify(choice)
	} else if choice["type"] == "allowed_tools" {
		if tools, ok := choice["tools"].([]any); ok {
			for _, item := range tools {
				if m, ok := item.(map[string]any); ok {
					qualify(m)
				}
			}
		}
	}
}

func normalizeInputNamespaceToolCalls(body map[string]any) {
	items, ok := body["input"].([]any)
	if !ok {
		return
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok || (m["type"] != "function_call" && m["type"] != "custom_tool_call") {
			continue
		}
		ns, _ := m["namespace"].(string)
		name, _ := m["name"].(string)
		if strings.TrimSpace(ns) == "" || strings.TrimSpace(name) == "" {
			continue
		}
		m["name"] = QualifyNamespaceToolName(ns, name)
		delete(m, "namespace")
	}
}

func sanitizeInputReasoningItems(body map[string]any) {
	items, ok := body["input"].([]any)
	if !ok {
		return
	}
	sanitized := make([]any, 0, len(items))
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok || (m["type"] != "reasoning" && m["type"] != "compaction") {
			sanitized = append(sanitized, raw)
			continue
		}
		if m["type"] == "reasoning" && m["content"] == nil {
			delete(m, "content")
		}
		if enc, exists := m["encrypted_content"]; exists {
			if enc == nil && m["type"] == "reasoning" {
				delete(m, "encrypted_content")
			} else if encStr, ok := enc.(string); !ok || !IsValidEncryptedContent(encStr) {
				if m["type"] == "compaction" {
					continue
				}
				delete(m, "encrypted_content")
			}
		}
		// Merge adjacent pure summary-only reasoning items
		if len(sanitized) > 0 {
			if prev, ok := sanitized[len(sanitized)-1].(map[string]any); ok &&
				prev["type"] == "reasoning" && m["type"] == "reasoning" {
				prevSum, pok := prev["summary"].([]any)
				curSum, cok := m["summary"].([]any)
				if pok && cok && len(curSum) > 0 && onlyTypeAndSummary(m) {
					prev["summary"] = append(prevSum, curSum...)
					continue
				}
			}
		}
		sanitized = append(sanitized, m)
	}
	body["input"] = sanitized
}

func onlyTypeAndSummary(m map[string]any) bool {
	for k := range m {
		if k != "type" && k != "summary" {
			return false
		}
	}
	return true
}

func restoreNamespaceInJSON(raw []byte, refs map[string]NamespaceToolRef) []byte {
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return raw
	}
	restoreAt := func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok || (m["type"] != "function_call" && m["type"] != "custom_tool_call") {
			return false
		}
		name, _ := m["name"].(string)
		ref, ok := refs[strings.TrimSpace(name)]
		if !ok {
			return false
		}
		m["name"] = ref.Name
		m["namespace"] = ref.Namespace
		return true
	}

	changed := restoreAt(parsed["item"])
	if output, ok := parsed["output"].([]any); ok {
		for _, item := range output {
			if restoreAt(item) {
				changed = true
			}
		}
	}
	if resp, ok := parsed["response"].(map[string]any); ok {
		if output, ok := resp["output"].([]any); ok {
			for _, item := range output {
				if restoreAt(item) {
					changed = true
				}
			}
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return raw
	}
	return out
}
