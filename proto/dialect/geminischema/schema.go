package geminischema

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/wire"
)

const PlaceholderReasonDescription = "Brief explanation of why this tool is being called."

// CleanOptions controls JSON Schema downgrade behavior for Gemini / Antigravity upstreams.
type CleanOptions struct {
	InlineLocalRefs           bool
	FlattenUnions             bool
	AddMissingArrayItems      bool
	AddEmptyObjectPlaceholder bool
	RemoveTitle               bool
	PreserveAdditionalFalse   bool
}

// DefaultGeminiOptions returns standard Gemini API schema cleaning options.
func DefaultGeminiOptions() CleanOptions {
	return CleanOptions{
		InlineLocalRefs:      true,
		FlattenUnions:        true,
		AddMissingArrayItems: true,
		RemoveTitle:          true,
	}
}

// AntigravityOptions returns strict Antigravity/Cloud Code Assist schema cleaning options.
func AntigravityOptions() CleanOptions {
	opts := DefaultGeminiOptions()
	opts.AddEmptyObjectPlaceholder = true
	return opts
}

var unsupportedKeywords = map[string]bool{
	"$schema":              true,
	"$defs":                true,
	"definitions":          true,
	"const":                true,
	"$ref":                 true,
	"$id":                  true,
	"additionalProperties": true,
	"propertyNames":        true,
	"patternProperties":    true,
	"if":                   true,
	"then":                 true,
	"else":                 true,
	"$comment":             true,
	"enumDescriptions":     true,
	"enumTitles":           true,
	"prefill":              true,
	"deprecated":           true,
	"encrypted":            true,
	"default":              true,
	"examples":             true,
	"minLength":            true,
	"maxLength":            true,
	"pattern":              true,
	"minimum":              true,
	"maximum":              true,
	"exclusiveMinimum":     true,
	"exclusiveMaximum":     true,
	"multipleOf":           true,
	"minItems":             true,
	"maxItems":             true,
	"uniqueItems":          true,
	"minProperties":        true,
	"maxProperties":        true,
	"not":                  true,
}

var constraintHintKeys = []string{
	"minLength", "maxLength", "pattern",
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minItems", "maxItems", "uniqueItems",
}

// Clean downgrades a JSON Schema map into a Gemini-compatible schema without mutating the input.
func Clean(input map[string]any, opts CleanOptions) map[string]any {
	if input == nil {
		return nil
	}
	root := deepCloneMap(input)
	defs := collectDefs(root)
	if opts.InlineLocalRefs && len(defs) > 0 {
		root = inlineRefs(root, defs, make(map[string]bool)).(map[string]any)
	}
	cleaned := cleanNode(root, opts, false)
	if m, ok := cleaned.(map[string]any); ok {
		return m
	}
	return root
}

func collectDefs(root map[string]any) map[string]map[string]any {
	defs := make(map[string]map[string]any)
	for _, key := range []string{"$defs", "definitions"} {
		if m, ok := root[key].(map[string]any); ok {
			for name, v := range m {
				if vm, ok := v.(map[string]any); ok {
					defs["#/"+key+"/"+name] = vm
				}
			}
		}
	}
	return defs
}

func inlineRefs(node any, defs map[string]map[string]any, visiting map[string]bool) any {
	switch x := node.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			if target, found := defs[ref]; found && !visiting[ref] {
				visiting[ref] = true
				resolved := inlineRefs(deepCloneMap(target), defs, visiting)
				delete(visiting, ref)
				if rm, ok := resolved.(map[string]any); ok {
					// Preserve sibling description if any
					if desc, ok := x["description"].(string); ok && desc != "" && rm["description"] == nil {
						rm["description"] = desc
					}
					return rm
				}
			}
		}
		out := make(map[string]any, len(x))
		for k, v := range x {
			if k == "$defs" || k == "definitions" {
				continue
			}
			out[k] = inlineRefs(v, defs, visiting)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = inlineRefs(item, defs, visiting)
		}
		return out
	default:
		return node
	}
}

func cleanNode(node any, opts CleanOptions, inPropsMap bool) any {
	switch x := node.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cleanNode(item, opts, false)
		}
		return out
	case map[string]any:
		if inPropsMap {
			out := make(map[string]any, len(x))
			for k, v := range x {
				out[k] = cleanNode(v, opts, false)
			}
			return out
		}
		return cleanSchemaObject(x, opts)
	default:
		return node
	}
}

func cleanSchemaObject(node map[string]any, opts CleanOptions) map[string]any {
	// 1. const -> enum
	if c, hasConst := node["const"]; hasConst {
		node["enum"] = []any{c}
		delete(node, "const")
	}

	// 2. Convert enum values to strings (Gemini requires string enum values)
	if enumSlice, ok := node["enum"].([]any); ok && len(enumSlice) > 0 {
		strEnums := make([]any, 0, len(enumSlice))
		for _, v := range enumSlice {
			strEnums = append(strEnums, fmt.Sprintf("%v", v))
		}
		node["enum"] = strEnums
		if node["type"] == nil {
			node["type"] = "string"
		}
	}

	// 3. Move constraint keywords into description hints before stripping
	var hints []string
	for _, k := range constraintHintKeys {
		if val, ok := node[k]; ok {
			hints = append(hints, fmt.Sprintf("%s=%v", k, val))
		}
	}
	if len(hints) > 0 {
		appendHint(node, "Constraints: "+strings.Join(hints, ", "))
	}

	// 4. Merge allOf branches
	if allOf, ok := node["allOf"].([]any); ok {
		for _, branch := range allOf {
			bm, ok := branch.(map[string]any)
			if !ok {
				continue
			}
			mergeSchemaInto(node, bm)
		}
		delete(node, "allOf")
	}

	// 5. Flatten anyOf / oneOf unions
	if opts.FlattenUnions {
		for _, uKey := range []string{"anyOf", "oneOf"} {
			if branches, ok := node[uKey].([]any); ok {
				flattenUnionInto(node, branches)
				delete(node, uKey)
			}
		}
	}

	// 6. Flatten type arrays e.g. ["string", "null"] -> type: "string", nullable: true
	if typeArr, ok := node["type"].([]any); ok {
		nullable := false
		chosen := ""
		for _, item := range typeArr {
			s, _ := item.(string)
			if s == "null" {
				nullable = true
			} else if chosen == "" && s != "" {
				chosen = s
			}
		}
		if chosen != "" {
			node["type"] = chosen
		} else {
			delete(node, "type")
		}
		if nullable {
			node["nullable"] = true
		}
	}

	// 7. Recurse into properties / items
	if props, ok := node["properties"].(map[string]any); ok {
		node["properties"] = cleanNode(props, opts, true)
	}
	if items, ok := node["items"]; ok {
		node["items"] = cleanNode(items, opts, false)
	} else if opts.AddMissingArrayItems && node["type"] == "array" {
		node["items"] = map[string]any{"type": "string"}
	}

	// 8. Strip unsupported keywords & x-* vendor keys
	for k := range node {
		if opts.PreserveAdditionalFalse && k == "additionalProperties" {
			if b, ok := node[k].(bool); ok && !b {
				continue
			}
		}
		if unsupportedKeywords[k] || strings.HasPrefix(k, "x-") || (opts.RemoveTitle && k == "title") {
			delete(node, k)
		}
	}

	// 9. Clean up required list against existing properties
	if reqRaw, ok := node["required"].([]any); ok {
		props, hasProps := node["properties"].(map[string]any)
		if !hasProps {
			delete(node, "required")
		} else {
			var valid []any
			for _, r := range reqRaw {
				if name, ok := r.(string); ok {
					if _, exists := props[name]; exists {
						valid = append(valid, name)
					}
				}
			}
			if len(valid) == 0 {
				delete(node, "required")
			} else {
				node["required"] = valid
			}
		}
	}

	// 10. Optional empty object placeholder
	if opts.AddEmptyObjectPlaceholder && node["type"] == "object" {
		props, _ := node["properties"].(map[string]any)
		if len(props) == 0 {
			node["properties"] = map[string]any{
				"reason": map[string]any{
					"type":        "string",
					"description": PlaceholderReasonDescription,
				},
			}
			node["required"] = []any{"reason"}
		}
	}

	return node
}

func appendHint(node map[string]any, hint string) {
	desc, _ := node["description"].(string)
	if desc == "" {
		node["description"] = hint
	} else {
		node["description"] = desc + " (" + hint + ")"
	}
}

func mergeSchemaInto(dst, src map[string]any) {
	if dst["type"] == nil && src["type"] != nil {
		dst["type"] = src["type"]
	}
	if srcProps, ok := src["properties"].(map[string]any); ok {
		dstProps, _ := dst["properties"].(map[string]any)
		if dstProps == nil {
			dstProps = make(map[string]any)
		}
		for k, v := range srcProps {
			dstProps[k] = v
		}
		dst["properties"] = dstProps
	}
	if srcReq, ok := src["required"].([]any); ok {
		dstReq, _ := dst["required"].([]any)
		seen := make(map[string]bool)
		for _, r := range dstReq {
			if s, ok := r.(string); ok {
				seen[s] = true
			}
		}
		for _, r := range srcReq {
			if s, ok := r.(string); ok && !seen[s] {
				dstReq = append(dstReq, s)
				seen[s] = true
			}
		}
		dst["required"] = dstReq
	}
}

func flattenUnionInto(dst map[string]any, branches []any) {
	var nonNull []map[string]any
	nullable := false
	for _, b := range branches {
		bm, ok := b.(map[string]any)
		if !ok {
			continue
		}
		if bm["type"] == "null" {
			nullable = true
			continue
		}
		nonNull = append(nonNull, bm)
	}
	if nullable {
		dst["nullable"] = true
	}
	if len(nonNull) == 0 {
		return
	}
	// Prefer the richest branch (object > array > first)
	chosen := nonNull[0]
	for _, bm := range nonNull[1:] {
		if bm["type"] == "object" && chosen["type"] != "object" {
			chosen = bm
		}
	}
	mergeSchemaInto(dst, chosen)
	for k, v := range chosen {
		if dst[k] == nil {
			dst[k] = v
		}
	}
}

func deepCloneMap(m map[string]any) map[string]any {
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// Dialect cleans tool parameter schemas and responseSchema on outbound Gemini requests.
type Dialect struct {
	Options CleanOptions
}

func NewDialect(opts CleanOptions) Dialect {
	return Dialect{Options: opts}
}

func (Dialect) Name() string { return "gemini-schema" }

func (Dialect) Traits() dialect.TranslationTraits { return dialect.TranslationTraits{} }

func (d Dialect) TransformRequest(_ dialect.Context, w ir.Wire, raw []byte) ([]byte, dialect.State, error) {
	if w != ir.WireGemini {
		return raw, nil, nil
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw, nil, err
	}
	if tools, ok := body["tools"].([]any); ok {
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			if decls, ok := tm["functionDeclarations"].([]any); ok {
				for _, fn := range decls {
					fm, ok := fn.(map[string]any)
					if !ok {
						continue
					}
					if params, ok := fm["parameters"].(map[string]any); ok {
						fm["parameters"] = Clean(params, d.Options)
					}
				}
			}
		}
	}
	if genCfg, ok := body["generationConfig"].(map[string]any); ok {
		if rs, ok := genCfg["responseSchema"].(map[string]any); ok {
			genCfg["responseSchema"] = Clean(rs, d.Options)
		}
	}
	out, err := json.Marshal(body)
	return out, nil, err
}

func (Dialect) TransformResult(_ dialect.State, _ ir.Wire, raw []byte) ([]byte, error) {
	return raw, nil
}

func (Dialect) WrapStream(_ dialect.State, _ ir.Wire) wire.StreamFrameTransformer {
	return dialect.PassThroughStreamTransformer{}
}
