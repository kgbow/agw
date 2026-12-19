package configedit

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// TOMLKV is a key and its already-formatted TOML value literal (e.g. `"newapi"`).
type TOMLKV struct {
	Key   string
	Value string
}

// PatchTOML updates top-level scalar keys and merges (or appends) one [table]
// block while leaving all other keys, tables, and comments untouched.
// The resulting document is validated with go-toml/v2 before being written.
func PatchTOML(path string, top []TOMLKV, tableHeader string, tableKVs []TOMLKV) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		raw = nil
	} else if err != nil {
		return err
	}
	raw = bytes.TrimPrefix(raw, utf8BOM)

	crlf := bytes.Contains(raw, []byte("\r\n"))
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")

	var lines []string
	if len(text) > 0 {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}

	// 1. Patch top-level keys (everything before the first [table] header).
	lines = setTOMLTopLines(lines, top)

	// 2. Patch or append the target [tableHeader] block.
	if tableHeader != "" {
		lines = setTOMLTableLines(lines, tableHeader, tableKVs)
	}

	out := strings.Join(lines, "\n") + "\n"

	// Validate resulting TOML before touching disk.
	var check map[string]any
	if err := toml.Unmarshal([]byte(out), &check); err != nil {
		return fmt.Errorf("generated invalid TOML for %s: %w", path, err)
	}

	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return WriteAtomic(path, []byte(out), 0o600)
}

func isTableHeaderLine(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if len(t) < 3 || t[0] != '[' {
		return "", false
	}
	// Strip trailing inline comment outside quotes.
	end := -1
	inQuote := byte(0)
	for i := 1; i < len(t); i++ {
		c := t[i]
		if inQuote != 0 {
			if c == '\\' && inQuote == '"' && i+1 < len(t) {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == ']' {
			// Array-of-tables [[foo]] still starts a new section.
			if i+1 < len(t) && t[i+1] == ']' && t[1] == '[' {
				return "", true
			}
			end = i
			break
		}
	}
	if end < 0 {
		return "", false
	}
	rest := strings.TrimSpace(t[end+1:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	name := strings.TrimSpace(t[1:end])
	return normalizeTOMLHeader(name), true
}

func normalizeTOMLHeader(raw string) string {
	// Collapse spaces around dots for comparison, e.g. "model_providers . newapi" -> "model_providers.newapi"
	parts := strings.Split(raw, ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ".")
}

func tomlLineKey(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "[") {
		return "", false
	}
	idx := strings.IndexByte(t, '=')
	if idx <= 0 {
		return "", false
	}
	k := strings.TrimSpace(t[:idx])
	k = strings.Trim(k, `"'`)
	return k, true
}

func setTOMLTopLines(lines []string, kvs []TOMLKV) []string {
	if len(kvs) == 0 {
		return lines
	}
	firstTable := len(lines)
	for i, l := range lines {
		if _, ok := isTableHeaderLine(l); ok {
			firstTable = i
			break
		}
	}

	topPart := append([]string(nil), lines[:firstTable]...)
	rest := lines[firstTable:]

	for _, kv := range kvs {
		newLine := fmt.Sprintf("%s = %s", kv.Key, kv.Value)
		replaced := false
		for i, l := range topPart {
			if k, ok := tomlLineKey(l); ok && k == kv.Key {
				topPart[i] = newLine
				replaced = true
				break
			}
		}
		if !replaced {
			// Insert before trailing blank lines of the top section.
			insertAt := len(topPart)
			for insertAt > 0 && strings.TrimSpace(topPart[insertAt-1]) == "" {
				insertAt--
			}
			topPart = append(topPart[:insertAt], append([]string{newLine}, topPart[insertAt:]...)...)
		}
	}

	// Ensure a blank line separates top-level keys from the first table.
	if len(rest) > 0 && len(topPart) > 0 && strings.TrimSpace(topPart[len(topPart)-1]) != "" {
		topPart = append(topPart, "")
	}
	return append(topPart, rest...)
}

func setTOMLTableLines(lines []string, header string, kvs []TOMLKV) []string {
	target := normalizeTOMLHeader(header)
	block := make([]string, 0, len(kvs)+1)
	block = append(block, "["+header+"]")
	for _, kv := range kvs {
		block = append(block, fmt.Sprintf("%s = %s", kv.Key, kv.Value))
	}

	start := -1
	for i, l := range lines {
		if name, ok := isTableHeaderLine(l); ok && name == target {
			start = i
			break
		}
	}

	if start >= 0 {
		end := len(lines)
		for i := start + 1; i < len(lines); i++ {
			if _, ok := isTableHeaderLine(lines[i]); ok {
				end = i
				break
			}
		}
		// Preserve custom provider settings. The two auth modes are mutually exclusive.
		kept := []string{lines[start]}
		replace := map[string]bool{}
		for _, kv := range kvs {
			replace[kv.Key] = true
		}
		if replace["env_key"] || replace["experimental_bearer_token"] {
			replace["env_key"] = true
			replace["experimental_bearer_token"] = true
		}
		for _, line := range lines[start+1 : end] {
			if key, ok := tomlLineKey(line); ok && replace[key] {
				continue
			}
			kept = append(kept, line)
		}
		block = append(append(kept[:1:1], block[1:]...), kept[1:]...)
		out := make([]string, 0, len(lines)-end+start+len(block))
		out = append(out, lines[:start]...)
		out = append(out, block...)
		out = append(out, lines[end:]...)
		return out
	}

	// Append new table at the end.
	out := append([]string(nil), lines...)
	if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
		out = append(out, "")
	}
	out = append(out, block...)
	return out
}

// GetTOMLTop reads a top-level string value from a TOML file.
func GetTOMLTop(path, key string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	b = bytes.TrimPrefix(b, utf8BOM)
	var doc map[string]any
	if err := toml.Unmarshal(b, &doc); err != nil {
		return "", false
	}
	v, ok := doc[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// ListTOMLSubtables returns the immediate child keys of a top-level TOML map table
// (for example, prefix "model_providers" returns ["newapi", "company"]).
func ListTOMLSubtables(path, topTable string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	b = bytes.TrimPrefix(b, utf8BOM)
	var doc map[string]any
	if err := toml.Unmarshal(b, &doc); err != nil {
		return nil
	}
	sub, ok := doc[topTable].(map[string]any)
	if !ok || len(sub) == 0 {
		return nil
	}
	out := make([]string, 0, len(sub))
	for k := range sub {
		out = append(out, k)
	}
	// Sort for deterministic display.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// RemoveTOML deletes specified top-level keys and/or one [table] block from a TOML
// file while preserving comments and all unrelated sections.
// Returns changed=false if the file does not exist or none of the targets were present.
func RemoveTOML(path string, delTopKeys []string, delTableHeader string) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	raw = bytes.TrimPrefix(raw, utf8BOM)

	crlf := bytes.Contains(raw, []byte("\r\n"))
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return false, nil
	}

	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	changed := false

	// 1. Delete requested top-level keys (before the first [table] header).
	if len(delTopKeys) > 0 {
		firstTable := len(lines)
		for i, l := range lines {
			if _, ok := isTableHeaderLine(l); ok {
				firstTable = i
				break
			}
		}
		delSet := make(map[string]bool, len(delTopKeys))
		for _, k := range delTopKeys {
			delSet[k] = true
		}
		keptTop := make([]string, 0, firstTable)
		for _, l := range lines[:firstTable] {
			if k, ok := tomlLineKey(l); ok && delSet[k] {
				changed = true
				continue
			}
			keptTop = append(keptTop, l)
		}
		lines = append(keptTop, lines[firstTable:]...)
	}

	// 2. Delete requested [table] block (and any subtables like [model_providers.id.http_headers]).
	if delTableHeader != "" {
		target := normalizeTOMLHeader(delTableHeader)
		targetSubPrefix := target + "."
		var out []string
		skipping := false
		for _, l := range lines {
			if name, ok := isTableHeaderLine(l); ok {
				if name == target || strings.HasPrefix(name, targetSubPrefix) {
					skipping = true
					changed = true
					continue
				}
				skipping = false
			}
			if !skipping {
				out = append(out, l)
			}
		}
		lines = out
	}

	if !changed {
		return false, nil
	}

	// Collapse 3+ consecutive blank lines left behind by removal.
	cleaned := make([]string, 0, len(lines))
	blanks := 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			blanks++
			if blanks > 1 {
				continue
			}
		} else {
			blanks = 0
		}
		cleaned = append(cleaned, l)
	}
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[0]) == "" {
		cleaned = cleaned[1:]
	}
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}

	var out string
	if len(cleaned) > 0 {
		out = strings.Join(cleaned, "\n") + "\n"
	}

	var check map[string]any
	if err := toml.Unmarshal([]byte(out), &check); err != nil {
		return false, fmt.Errorf("generated invalid TOML after removal for %s: %w", path, err)
	}

	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return true, WriteAtomic(path, []byte(out), 0o600)
}
