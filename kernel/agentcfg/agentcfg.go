package agentcfg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Result describes what a write did.
type Result struct {
	Path       string `json:"path"`
	BackedUp   bool   `json:"backedUp"`
	BackupPath string `json:"backupPath,omitempty"`
	Changed    bool   `json:"changed"`
}

// JSONDocument keeps the raw JSON payload and edits only the small "env" object.
// All other top-level keys (including unknown ones) are preserved byte-for-byte.
type JSONDocument struct {
	raw []byte
}

func ParseJSON(raw []byte) (*JSONDocument, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return &JSONDocument{raw: []byte("{}")}, nil
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("invalid JSON config")
	}
	return &JSONDocument{raw: append([]byte(nil), raw...)}, nil
}

func (d *JSONDocument) Bytes() []byte { return append([]byte(nil), d.raw...) }

func (d *JSONDocument) GetEnvVar(key string) (string, bool) {
	var m struct {
		Env map[string]any `json:"env"`
	}
	if json.Unmarshal(d.raw, &m) != nil || m.Env == nil {
		return "", false
	}
	v, ok := m.Env[key].(string)
	return v, ok
}

func (d *JSONDocument) SetEnvVar(key, value string) error {
	// Find the top-level "env" object span, replace only that object.
	start, end, found := findObjectValue(d.raw, "env")
	var envMap map[string]any
	if found {
		if err := json.Unmarshal(d.raw[start:end], &envMap); err != nil {
			return err
		}
	}
	if envMap == nil {
		envMap = map[string]any{}
	}
	envMap[key] = value
	encoded, err := json.Marshal(envMap)
	if err != nil {
		return err
	}
	if found {
		out := make([]byte, 0, len(d.raw)-(end-start)+len(encoded))
		out = append(out, d.raw[:start]...)
		out = append(out, encoded...)
		out = append(out, d.raw[end:]...)
		d.raw = out
		return nil
	}
	// Insert "env" before the final closing brace.
	last := bytes.LastIndexByte(d.raw, '}')
	if last < 0 {
		return fmt.Errorf("invalid JSON config")
	}
	ks, _ := json.Marshal("env")
	insert := "\"" + string(ks[1:len(ks)-1]) + "\": " + string(encoded)
	content := bytes.TrimSpace(d.raw[:last])
	if len(content) <= 1 {
		insert = "\n  " + insert + "\n"
	} else {
		insert = ",\n  " + insert
	}
	out := make([]byte, 0, len(d.raw)+len(insert))
	out = append(out, d.raw[:last]...)
	out = append(out, insert...)
	out = append(out, d.raw[last:]...)
	d.raw = out
	return nil
}

func (d *JSONDocument) DeleteEnvVar(key string) error {
	start, end, found := findObjectValue(d.raw, "env")
	if !found {
		return nil
	}
	var envMap map[string]any
	if err := json.Unmarshal(d.raw[start:end], &envMap); err != nil {
		return err
	}
	if _, ok := envMap[key]; !ok {
		return nil
	}
	delete(envMap, key)
	encoded, err := json.Marshal(envMap)
	if err != nil {
		return err
	}
	out := make([]byte, 0, len(d.raw)-(end-start)+len(encoded))
	out = append(out, d.raw[:start]...)
	out = append(out, encoded...)
	out = append(out, d.raw[end:]...)
	d.raw = out
	return nil
}

// findObjectValue locates the value span of a top-level object key in a JSON document.
func findObjectValue(raw []byte, key string) (int, int, bool) {
	needle := "\"" + key + "\""
	depth := 0
	inString, escaped := false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			if depth == 1 && bytes.HasPrefix(raw[i:], []byte(needle)) {
				j := i + len(needle)
				for j < len(raw) && isWS(raw[j]) {
					j++
				}
				if j < len(raw) && raw[j] == ':' {
					j++
					for j < len(raw) && isWS(raw[j]) {
						j++
					}
					if j < len(raw) && raw[j] == '{' {
						end, ok := objectEnd(raw, j)
						if ok {
							return j, end, true
						}
					}
				}
			}
			continue
		}
		switch c {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}
	return 0, 0, false
}

func isWS(b byte) bool { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }

func objectEnd(raw []byte, start int) (int, bool) {
	depth, inString, escaped := 0, false, false
	for i := start; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

// WriteAtomic backs up an existing file once (timestamped) and replaces it atomically.
func WriteAtomic(path string, content []byte) (Result, error) {
	res := Result{Path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return res, err
	}
	if existing, err := os.ReadFile(path); err == nil {
		if bytes.Equal(existing, content) {
			return res, nil
		}
		sum := sha256.Sum256(existing)
		backup := fmt.Sprintf("%s.bak-polywire-%s-%s", path, time.Now().Format("20060102-150405"), hex.EncodeToString(sum[:4]))
		if err := os.WriteFile(backup, existing, 0o600); err != nil {
			return res, fmt.Errorf("backup %s: %w", path, err)
		}
		res.BackedUp, res.BackupPath = true, backup
	} else if !os.IsNotExist(err) {
		return res, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".polywire-cfg-*")
	if err != nil {
		return res, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return res, err
	}
	if err := tmp.Close(); err != nil {
		return res, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return res, err
	}
	res.Changed = true
	return res, nil
}

// UpsertTOMLSection sets key = "value" inside [section] of a TOML config,
// preserving comments, unrelated sections, and key order.
func isTOMLSectionHeader(trimmed string) bool {
	return strings.HasPrefix(trimmed, "[") // [table] and [[array-of-tables]]
}

func UpsertTOMLSection(raw []byte, section, key, value string) ([]byte, bool, error) {
	enc, err := json.Marshal(value)
	if err != nil {
		return nil, false, err
	}
	return UpsertTOMLSectionLiteral(raw, section, key, string(enc))
}

// UpsertTOMLSectionLiteral is UpsertTOMLSection for an already-encoded TOML
// scalar or array literal.
func UpsertTOMLSectionLiteral(raw []byte, section, key, enc string) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	prefix := strings.ReplaceAll(key+"=", " ", "")
	findKey := func(from, to int) (int, bool) {
		for i := from; i < to; i++ {
			trim := strings.TrimSpace(lines[i])
			if trim == "" || strings.HasPrefix(trim, "#") {
				continue
			}
			if strings.HasPrefix(strings.ReplaceAll(trim, " ", ""), prefix) {
				return i, true
			}
		}
		return -1, false
	}
	replaceLine := func(i int) ([]byte, bool) {
		indent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
		replacement := indent + key + " = " + enc
		if lines[i] == replacement {
			return raw, false
		}
		lines[i] = replacement
		return []byte(strings.Join(lines, "\n")), true
	}

	// Empty section means top-level keys (before the first [table] header).
	if section == "" {
		firstHeader := len(lines)
		for i, line := range lines {
			if isTOMLSectionHeader(strings.TrimSpace(line)) {
				firstHeader = i
				break
			}
		}
		if idx, ok := findKey(0, firstHeader); ok {
			out, changed := replaceLine(idx)
			return out, changed, nil
		}
		insertAt := firstHeader
		for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		updated := append([]string(nil), lines[:insertAt]...)
		updated = append(updated, key+" = "+enc)
		if insertAt < len(lines) && strings.TrimSpace(lines[insertAt]) != "" {
			updated = append(updated, "")
		}
		updated = append(updated, lines[insertAt:]...)
		return []byte(strings.Join(updated, "\n")), true, nil
	}

	header := "[" + section + "]"
	secStart, secEnd := -1, len(lines)
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == header || strings.HasPrefix(trim, header+" #") {
			secStart = i
			continue
		}
		if secStart >= 0 && isTOMLSectionHeader(trim) {
			secEnd = i
			break
		}
	}
	if secStart >= 0 {
		if idx, ok := findKey(secStart+1, secEnd); ok {
			out, changed := replaceLine(idx)
			return out, changed, nil
		}
		insertAt := secEnd
		for insertAt > secStart+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		updated := append([]string(nil), lines[:insertAt]...)
		updated = append(updated, key+" = "+enc)
		updated = append(updated, lines[insertAt:]...)
		return []byte(strings.Join(updated, "\n")), true, nil
	}
	block := "\n" + header + "\n" + key + " = " + enc + "\n"
	return append(append([]byte(nil), raw...), []byte(block)...), true, nil
}
