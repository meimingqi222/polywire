package ir

import (
	"bytes"
	"encoding/json"
)

// Opt represents a three-state JSON field: unset, explicit null, or a concrete value.
// This avoids conflating Go zero values (0, "", false) with omitted or null fields.
type Opt[T any] struct {
	Set   bool
	Null  bool
	Value T
}

// Some constructs a present, non-null Opt[T].
func Some[T any](v T) Opt[T] {
	return Opt[T]{Set: true, Value: v}
}

// Null constructs a present, explicitly null Opt[T].
func Null[T any]() Opt[T] {
	return Opt[T]{Set: true, Null: true}
}

// Unset constructs an omitted Opt[T].
func Unset[T any]() Opt[T] {
	return Opt[T]{}
}

// IsValue reports whether the field is present and non-null.
func (o Opt[T]) IsValue() bool {
	return o.Set && !o.Null
}

// UnmarshalJSON distinguishes explicit JSON null from concrete values.
// Unset fields never have UnmarshalJSON invoked by encoding/json.
func (o *Opt[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.Null = true
		var zero T
		o.Value = zero
		return nil
	}
	o.Null = false
	return json.Unmarshal(trimmed, &o.Value)
}

// MarshalJSON emits JSON null when Null is true or marshals Value otherwise.
// Callers emitting structs should use custom marshaling or check o.Set before emitting.
func (o Opt[T]) MarshalJSON() ([]byte, error) {
	if !o.Set || o.Null {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}

// ExtraFields holds unknown JSON object members preserved across unmarshal/marshal cycles.
type ExtraFields map[string]json.RawMessage

// UnmarshalWithExtra decodes a JSON object into dst and stores any keys not in known into extra.
func UnmarshalWithExtra(data []byte, dst any, known map[string]struct{}, extra *ExtraFields) error {
	if err := json.Unmarshal(data, dst); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var unknowns ExtraFields
	for k, v := range raw {
		if _, ok := known[k]; !ok {
			if unknowns == nil {
				unknowns = make(ExtraFields)
			}
			unknowns[k] = v
		}
	}
	*extra = unknowns
	return nil
}

// MarshalWithExtra merges marshaled struct fields (which take precedence) with preserved extra keys.
func MarshalWithExtra(src any, extra ExtraFields) ([]byte, error) {
	base, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return base, nil
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(base, &merged); err != nil {
		return nil, err
	}
	if merged == nil {
		merged = make(map[string]json.RawMessage, len(extra))
	}
	for k, v := range extra {
		if _, exists := merged[k]; !exists {
			merged[k] = v
		}
	}
	return json.Marshal(merged)
}

// UnmarshalJSONString decodes raw strictly when it is a JSON string token (not null/array/object).
// This avoids Go's encoding/json pitfall where unmarshaling JSON null into a string silently succeeds.
func UnmarshalJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}
