package tui

import (
	"strings"
	"testing"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/gateway"
)

func TestHomeAndModelOptions(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME", "CODEX_HOME"} {
		t.Setenv(k, home)
	}
	cfg := &gateway.Config{}
	profile := gateway.Profile{BaseURL: "https://example.com", APIKey: "dummy-secret"}
	if err := cfg.Upsert("公司", profile, true); err != nil {
		t.Fatal(err)
	}
	if err := (adapter.Claude{}).Apply(home, adapter.ApplySpec{BaseURL: profile.BaseURL, APIKey: profile.APIKey, Primary: gateway.Model{ID: "claude-a"}}); err != nil {
		t.Fatal(err)
	}
	got := summary(home, cfg)
	if !strings.Contains(got, "公司  claude-a") || strings.Contains(got, profile.APIKey) {
		t.Fatalf("dashboard: %s", got)
	}
	opts := modelOptions(adapter.Codex{}, []gateway.Model{{ID: "chat-only", Supported: []gateway.Protocol{gateway.ProtoOpenAIChat}}, {ID: "custom"}})
	if len(opts) != 1 || opts[0].Value != "custom" {
		t.Fatal("incompatible model offered")
	}
}
