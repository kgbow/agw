package configedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/jsonc"
	"github.com/tidwall/pretty"
	"github.com/tidwall/sjson"
)

// KV represents one dot-separated JSON key path and its replacement value.
type KV struct {
	Path  string
	Value any
}

var utf8BOM = []byte("\xef\xbb\xbf")

// EscapeJSONKey escapes a single key segment for sjson/gjson dot paths.
func EscapeJSONKey(k string) string {
	r := strings.NewReplacer(`\`, `\\`, `.`, `\.`, `:`, `\:`, `*`, `\*`, `?`, `\?`)
	return r.Replace(k)
}

// ReadJSONRaw reads a JSON/JSONC file and returns plain JSON bytes suitable for gjson.
func ReadJSONRaw(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	b = bytes.TrimPrefix(b, utf8BOM)
	if len(bytes.TrimSpace(b)) == 0 {
		return []byte("{}"), true, nil
	}
	plain := jsonc.ToJSON(b)
	return plain, true, nil
}

// GetJSON reads a dot-separated path as string from a JSON/JSONC file.
func GetJSON(path, keyPath string) (string, bool) {
	raw, exists, err := ReadJSONRaw(path)
	if err != nil || !exists {
		return "", false
	}
	res := gjson.GetBytes(raw, keyPath)
	if !res.Exists() {
		return "", false
	}
	return res.String(), true
}

// HasJSON reports whether keyPath exists in a JSON/JSONC file.
func HasJSON(path, keyPath string) bool {
	raw, exists, err := ReadJSONRaw(path)
	if err != nil || !exists {
		return false
	}
	return gjson.GetBytes(raw, keyPath).Exists()
}

// ListJSONObjectKeys returns the child keys of a JSON object at keyPath in file order.
func ListJSONObjectKeys(path, keyPath string) []string {
	raw, exists, err := ReadJSONRaw(path)
	if err != nil || !exists {
		return nil
	}
	var target gjson.Result
	if keyPath == "" {
		target = gjson.ParseBytes(raw)
	} else {
		target = gjson.GetBytes(raw, keyPath)
	}
	if !target.Exists() || !target.IsObject() {
		return nil
	}
	var keys []string
	target.ForEach(func(key, _ gjson.Result) bool {
		if k := key.String(); k != "" {
			keys = append(keys, k)
		}
		return true
	})
	return keys
}

// PatchJSON updates and deletes specific paths in a JSON/JSONC file while
// keeping unrelated keys intact, then formats cleanly and writes atomically.
func PatchJSON(path string, set []KV, del []string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(bytes.TrimSpace(raw)) == 0) {
		raw = []byte("{}\n")
	} else if err != nil {
		return err
	}

	raw = bytes.TrimPrefix(raw, utf8BOM)
	if !json.Valid(raw) {
		plain := jsonc.ToJSON(raw)
		if !json.Valid(plain) {
			return fmt.Errorf("%s is not valid JSON/JSONC", path)
		}
		return patchCommented(path, raw, set, del)
	}

	if !gjson.ParseBytes(raw).IsObject() {
		return fmt.Errorf("%s must contain an object", path)
	}
	for _, k := range del {
		raw, err = sjson.DeleteBytes(raw, k)
		if err != nil {
			return fmt.Errorf("delete %s in %s: %w", k, path, err)
		}
	}

	opts := &sjson.Options{Optimistic: true, ReplaceInPlace: false}
	for _, kv := range set {
		raw, err = sjson.SetBytesOptions(raw, kv.Path, kv.Value, opts)
		if err != nil {
			return fmt.Errorf("set %s in %s: %w", kv.Path, path, err)
		}
	}

	formatted := pretty.PrettyOptions(raw, &pretty.Options{
		Width:    0,
		Prefix:   "",
		Indent:   "  ",
		SortKeys: false,
	})
	if !json.Valid(formatted) {
		return fmt.Errorf("refusing to write invalid JSON to %s", path)
	}
	if !bytes.HasSuffix(formatted, []byte("\n")) {
		formatted = append(formatted, '\n')
	}
	return WriteAtomic(path, formatted, 0o600)
}

// jsonc.ToJSON preserves offsets. Splice just the changed member into the
// original buffer, retaining comments, trailing commas and sibling formatting.
func patchCommented(path string, raw []byte, set []KV, del []string) error {
	for _, key := range del {
		set = append(set, KV{Path: key})
	}
	for _, kv := range set {
		plain := jsonc.ToJSON(raw)
		obj := gjson.ParseBytes(plain)
		key := kv.Path
		if i := strings.LastIndexByte(key, '.'); i >= 0 {
			parent := key[:i]
			key = key[i+1:]
			obj = gjson.GetBytes(plain, parent)
			if !obj.Exists() {
				if kv.Value == nil {
					continue
				}
				obj = gjson.ParseBytes(plain)
				nested, err := sjson.Set("{}", kv.Path, kv.Value)
				if err != nil {
					return err
				}
				key = strings.Split(kv.Path, ".")[0]
				kv.Value = json.RawMessage(gjson.Get(nested, key).Raw)
			}
		}
		if !obj.IsObject() {
			return fmt.Errorf("%s: expected object for %s", path, kv.Path)
		}
		var k, v gjson.Result
		count := 0
		obj.ForEach(func(a, b gjson.Result) bool {
			count++
			if a.String() == key {
				k = a
				v = b
			}
			return true
		})
		if kv.Value == nil {
			if !v.Exists() {
				continue
			}
			start, end := k.Index, v.Index+len(v.Raw)
			// Remove one separator, leaving any intervening comments intact.
			next := end
			for next < len(plain) && plain[next] <= ' ' {
				next++
			}
			if next < len(plain) && plain[next] == ',' {
				raw[next] = ' '
			} else if count > 1 {
				for j := start - 1; j >= 0; j-- {
					if plain[j] == ',' {
						raw[j] = ' '
						break
					}
				}
			} else {
				// The only member may have a trailing comma (masked by ToJSON).
				for j := end; j < next; j++ {
					if raw[j] == ',' {
						raw[j] = ' '
					}
				}
			}
			raw = append(raw[:start], raw[end:]...)
			continue
		}
		value, err := json.MarshalIndent(kv.Value, "  ", "  ")
		if err != nil {
			return err
		}
		if v.Exists() {
			if v.IsObject() && len(value) > 0 && value[0] == '{' {
				value = preserveMembers(raw[v.Index:v.Index+len(v.Raw)], value)
			}
			raw = append(append(raw[:v.Index:v.Index], value...), raw[v.Index+len(v.Raw):]...)
		} else {
			pos := obj.Index + 1
			name, _ := json.Marshal(key)
			insert := append([]byte("\n  "+string(name)+": "), value...)
			if count > 0 {
				insert = append(insert, ',')
			}
			raw = append(append(raw[:pos:pos], insert...), raw[pos:]...)
		}
	}
	if !json.Valid(jsonc.ToJSON(raw)) {
		return fmt.Errorf("refusing to write invalid JSONC to %s", path)
	}
	return WriteAtomic(path, raw, 0600)
}

// Reuse member spans when a merged provider is serialized. Matching objects
// retain nested comments even if sibling values change.
func preserveMembers(raw, value []byte) []byte {
	old := gjson.ParseBytes(jsonc.ToJSON(raw))
	next := gjson.ParseBytes(value)
	incoming := next.Map()
	type span struct {
		start, end int
		data       []byte
	}
	var edits []span
	missing := false
	old.ForEach(func(k, v gjson.Result) bool {
		n, ok := incoming[k.String()]
		if !ok {
			missing = true
			return false
		}
		delete(incoming, k.String())
		data := []byte(n.Raw)
		if v.IsObject() && n.IsObject() {
			data = preserveMembers(raw[v.Index:v.Index+len(v.Raw)], data)
		}
		edits = append(edits, span{v.Index, v.Index + len(v.Raw), data})
		return true
	})
	if missing {
		return value
	}
	var out bytes.Buffer
	out.WriteByte('{')
	if len(incoming) > 0 {
		// gjson.Result is not the wire representation. Use the original JSON.
		members := map[string]json.RawMessage{}
		for k, v := range incoming {
			members[k] = json.RawMessage(v.Raw)
		}
		additions, _ := json.MarshalIndent(members, "  ", "  ")
		out.Write(bytes.TrimRight(additions[1:len(additions)-1], " \n"))
		if len(edits) > 0 {
			out.WriteByte(',')
		}
	}
	pos := 1
	for _, edit := range edits {
		out.Write(raw[pos:edit.start])
		out.Write(edit.data)
		pos = edit.end
	}
	out.Write(raw[pos:])
	return out.Bytes()
}
