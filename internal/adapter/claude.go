package adapter

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

// Claude adapts Anthropic's Claude Code CLI (~/.claude/settings.json).
type Claude struct{ override string }

func (Claude) ID() string                      { return "claude" }
func (Claude) Name() string                    { return "Claude Code" }
func (Claude) Aliases() []string               { return []string{"cc", "claude-code"} }
func (Claude) SupportsMultiModel() bool        { return false }
func (Claude) SupportsProtocolPick() bool      { return false }
func (Claude) FixedProtocol() gateway.Protocol { return gateway.ProtoAnthropic }

func (a Claude) settingsPath(home string) string {
	if a.override != "" {
		return filepath.Join(a.override, "settings.json")
	}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "settings.json")
	}
	return filepath.Join(home, ".claude", "settings.json")
}

func (c Claude) Detect(home string) bool {
	if _, err := exec.LookPath("claude"); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Dir(c.settingsPath(home)))
	return err == nil
}

func (c Claude) TargetFiles(home string) []string {
	return []string{c.settingsPath(home)}
}

func (c Claude) ConfiguredProviders(home string) []string {
	if base, ok := configedit.GetJSON(c.settingsPath(home), "env.ANTHROPIC_BASE_URL"); ok && base != "" {
		return []string{base}
	}
	return nil
}

func (c Claude) CurrentSummary(home string) string {
	p := c.settingsPath(home)
	model, _ := configedit.GetJSON(p, "model")
	base, _ := configedit.GetJSON(p, "env.ANTHROPIC_BASE_URL")
	if model == "" && base == "" {
		return "not configured"
	}
	if base == "" {
		return fmt.Sprintf("model=%s (default endpoint)", model)
	}
	return fmt.Sprintf("model=%s base=%s", model, base)
}

func (c Claude) Preview(home string, spec ApplySpec) []string {
	base := gateway.NormalizeBaseURL(spec.BaseURL)
	return []string{
		fmt.Sprintf("file: %s", c.settingsPath(home)),
		fmt.Sprintf("model = %q", spec.Primary.ID),
		fmt.Sprintf("env.ANTHROPIC_BASE_URL = %q (no /v1; Claude Code appends /v1/messages)", base),
		"env.ANTHROPIC_AUTH_TOKEN = <api-key>",
		fmt.Sprintf("env.ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL = %q", spec.Primary.ID),
		"delete env.ANTHROPIC_MODEL (keeps /model switching working)",
	}
}

func (c Claude) Apply(home string, spec ApplySpec) error {
	base := gateway.NormalizeBaseURL(spec.BaseURL)
	m := spec.Primary.ID
	set := []configedit.KV{
		{Path: "model", Value: m},
		{Path: "env.ANTHROPIC_BASE_URL", Value: base},
		{Path: "env.ANTHROPIC_AUTH_TOKEN", Value: spec.APIKey},
		{Path: "env.ANTHROPIC_DEFAULT_OPUS_MODEL", Value: m},
		{Path: "env.ANTHROPIC_DEFAULT_SONNET_MODEL", Value: m},
		{Path: "env.ANTHROPIC_DEFAULT_HAIKU_MODEL", Value: m},
		{Path: "env.ANTHROPIC_SMALL_FAST_MODEL", Value: m},
	}
	return configedit.PatchJSON(c.settingsPath(home), set, []string{"env.ANTHROPIC_MODEL"})
}

func (c Claude) Remove(home string, spec RemoveSpec) (bool, []string, error) {
	p := c.settingsPath(home)
	curBase, hasBase := configedit.GetJSON(p, "env.ANTHROPIC_BASE_URL")
	token, hasToken := configedit.GetJSON(p, "env.ANTHROPIC_AUTH_TOKEN")
	if !hasBase && !hasToken {
		return false, nil, nil
	}
	if (spec.ProviderID != "" && spec.BaseURL == "") || (spec.APIKey != "" && token != spec.APIKey) {
		return false, nil, nil
	}
	if spec.BaseURL != "" && gateway.NormalizeBaseURL(curBase) != gateway.NormalizeBaseURL(spec.BaseURL) {
		return false, nil, nil
	}

	delKeys := []string{
		"model",
		"env.ANTHROPIC_BASE_URL",
		"env.ANTHROPIC_AUTH_TOKEN",
		"env.ANTHROPIC_MODEL",
		"env.ANTHROPIC_DEFAULT_OPUS_MODEL",
		"env.ANTHROPIC_DEFAULT_SONNET_MODEL",
		"env.ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"env.ANTHROPIC_SMALL_FAST_MODEL",
	}
	if err := configedit.PatchJSON(p, nil, delKeys); err != nil {
		return false, nil, err
	}
	// Clean up empty "env": {} object if nothing else remains inside it.
	if len(configedit.ListJSONObjectKeys(p, "env")) == 0 && configedit.HasJSON(p, "env") {
		_ = configedit.PatchJSON(p, nil, []string{"env"})
	}
	return true, []string{
		fmt.Sprintf("file: %s", p),
		"removed custom ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN, tier variables, and model",
	}, nil
}
