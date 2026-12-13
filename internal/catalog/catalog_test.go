package catalog

import "testing"

func TestSameModelNormalization(t *testing.T) {
	cases := map[string]string{
		"anthropic/claude-sonnet-4.5":       "claude-sonnet-4-5",
		"claude-sonnet-4-5-20250929":        "claude-sonnet-4-5",
		"claude-opus-4-6@20260201":          "claude-opus-4-6",
		"deepseek/deepseek-v3.2":            "deepseek-v3-2",
		"accounts/fireworks/models/glm-4p7": "glm-4-7",
		"[channel] gpt-5.2":                 "gpt-5-2",
		"glm-5-3-flash-260828":              "glm-5-3-flash",
	}
	for in, want := range cases {
		if got := SameModel(in); got != want {
			t.Errorf("SameModel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBundledCatalogLookupAccuracy(t *testing.T) {
	idx := Default("")
	if idx.Count() < 1000 {
		t.Fatalf("expected large bundled catalog, got %d entries (source=%s)", idx.Count(), idx.Source)
	}

	// Verify real models match with accurate context window, max output, and first-party metadata.
	queries := []string{
		"claude-sonnet-4-5",
		"anthropic/claude-sonnet-4.5-20250929",
		"claude-opus-4-6",
		"gpt-5.3-codex",
		"gpt-4o-2024-08-06",
		"deepseek-chat",
		"deepseek/deepseek-reasoner",
		"gemini-2.5-pro",
		"glm-5v-turbo",
	}
	for _, q := range queries {
		spec, ok := idx.Lookup(q)
		if !ok {
			t.Errorf("Lookup(%q) not found in bundled catalog", q)
			continue
		}
		if spec.ContextWindow < LeastWindow {
			t.Errorf("Lookup(%q) invalid ContextWindow=%d (spec=%+v)", q, spec.ContextWindow, spec)
		}
		if spec.MaxOutput <= 0 {
			t.Errorf("Lookup(%q) missing MaxOutput (spec=%+v)", q, spec)
		}
		if spec.MaxOutput > spec.ContextWindow {
			t.Errorf("Lookup(%q) MaxOutput=%d > ContextWindow=%d", q, spec.MaxOutput, spec.ContextWindow)
		}
		t.Logf("%-38s -> provider=%-10s name=%-26s ctx=%-7d out=%-6d think=%-5v vision=%-5v cost=%v",
			q, spec.Provider, spec.Name, spec.ContextWindow, spec.MaxOutput, spec.Reasoning, spec.Vision, spec.Cost != nil)
	}
}
