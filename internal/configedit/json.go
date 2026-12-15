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
	if errors.Is(err, fs.ErrNotExist) || len(bytes.TrimSpace(raw)) == 0 {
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
		raw = plain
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
