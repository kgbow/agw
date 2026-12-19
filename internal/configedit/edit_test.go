package configedit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestPatchJSONPreservesKeysAndHandlesJSONC(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "opencode.jsonc")
	initial := `{
  // user comment
  "theme": "dark",
  "obsolete": "remove-me",
}
`
	if err := os.WriteFile(p, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	err := PatchJSON(p,
		[]KV{
			{Path: "model", Value: "newapi/claude-sonnet-4-5"},
			{Path: "provider.newapi", Value: map[string]any{"name": "newapi"}},
		},
		[]string{"obsolete"},
	)
	if err != nil {
		t.Fatalf("PatchJSON failed: %v", err)
	}

	if v, ok := GetJSON(p, "theme"); !ok || v != "dark" {
		t.Errorf("theme lost: ok=%v v=%q", ok, v)
	}
	if _, ok := GetJSON(p, "obsolete"); ok {
		t.Errorf("obsolete should have been deleted")
	}
	if v, ok := GetJSON(p, "model"); !ok || v != "newapi/claude-sonnet-4-5" {
		t.Errorf("model mismatch: ok=%v v=%q", ok, v)
	}
}

func TestPatchTOMLPreservesCommentsAndOtherTables(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	initial := `# User codex config
model = "old-model"
approval_policy = "on-request"

[projects."/srv/app"]
trust_level = "trusted"

[model_providers.newapi]
name = "newapi"
base_url = "https://old.example.com/v1"
wire_api = "responses"

[mcp_servers.fs]
command = "npx"
`
	if err := os.WriteFile(p, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	err := PatchTOML(p,
		[]TOMLKV{
			{Key: "model_provider", Value: `"newapi"`},
			{Key: "model", Value: `"gpt-5.3-codex"`},
		},
		"model_providers.newapi",
		[]TOMLKV{
			{Key: "name", Value: `"newapi"`},
			{Key: "base_url", Value: `"https://api.example.com/v1"`},
			{Key: "wire_api", Value: `"responses"`},
			{Key: "env_key", Value: `"NEWAPI_API_KEY"`},
		},
	)
	if err != nil {
		t.Fatalf("PatchTOML failed: %v", err)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{
		"# User codex config",
		`approval_policy = "on-request"`,
		`[projects."/srv/app"]`,
		`[mcp_servers.fs]`,
		`env_key = "NEWAPI_API_KEY"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("expected %q in output:\n%s", want, s)
		}
	}

	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid TOML: %v\n%s", err, s)
	}
	if parsed["model"] != "gpt-5.3-codex" || parsed["model_provider"] != "newapi" {
		t.Errorf("unexpected top keys: %+v", parsed)
	}
}

func TestBackupAndRestore(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")
	existing := filepath.Join(dir, "settings.json")
	createdLater := filepath.Join(dir, "models.json")

	if err := os.WriteFile(existing, []byte(`{"orig":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := BackupFiles([]string{existing, createdLater}, backupRoot, "pi"); err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}

	// Simulate edits after backup.
	_ = os.WriteFile(existing, []byte(`{"orig":false}`), 0o600)
	_ = os.WriteFile(createdLater, []byte(`{"new":true}`), 0o600)

	if _, _, err := RestoreLatest(backupRoot, "pi"); err != nil {
		t.Fatalf("RestoreLatest: %v", err)
	}

	got, err := os.ReadFile(existing)
	if err != nil || string(got) != `{"orig":true}` {
		t.Errorf("existing file not restored: got=%q err=%v", string(got), err)
	}
	if _, err := os.Stat(createdLater); !os.IsNotExist(err) {
		t.Errorf("newly created file should have been removed on restore")
	}
}

func TestJSONCNestedComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.jsonc")
	original := `// header
{
  "provider": {
    "demo": {
      // custom options
      "options": {"timeout": 30, /* leave this */ "apiKey":"old",},
      "models": {"model.a":{"name":"X"}},
    },
  },
  // retain this setting
  "other":true,
}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	model := map[string]any{"name": "X"}
	block := map[string]any{"models": map[string]any{"model.a": model, "model.b": model}, "options": map[string]any{"timeout": 30, "apiKey": "new"}, "npm": "example"}
	if err := PatchJSON(path, []KV{{Path: "provider.demo", Value: block}, {Path: "model", Value: "demo/model.b"}}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	for _, want := range []string{"// header", "// custom options", "/* leave this */", "// retain this setting", "model.b"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("%s lost: %s", want, got)
		}
	}
	if v, _ := GetJSON(path, "provider.demo.options.apiKey"); v != "new" {
		t.Error("key not updated")
	}
	if err := PatchJSON(path, nil, []string{"provider.demo", "model"}); err != nil {
		t.Fatal(err)
	}
	if HasJSON(path, "model") || !HasJSON(path, "other") {
		t.Error("incorrect deletion")
	}
}
