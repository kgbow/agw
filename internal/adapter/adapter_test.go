package adapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/tidwall/gjson"

	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

func TestClaudeAdapter(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{
  "permissions": {"defaultMode": "plan"},
  "env": {"ANTHROPIC_MODEL": "stale-override", "CUSTOM_VAR": "keep"}
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	c := Claude{}
	err := c.Apply(home, ApplySpec{
		ProviderID: "newapi",
		BaseURL:    "https://api.example.com/v1/",
		APIKey:     "sk-claude-test",
		Primary:    gateway.BuildModel("claude-sonnet-4-5", "anthropic", nil, catalog.Default("")),
	})
	if err != nil {
		t.Fatalf("Claude.Apply: %v", err)
	}

	if v, _ := configedit.GetJSON(settings, "model"); v != "claude-sonnet-4-5" {
		t.Errorf("model = %q", v)
	}
	// Claude Code must NOT have /v1 appended.
	if v, _ := configedit.GetJSON(settings, "env.ANTHROPIC_BASE_URL"); v != "https://api.example.com" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want root URL without /v1", v)
	}
	if v, _ := configedit.GetJSON(settings, "env.ANTHROPIC_AUTH_TOKEN"); v != "sk-claude-test" {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q", v)
	}
	if _, ok := configedit.GetJSON(settings, "env.ANTHROPIC_MODEL"); ok {
		t.Errorf("env.ANTHROPIC_MODEL should be removed")
	}
	if v, _ := configedit.GetJSON(settings, "permissions.defaultMode"); v != "plan" {
		t.Errorf("existing permissions lost: %q", v)
	}
	if v, _ := configedit.GetJSON(settings, "env.CUSTOM_VAR"); v != "keep" {
		t.Errorf("existing env var lost: %q", v)
	}
}

func TestCodexAdapter(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	c := Codex{}

	err := c.Apply(home, ApplySpec{
		ProviderID: "newapi",
		BaseURL:    "https://api.example.com",
		APIKey:     "sk-codex-test",
		Primary:    gateway.BuildModel("gpt-5.3-codex", "openai", nil, catalog.Default("")),
	})
	if err != nil {
		t.Fatalf("Codex.Apply: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse codex config.toml: %v", err)
	}
	if doc["model_provider"] != "newapi" || doc["model"] != "gpt-5.3-codex" {
		t.Fatalf("unexpected top fields: %+v", doc)
	}
	provs := doc["model_providers"].(map[string]any)
	newapi := provs["newapi"].(map[string]any)
	if newapi["base_url"] != "https://api.example.com/v1" {
		t.Errorf("base_url = %v", newapi["base_url"])
	}
	if newapi["wire_api"] != "responses" {
		t.Errorf("wire_api = %v", newapi["wire_api"])
	}
	if newapi["experimental_bearer_token"] != "sk-codex-test" {
		t.Errorf("token = %v", newapi["experimental_bearer_token"])
	}
}

func TestOpenCodeAdapterMultiProtocol(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home := t.TempDir()
	o := OpenCode{}

	cat := catalog.Default("")
	claude := gateway.BuildModel("claude-opus-4-6", "anthropic", nil, cat)
	gpt5 := gateway.BuildModel("gpt-5.3-codex", "openai", nil, cat)
	ds := gateway.BuildModel("deepseek-chat", "deepseek", nil, cat)

	err := o.Apply(home, ApplySpec{
		ProviderID: "newapi",
		BaseURL:    "https://api.example.com",
		APIKey:     "sk-oc",
		Primary:    claude,
		Models:     []gateway.Model{claude, gpt5, ds},
		Protocol:   gateway.ProtoAuto,
	})
	if err != nil {
		t.Fatalf("OpenCode.Apply: %v", err)
	}

	p := filepath.Join(home, ".config", "opencode", "opencode.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(raw, "model").String() != "newapi/claude-opus-4-6" {
		t.Errorf("model = %q", gjson.GetBytes(raw, "model").String())
	}
	if gjson.GetBytes(raw, "provider.newapi.options.baseURL").String() != "https://api.example.com/v1" {
		t.Errorf("baseURL = %q", gjson.GetBytes(raw, "provider.newapi.options.baseURL").String())
	}
	if got := gjson.GetBytes(raw, `provider.newapi.models.claude-opus-4-6.provider.npm`).String(); got != "@ai-sdk/anthropic" {
		t.Errorf("claude npm = %q, want @ai-sdk/anthropic", got)
	}
	if got := gjson.GetBytes(raw, `provider.newapi.models.claude-opus-4-6.variants.high.thinking.type`).String(); got != "adaptive" {
		t.Errorf("claude variant high thinking.type = %q, want adaptive", got)
	}
	if got := gjson.GetBytes(raw, `provider.newapi.models.claude-opus-4-6.variants.high.output_config.effort`).String(); got != "high" {
		t.Errorf("claude variant high output_config.effort = %q, want high", got)
	}
	if got := gjson.GetBytes(raw, `provider.newapi.models.gpt-5\.3-codex.provider.npm`).String(); got != "@ai-sdk/openai" {
		t.Errorf("gpt-5 npm = %q, want @ai-sdk/openai", got)
	}
	if got := gjson.GetBytes(raw, `provider.newapi.models.gpt-5\.3-codex.variants.high.reasoningEffort`).String(); got != "high" {
		t.Errorf("gpt-5 variant high reasoningEffort = %q, want high", got)
	}
	if gjson.GetBytes(raw, `provider.newapi.models.deepseek-chat.provider.npm`).Exists() {
		t.Errorf("deepseek should inherit provider default @ai-sdk/openai-compatible")
	}
}

func TestPiAdapterAnthropicRootURLAndEnabledModels(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	piDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "settings.json"), []byte(`{
  "enabledModels": ["existing/model-a"]
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cat := catalog.Default("")
	claude := gateway.BuildModel("claude-opus-4-6", "anthropic", nil, cat)
	ds := gateway.BuildModel("deepseek-chat", "deepseek", nil, cat)

	p := Pi{}
	err := p.Apply(home, ApplySpec{
		ProviderID: "newapi",
		BaseURL:    "https://api.example.com/v1",
		APIKey:     "sk-pi",
		Primary:    claude,
		Models:     []gateway.Model{claude, ds},
	})
	if err != nil {
		t.Fatalf("Pi.Apply: %v", err)
	}

	modelsRaw, err := os.ReadFile(filepath.Join(piDir, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.baseUrl").String(); got != "https://api.example.com/v1" {
		t.Errorf("provider baseUrl = %q", got)
	}
	// First model is claude -> must override baseUrl to root (without /v1) and api to anthropic-messages.
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.api").String(); got != "anthropic-messages" {
		t.Errorf("claude api = %q", got)
	}
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.baseUrl").String(); got != "https://api.example.com" {
		t.Errorf("claude baseUrl = %q, want root URL without /v1", got)
	}
	if !gjson.GetBytes(modelsRaw, "providers.newapi.models.0.compat.forceAdaptiveThinking").Bool() {
		t.Errorf("expected claude-opus-4-6 compat.forceAdaptiveThinking=true")
	}
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.thinkingLevelMap.high").String(); got != "high" {
		t.Errorf("claude thinkingLevelMap.high = %q", got)
	}
	// Claude on Anthropic Messages keeps "off" omitted so Pi can offer off (thinking disabled).
	if gjson.GetBytes(modelsRaw, "providers.newapi.models.0.thinkingLevelMap.off").Exists() {
		t.Errorf("claude thinkingLevelMap.off should be omitted, got %s", gjson.GetBytes(modelsRaw, "providers.newapi.models.0.thinkingLevelMap.off").Raw)
	}
	// Unsupported minimal level should be explicitly null so Pi hides it.
	minVal := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.thinkingLevelMap.minimal")
	if !minVal.Exists() || minVal.Type != gjson.Null {
		t.Errorf("claude thinkingLevelMap.minimal = %v (%s), want null", minVal.Raw, minVal.Type)
	}
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.contextWindow").Int(); got != int64(claude.ContextWindow) || got == 0 {
		t.Errorf("claude contextWindow = %d, want %d", got, claude.ContextWindow)
	}
	if got := gjson.GetBytes(modelsRaw, "providers.newapi.models.0.maxTokens").Int(); got != int64(claude.MaxOutput) || got == 0 {
		t.Errorf("claude maxTokens = %d, want %d", got, claude.MaxOutput)
	}
	if !gjson.GetBytes(modelsRaw, "providers.newapi.models.0.cost.input").Exists() {
		t.Errorf("expected claude cost metadata written to models.json")
	}

	settingsRaw, err := os.ReadFile(filepath.Join(piDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(settingsRaw, "defaultProvider").String(); got != "newapi" {
		t.Errorf("defaultProvider = %q", got)
	}
	if got := gjson.GetBytes(settingsRaw, "defaultModel").String(); got != "claude-opus-4-6" {
		t.Errorf("defaultModel = %q", got)
	}
	enabled := gjson.GetBytes(settingsRaw, "enabledModels").Array()
	if len(enabled) != 2 || enabled[1].String() != "newapi/claude-opus-4-6" {
		t.Errorf("enabledModels not updated cleanly: %s", gjson.GetBytes(settingsRaw, "enabledModels").Raw)
	}
}
