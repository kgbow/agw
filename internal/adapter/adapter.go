package adapter

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kgbow/agw/internal/gateway"
)

// ApplySpec carries the normalized gateway + model selection passed to an adapter.
type ApplySpec struct {
	AppendOnly bool             // retain existing provider defaults while adding a picker model
	ProviderID string           // sanitized provider key, e.g. "newapi"
	BaseURL    string           // normalized root URL without /v1 or trailing /
	APIKey     string           // bearer / API key
	EnvKey     string           // optional env var name (used by Codex env_key mode)
	Primary    gateway.Model    // primary selected model
	Models     []gateway.Model  // models synced to picker (OpenCode / Pi)
	Protocol   gateway.Protocol // optional explicit override; empty means auto per model
}

// RemoveSpec identifies which gateway/provider to remove from an agent's config.
type RemoveSpec struct {
	APIKey     string // disambiguate Claude profiles sharing a URL
	ProviderID string // provider key to remove (required for codex/opencode/pi)
	BaseURL    string // optional: when set for Claude Code, only unwires if current base URL matches
}

// Adapter defines how agw detects, previews, writes, and removes config for one coding agent.
type Adapter interface {
	ID() string
	Name() string
	Aliases() []string
	SupportsMultiModel() bool
	SupportsProtocolPick() bool
	FixedProtocol() gateway.Protocol
	Detect(home string) bool
	TargetFiles(home string) []string
	ConfiguredProviders(home string) []string
	CurrentSummary(home string) string
	Preview(home string, spec ApplySpec) []string
	Apply(home string, spec ApplySpec) error
	Remove(home string, spec RemoveSpec) (removed bool, details []string, err error)
}

// All returns the supported agents in display order.
func All() []Adapter {
	return []Adapter{
		Claude{},
		Codex{},
		OpenCode{},
		Pi{},
	}
}

// Find looks up an adapter by ID or alias (case-insensitive).
func Find(name string) (Adapter, error) {
	q := strings.ToLower(strings.TrimSpace(name))
	for _, a := range All() {
		if a.ID() == q || slices.Contains(a.Aliases(), q) {
			return a, nil
		}
	}
	return nil, fmt.Errorf("unknown agent %q (supported: claude, codex, opencode, pi)", name)
}

// EnsurePrimaryIncluded returns models with primary guaranteed to be present and deduplicated.
func EnsurePrimaryIncluded(primary gateway.Model, list []gateway.Model) []gateway.Model {
	out := make([]gateway.Model, 0, len(list)+1)
	seen := map[string]bool{}
	if primary.ID != "" {
		out = append(out, primary)
		seen[primary.ID] = true
	}
	for _, m := range list {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

func providerOrDefault(id string) string {
	return gateway.SanitizeProviderID(id)
}
