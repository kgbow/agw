package adapter

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

// Pi adapts Pi coding agent (~/.pi/agent/models.json and settings.json).
type Pi struct{ override string }

var piLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func (Pi) ID() string                      { return "pi" }
func (Pi) Name() string                    { return "Pi" }
func (Pi) Aliases() []string               { return []string{"pi-agent"} }
func (Pi) SupportsMultiModel() bool        { return true }
func (Pi) SupportsProtocolPick() bool      { return true }
func (Pi) FixedProtocol() gateway.Protocol { return gateway.ProtoAuto }

func (a Pi) dir(home string) string {
	if a.override != "" {
		return a.override
	}
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return d
	}
	return filepath.Join(home, ".pi", "agent")
}

func (p Pi) Detect(home string) bool {
	if _, err := exec.LookPath("pi"); err == nil {
		return true
	}
	_, err := os.Stat(p.dir(home))
	return err == nil
}

func (p Pi) TargetFiles(home string) []string {
	d := p.dir(home)
	return []string{
		filepath.Join(d, "models.json"),
		filepath.Join(d, "settings.json"),
	}
}

func (p Pi) ConfiguredProviders(home string) []string {
	return configedit.ListJSONObjectKeys(filepath.Join(p.dir(home), "models.json"), "providers")
}

func (p Pi) CurrentSummary(home string) string {
	sp := filepath.Join(p.dir(home), "settings.json")
	prov, _ := configedit.GetJSON(sp, "defaultProvider")
	model, _ := configedit.GetJSON(sp, "defaultModel")
	provs := p.ConfiguredProviders(home)
	suffix := ""
	if len(provs) > 0 {
		suffix = fmt.Sprintf(" (providers: %v)", provs)
	}
	if prov == "" && model == "" {
		if suffix != "" {
			return "no default model" + suffix
		}
		return "not configured"
	}
	if prov == "" {
		return fmt.Sprintf("model=%s%s", model, suffix)
	}
	return fmt.Sprintf("model=%s/%s%s", prov, model, suffix)
}

func (p Pi) Preview(home string, spec ApplySpec) []string {
	d := p.dir(home)
	provID := providerOrDefault(spec.ProviderID)
	models := EnsurePrimaryIncluded(spec.Primary, spec.Models)
	base := gateway.NormalizeBaseURL(spec.BaseURL)
	protoDesc := "auto per model (anthropic uses root URL; openai uses /v1)"
	if spec.Protocol != "" {
		protoDesc = string(spec.Protocol)
	}
	return []string{
		fmt.Sprintf("files: %s, %s", filepath.Join(d, "models.json"), filepath.Join(d, "settings.json")),
		fmt.Sprintf("defaultProvider = %q, defaultModel = %q", provID, spec.Primary.ID),
		fmt.Sprintf("providers.%s base=%q protocol=%s models=%d", provID, base, protoDesc, len(models)),
	}
}

func matchModelEffort(efforts []string, level string) string {
	if slices.Contains(efforts, level) {
		return level
	}
	for _, e := range efforts {
		if catalog.EffortLevel(e) == level {
			return e
		}
	}
	return ""
}

// piThinkingLevelMap maps Pi's 7 thinking levels to the model's supported
// effort values, setting unsupported levels to null so Pi hides them.
// For Claude on Anthropic Messages, "off" is omitted rather than null so Pi
// can still send thinking.type="disabled".
func piThinkingLevelMap(efforts []string, allowClaudeOff bool) map[string]any {
	if len(efforts) == 0 {
		return nil
	}
	levels := make(map[string]any, len(piLevels))
	for _, l := range piLevels {
		want := l
		if l == "off" {
			want = "none"
		}
		if matched := matchModelEffort(efforts, want); matched != "" {
			levels[l] = matched
		} else {
			levels[l] = nil
		}
	}
	if levels["off"] == nil && allowClaudeOff {
		delete(levels, "off")
	}
	return levels
}

func (p Pi) Apply(home string, spec ApplySpec) error {
	d := p.dir(home)
	modelsPath := filepath.Join(d, "models.json")
	settingsPath := filepath.Join(d, "settings.json")

	provID := providerOrDefault(spec.ProviderID)
	models := EnsurePrimaryIncluded(spec.Primary, spec.Models)
	base := gateway.NormalizeBaseURL(spec.BaseURL)

	providerAPI := gateway.ProtoOpenAIChat
	if spec.Protocol != "" {
		providerAPI = spec.Protocol
	}
	providerBaseURL := base + "/v1"
	if providerAPI == gateway.ProtoAnthropic {
		// Anthropic SDK appends /v1/messages itself, so root URL without /v1 is required.
		providerBaseURL = base
	}

	if spec.AppendOnly {
		api, _ := configedit.GetJSON(modelsPath, "providers."+provID+".api")
		providerAPI = gateway.Protocol(api)
		if !slices.Contains(gateway.AllProtocols(), providerAPI) {
			return fmt.Errorf("unknown Pi provider protocol %q", api)
		}
	}
	items := make([]map[string]any, 0, len(models))
	for _, m := range models {
		api := m.Protocol
		if spec.Protocol != "" {
			api = spec.Protocol
		}
		if api == "" {
			api = gateway.ProtoOpenAIChat
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		item := map[string]any{
			"id":        m.ID,
			"name":      name,
			"reasoning": m.Reasoning,
		}
		if m.Vision {
			item["input"] = []string{"text", "image"}
		}
		if m.ContextWindow > 0 {
			item["contextWindow"] = m.ContextWindow
		}
		if m.MaxOutput > 0 {
			maxOut := m.MaxOutput
			if m.ContextWindow > 0 && maxOut > m.ContextWindow {
				maxOut = m.ContextWindow
			}
			item["maxTokens"] = maxOut
		}
		if m.Cost != nil {
			item["cost"] = map[string]any{
				"input":      m.Cost.Input,
				"output":     m.Cost.Output,
				"cacheRead":  m.Cost.CacheRead,
				"cacheWrite": m.Cost.CacheWrite,
			}
		}
		if levels := piThinkingLevelMap(m.Efforts, api == gateway.ProtoAnthropic && gateway.IsClaude(m.ID)); levels != nil {
			item["thinkingLevelMap"] = levels
		}

		// Override per-model API/baseUrl/compat when needed.
		if api == gateway.ProtoAnthropic {
			if providerAPI != gateway.ProtoAnthropic {
				item["api"] = string(gateway.ProtoAnthropic)
			}
			item["baseUrl"] = base
			if gateway.AsksAdaptively(m.ID) {
				item["compat"] = map[string]any{"forceAdaptiveThinking": true}
			}
		} else if api != providerAPI {
			item["api"] = string(api)
			if providerAPI == gateway.ProtoAnthropic {
				item["baseUrl"] = base + "/v1"
			}
		}
		items = append(items, item)
	}

	providerBlock := map[string]any{
		"name":    provID,
		"baseUrl": providerBaseURL,
		"api":     string(providerAPI),
		"apiKey":  spec.APIKey,
		"compat":  map[string]any{"sendSessionAffinityHeaders": true},
		"models":  items,
	}

	if spec.AppendOnly {
		providerBlock = map[string]any{"models": items}
	}
	if err := mergeProvider(modelsPath, "providers."+provID, providerBlock); err != nil {
		return err
	}
	if err := configedit.PatchJSON(modelsPath, []configedit.KV{
		{Path: "providers." + configedit.EscapeJSONKey(provID), Value: providerBlock},
	}, nil); err != nil {
		return err
	}

	return piDefault(settingsPath, provID, spec.Primary.ID)
}
func piDefault(settingsPath, provID, model string) error {
	kvs := []configedit.KV{
		{Path: "defaultProvider", Value: provID},
		{Path: "defaultModel", Value: model},
	}

	// If the user maintains an enabledModels allowlist, include the picked model
	// so Pi does not ignore defaultModel on startup.
	if raw, exists, err := configedit.ReadJSONRaw(settingsPath); err == nil && exists {
		if em := gjson.GetBytes(raw, "enabledModels"); em.Exists() && em.IsArray() {
			var list []string
			if json.Unmarshal([]byte(em.Raw), &list) == nil && len(list) > 0 {
				ref := provID + "/" + model
				if !slices.Contains(list, ref) {
					kvs = append(kvs, configedit.KV{Path: "enabledModels", Value: append(list, ref)})
				}
			}
		}
	}

	return configedit.PatchJSON(settingsPath, kvs, nil)
}

func (p Pi) Remove(home string, spec RemoveSpec) (bool, []string, error) {
	if spec.ProviderID == "" {
		return false, nil, fmt.Errorf("provider id is required to remove from Pi")
	}
	provID := providerOrDefault(spec.ProviderID)
	d := p.dir(home)
	modelsPath := filepath.Join(d, "models.json")
	settingsPath := filepath.Join(d, "settings.json")
	provKey := "providers." + configedit.EscapeJSONKey(provID)

	changed := false
	var details []string

	if configedit.HasJSON(modelsPath, provKey) {
		if err := configedit.PatchJSON(modelsPath, nil, []string{provKey}); err != nil {
			return false, nil, err
		}
		changed = true
		details = append(details, fmt.Sprintf("removed providers.%s from %s", provID, modelsPath))
	}

	var setSettings []configedit.KV
	var delSettings []string

	if curProv, _ := configedit.GetJSON(settingsPath, "defaultProvider"); curProv == provID {
		delSettings = append(delSettings, "defaultProvider", "defaultModel")
		details = append(details, "cleared defaultProvider and defaultModel in settings.json")
	}

	if raw, exists, err := configedit.ReadJSONRaw(settingsPath); err == nil && exists {
		if em := gjson.GetBytes(raw, "enabledModels"); em.Exists() && em.IsArray() {
			var list []string
			if json.Unmarshal([]byte(em.Raw), &list) == nil && len(list) > 0 {
				lowerPrefix := strings.ToLower(provID) + "/"
				kept := make([]string, 0, len(list))
				for _, item := range list {
					if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(item)), lowerPrefix) {
						kept = append(kept, item)
					}
				}
				if len(kept) != len(list) {
					if len(kept) == 0 {
						delSettings = append(delSettings, "enabledModels")
						details = append(details, "removed empty enabledModels allowlist in settings.json")
					} else {
						setSettings = append(setSettings, configedit.KV{Path: "enabledModels", Value: kept})
						details = append(details, fmt.Sprintf("pruned %s/* entries from enabledModels in settings.json", provID))
					}
				}
			}
		}
	}

	if len(setSettings) > 0 || len(delSettings) > 0 {
		if err := configedit.PatchJSON(settingsPath, setSettings, delSettings); err != nil {
			return false, nil, err
		}
		changed = true
	}

	return changed, details, nil
}
