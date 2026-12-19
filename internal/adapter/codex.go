package adapter

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

// Codex adapts OpenAI's Codex CLI (~/.codex/config.toml).
type Codex struct{ override string }

func (Codex) ID() string                      { return "codex" }
func (Codex) Name() string                    { return "Codex" }
func (Codex) Aliases() []string               { return []string{"codex-cli"} }
func (Codex) SupportsMultiModel() bool        { return false }
func (Codex) SupportsProtocolPick() bool      { return false }
func (Codex) FixedProtocol() gateway.Protocol { return gateway.ProtoOpenAIResponses }

func (a Codex) configPath(home string) string {
	if a.override != "" {
		return filepath.Join(a.override, "config.toml")
	}
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return filepath.Join(d, "config.toml")
	}
	return filepath.Join(home, ".codex", "config.toml")
}

func (c Codex) Detect(home string) bool {
	if _, err := exec.LookPath("codex"); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Dir(c.configPath(home)))
	return err == nil
}

func (c Codex) TargetFiles(home string) []string {
	return []string{c.configPath(home)}
}

func (c Codex) ConfiguredProviders(home string) []string {
	return configedit.ListTOMLSubtables(c.configPath(home), "model_providers")
}

func (c Codex) CurrentSummary(home string) string {
	p := c.configPath(home)
	prov, _ := configedit.GetTOMLTop(p, "model_provider")
	model, _ := configedit.GetTOMLTop(p, "model")
	provs := c.ConfiguredProviders(home)
	suffix := ""
	if len(provs) > 0 {
		suffix = fmt.Sprintf(" (providers: %v)", provs)
	}
	if prov == "" && model == "" {
		if suffix != "" {
			return "not active" + suffix
		}
		return "not configured"
	}
	if prov == "" {
		return fmt.Sprintf("model=%s (built-in provider)%s", model, suffix)
	}
	return fmt.Sprintf("provider=%s model=%s%s", prov, model, suffix)
}

func (c Codex) Preview(home string, spec ApplySpec) []string {
	provID := providerOrDefault(spec.ProviderID)
	baseV1 := gateway.NormalizeBaseURL(spec.BaseURL) + "/v1"
	authDesc := "experimental_bearer_token = <api-key>"
	if spec.EnvKey != "" {
		authDesc = fmt.Sprintf("env_key = %q", spec.EnvKey)
	}
	return []string{
		fmt.Sprintf("file: %s", c.configPath(home)),
		fmt.Sprintf("model_provider = %q, model = %q", provID, spec.Primary.ID),
		fmt.Sprintf("[model_providers.%s] base_url = %q, wire_api = \"responses\", %s", provID, baseV1, authDesc),
	}
}

func (c Codex) Apply(home string, spec ApplySpec) error {
	provID := providerOrDefault(spec.ProviderID)
	baseV1 := gateway.NormalizeBaseURL(spec.BaseURL) + "/v1"

	top := []configedit.TOMLKV{
		{Key: "model_provider", Value: strconv.Quote(provID)},
		{Key: "model", Value: strconv.Quote(spec.Primary.ID)},
	}
	table := []configedit.TOMLKV{
		{Key: "name", Value: strconv.Quote(provID)},
		{Key: "base_url", Value: strconv.Quote(baseV1)},
		{Key: "wire_api", Value: strconv.Quote("responses")},
	}
	if spec.EnvKey != "" {
		table = append(table, configedit.TOMLKV{Key: "env_key", Value: strconv.Quote(spec.EnvKey)})
	} else {
		table = append(table, configedit.TOMLKV{Key: "experimental_bearer_token", Value: strconv.Quote(spec.APIKey)})
	}

	return configedit.PatchTOML(c.configPath(home), top, "model_providers."+provID, table)
}

func (c Codex) Remove(home string, spec RemoveSpec) (bool, []string, error) {
	if spec.ProviderID == "" {
		return false, nil, fmt.Errorf("provider id is required to remove from Codex")
	}
	provID := providerOrDefault(spec.ProviderID)
	p := c.configPath(home)

	curProv, _ := configedit.GetTOMLTop(p, "model_provider")
	var delTop []string
	if curProv == provID {
		// Crucial: Codex refuses to start if model_provider names a missing table.
		delTop = []string{"model_provider", "model"}
	}

	changed, err := configedit.RemoveTOML(p, delTop, "model_providers."+provID)
	if err != nil || !changed {
		return false, nil, err
	}

	details := []string{
		fmt.Sprintf("file: %s", p),
		fmt.Sprintf("removed [model_providers.%s]", provID),
	}
	if len(delTop) > 0 {
		details = append(details, "cleared top-level model_provider and model (was pointing to removed provider)")
	}
	return true, details, nil
}
