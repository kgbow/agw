package adapter

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/tidwall/gjson"

	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

func TestOpenCodeMultiProviderRemove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home := t.TempDir()
	cat := catalog.Default("")
	oc := OpenCode{}

	claude := gateway.BuildModel("claude-opus-4-6", "anthropic", nil, cat)
	gpt5 := gateway.BuildModel("gpt-5.3-codex", "openai", nil, cat)

	// Wire two different gateways: gw1 and gw2 (gw2 becomes active default).
	if err := oc.Apply(home, ApplySpec{
		ProviderID: "gw1", BaseURL: "https://gw1.example.com", APIKey: "sk-1", Primary: claude,
	}); err != nil {
		t.Fatal(err)
	}
	if err := oc.Apply(home, ApplySpec{
		ProviderID: "gw2", BaseURL: "https://gw2.example.com", APIKey: "sk-2", Primary: gpt5,
	}); err != nil {
		t.Fatal(err)
	}

	provs := oc.ConfiguredProviders(home)
	if !slices.Contains(provs, "gw1") || !slices.Contains(provs, "gw2") {
		t.Fatalf("expected [gw1 gw2], got %v", provs)
	}

	// 1. Remove gw1: gw2 and active model ("gw2/gpt-5.3-codex") must stay intact.
	removed, _, err := oc.Remove(home, RemoveSpec{ProviderID: "gw1"})
	if err != nil || !removed {
		t.Fatalf("Remove gw1: removed=%v err=%v", removed, err)
	}
	p := filepath.Join(home, ".config", "opencode", "opencode.json")
	if configedit.HasJSON(p, "provider.gw1") {
		t.Errorf("provider.gw1 should be gone")
	}
	if !configedit.HasJSON(p, "provider.gw2") {
		t.Errorf("provider.gw2 should remain")
	}
	if m, _ := configedit.GetJSON(p, "model"); m != "gw2/gpt-5.3-codex" {
		t.Errorf("active model should stay gw2/gpt-5.3-codex, got %q", m)
	}

	// 2. Remove gw2 (the active default): both provider.gw2 and top-level model must be cleared.
	removed, _, err = oc.Remove(home, RemoveSpec{ProviderID: "gw2"})
	if err != nil || !removed {
		t.Fatalf("Remove gw2: removed=%v err=%v", removed, err)
	}
	if configedit.HasJSON(p, "provider.gw2") || configedit.HasJSON(p, "model") {
		t.Errorf("provider.gw2 and model should both be cleared")
	}
}

func TestPiMultiProviderRemove(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	cat := catalog.Default("")
	pi := Pi{}
	piDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "settings.json"), []byte(`{
  "enabledModels": ["other/keep-me"]
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	claude := gateway.BuildModel("claude-opus-4-6", "anthropic", nil, cat)
	gpt5 := gateway.BuildModel("gpt-5.3-codex", "openai", nil, cat)

	if err := pi.Apply(home, ApplySpec{
		ProviderID: "gw1", BaseURL: "https://gw1.example.com", APIKey: "sk-1", Primary: claude,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pi.Apply(home, ApplySpec{
		ProviderID: "gw2", BaseURL: "https://gw2.example.com", APIKey: "sk-2", Primary: gpt5,
	}); err != nil {
		t.Fatal(err)
	}

	// Remove gw1 (inactive): providers.gw1 and gw1/* in enabledModels go; gw2 stays default.
	removed, _, err := pi.Remove(home, RemoveSpec{ProviderID: "gw1"})
	if err != nil || !removed {
		t.Fatalf("Remove gw1: removed=%v err=%v", removed, err)
	}
	modelsPath := filepath.Join(piDir, "models.json")
	settingsPath := filepath.Join(piDir, "settings.json")

	if configedit.HasJSON(modelsPath, "providers.gw1") {
		t.Errorf("providers.gw1 should be gone")
	}
	if !configedit.HasJSON(modelsPath, "providers.gw2") {
		t.Errorf("providers.gw2 should remain")
	}
	if dp, _ := configedit.GetJSON(settingsPath, "defaultProvider"); dp != "gw2" {
		t.Errorf("defaultProvider = %q, want gw2", dp)
	}
	sRaw, _ := os.ReadFile(settingsPath)
	em := gjson.GetBytes(sRaw, "enabledModels").Array()
	if len(em) != 2 || em[0].String() != "other/keep-me" || em[1].String() != "gw2/gpt-5.3-codex" {
		t.Errorf("unexpected enabledModels after gw1 removal: %s", gjson.GetBytes(sRaw, "enabledModels").Raw)
	}

	// Remove gw2 (active): defaultProvider & defaultModel cleared, other/keep-me still kept.
	removed, _, err = pi.Remove(home, RemoveSpec{ProviderID: "gw2"})
	if err != nil || !removed {
		t.Fatalf("Remove gw2: removed=%v err=%v", removed, err)
	}
	if configedit.HasJSON(settingsPath, "defaultProvider") || configedit.HasJSON(settingsPath, "defaultModel") {
		t.Errorf("defaultProvider/defaultModel should be cleared when active provider is removed")
	}
}

func TestCodexMultiProviderRemove(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	cat := catalog.Default("")
	c := Codex{}

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(codexDir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(`# Keep comment
approval_policy = "on-request"

[projects."/srv/work"]
trust_level = "trusted"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	gpt5 := gateway.BuildModel("gpt-5.3-codex", "openai", nil, cat)
	if err := c.Apply(home, ApplySpec{ProviderID: "gw1", BaseURL: "https://gw1.example.com", APIKey: "sk-1", Primary: gpt5}); err != nil {
		t.Fatal(err)
	}
	if err := c.Apply(home, ApplySpec{ProviderID: "gw2", BaseURL: "https://gw2.example.com", APIKey: "sk-2", Primary: gpt5}); err != nil {
		t.Fatal(err)
	}

	// Remove gw1 (inactive) -> gw2 stays active.
	removed, _, err := c.Remove(home, RemoveSpec{ProviderID: "gw1"})
	if err != nil || !removed {
		t.Fatalf("Remove gw1: removed=%v err=%v", removed, err)
	}
	if mp, _ := configedit.GetTOMLTop(cfgPath, "model_provider"); mp != "gw2" {
		t.Errorf("model_provider = %q, want gw2", mp)
	}

	// Remove gw2 (active) -> [model_providers.gw2], model_provider, and model all removed; projects table survives!
	removed, _, err = c.Remove(home, RemoveSpec{ProviderID: "gw2"})
	if err != nil || !removed {
		t.Fatalf("Remove gw2: removed=%v err=%v", removed, err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid TOML after remove: %v\n%s", err, string(raw))
	}
	if _, has := doc["model_provider"]; has {
		t.Errorf("model_provider should have been removed to prevent Codex startup failure")
	}
	if doc["approval_policy"] != "on-request" || doc["projects"] == nil {
		t.Errorf("unrelated Codex settings lost: %+v", doc)
	}
}

func TestClaudeConditionalAndDirectRemove(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	cat := catalog.Default("")
	cl := Claude{}

	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"permissions":{"defaultMode":"plan"},"env":{"MY_VAR":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	m := gateway.BuildModel("claude-opus-4-6", "anthropic", nil, cat)
	if err := cl.Apply(home, ApplySpec{ProviderID: "gw1", BaseURL: "https://gw1.example.com", APIKey: "sk-1", Primary: m}); err != nil {
		t.Fatal(err)
	}

	// Mismatched BaseURL (e.g. removing gw2 across `--agent all`) must NOT touch Claude Code!
	removed, _, err := cl.Remove(home, RemoveSpec{ProviderID: "gw2", BaseURL: "https://gw2.example.com"})
	if err != nil || removed {
		t.Fatalf("expected no-op for mismatched BaseURL, got removed=%v err=%v", removed, err)
	}

	// Matching BaseURL removes custom gateway keys while keeping permissions and MY_VAR.
	removed, _, err = cl.Remove(home, RemoveSpec{ProviderID: "gw1", BaseURL: "https://gw1.example.com/v1"})
	if err != nil || !removed {
		t.Fatalf("expected removal for matching BaseURL, got removed=%v err=%v", removed, err)
	}
	if configedit.HasJSON(settings, "env.ANTHROPIC_BASE_URL") || configedit.HasJSON(settings, "model") {
		t.Errorf("Claude custom gateway keys should be removed")
	}
	if v, _ := configedit.GetJSON(settings, "env.MY_VAR"); v != "1" {
		t.Errorf("MY_VAR lost: %q", v)
	}
	if v, _ := configedit.GetJSON(settings, "permissions.defaultMode"); v != "plan" {
		t.Errorf("permissions lost: %q", v)
	}
}
