package adapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

// OpenCode adapts OpenCode CLI (~/.config/opencode/opencode.json or .jsonc).
type OpenCode struct{ override string }

type jsonPair struct {
	k string
	v any
}

type orderedJSON []jsonPair

func (o orderedJSON) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(p.k)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(p.v)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func (OpenCode) ID() string                      { return "opencode" }
func (OpenCode) Name() string                    { return "OpenCode" }
func (OpenCode) Aliases() []string               { return []string{"oc"} }
func (OpenCode) SupportsMultiModel() bool        { return true }
func (OpenCode) SupportsProtocolPick() bool      { return true }
func (OpenCode) FixedProtocol() gateway.Protocol { return gateway.ProtoAuto }

func (a OpenCode) configDir(home string) string {
	if a.override != "" {
		return a.override
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

func (o OpenCode) configPath(home string) string {
	dir := o.configDir(home)
	jsonc := filepath.Join(dir, "opencode.jsonc")
	if _, err := os.Stat(jsonc); err == nil {
		return jsonc
	}
	return filepath.Join(dir, "opencode.json")
}

func (o OpenCode) Detect(home string) bool {
	if _, err := exec.LookPath("opencode"); err == nil {
		return true
	}
	_, err := os.Stat(o.configDir(home))
	return err == nil
}

func (o OpenCode) TargetFiles(home string) []string {
	return []string{o.configPath(home)}
}

func (o OpenCode) ConfiguredProviders(home string) []string {
	return configedit.ListJSONObjectKeys(o.configPath(home), "provider")
}

func (o OpenCode) CurrentSummary(home string) string {
	p := o.configPath(home)
	model, _ := configedit.GetJSON(p, "model")
	provs := o.ConfiguredProviders(home)
	suffix := ""
	if len(provs) > 0 {
		suffix = fmt.Sprintf(" (providers: %v)", provs)
	}
	if model == "" {
		if suffix != "" {
			return "no default model" + suffix
		}
		return "not configured"
	}
	return fmt.Sprintf("model=%s%s", model, suffix)
}

func openCodeNPM(proto gateway.Protocol) string {
	switch proto {
	case gateway.ProtoOpenAIResponses:
		return "@ai-sdk/openai"
	case gateway.ProtoAnthropic:
		return "@ai-sdk/anthropic"
	default:
		return "@ai-sdk/openai-compatible"
	}
}

func openCodeInputs(m gateway.Model) []string {
	if len(m.InputModalities) > 0 {
		out := make([]string, 0, len(m.InputModalities))
		for _, k := range m.InputModalities {
			switch k {
			case "text", "image", "audio", "video", "pdf":
				if !slices.Contains(out, k) {
					out = append(out, k)
				}
			}
		}
		if len(out) > 1 {
			return out
		}
		return nil
	}
	if m.Vision {
		return []string{"text", "image"}
	}
	return nil
}

func openCodeReasons(m gateway.Model) bool {
	if len(m.Efforts) == 0 {
		return m.Reasoning
	}
	for _, want := range []string{"low", "medium", "high"} {
		if matchModelEffort(m.Efforts, want) == "" {
			return false
		}
	}
	return true
}

func openCodeVariants(m gateway.Model, api gateway.Protocol) orderedJSON {
	if len(m.Efforts) == 0 {
		return nil
	}
	out := orderedJSON{}
	for _, e := range catalog.ByStrength(m.Efforts) {
		if slices.ContainsFunc(out, func(p jsonPair) bool { return p.k == e }) {
			continue
		}
		if api == gateway.ProtoAnthropic {
			out = append(out, jsonPair{k: e, v: openCodeAnthropicVariant(m, e)})
		} else {
			out = append(out, jsonPair{k: e, v: map[string]any{"reasoningEffort": e}})
		}
	}
	return out
}

func openCodeAnthropicVariant(m gateway.Model, level string) map[string]any {
	if catalog.EffortLevel(level) == "none" {
		return map[string]any{"thinking": map[string]any{"type": "disabled"}}
	}
	if gateway.AsksAdaptively(m.ID) {
		th := map[string]any{"type": "adaptive"}
		if gateway.AdaptiveClaude(m.ID) {
			th["display"] = "summarized"
		}
		return map[string]any{
			"thinking":      th,
			"output_config": map[string]any{"effort": level},
		}
	}
	ceiling := 32000
	if m.MaxOutput > 0 && m.MaxOutput < ceiling {
		ceiling = m.MaxOutput
	}
	budget := gateway.ThinkingBudget(level)
	if ceiling > 1 && budget >= ceiling {
		budget = ceiling - 1
	}
	return map[string]any{
		"thinking": map[string]any{
			"type":          "enabled",
			"budget_tokens": budget,
		},
	}
}

func (o OpenCode) Preview(home string, spec ApplySpec) []string {
	provID := providerOrDefault(spec.ProviderID)
	models := EnsurePrimaryIncluded(spec.Primary, spec.Models)
	baseV1 := gateway.NormalizeBaseURL(spec.BaseURL) + "/v1"
	protoDesc := "auto per model (OpenCode 2 npm override)"
	if spec.Protocol != "" {
		protoDesc = fmt.Sprintf("%s (%s)", spec.Protocol, openCodeNPM(spec.Protocol))
	}
	return []string{
		fmt.Sprintf("file: %s", o.configPath(home)),
		fmt.Sprintf("model = %q", provID+"/"+spec.Primary.ID),
		fmt.Sprintf("provider.%s.options.baseURL = %q", provID, baseV1),
		fmt.Sprintf("protocol = %s, synced models = %d", protoDesc, len(models)),
	}
}

func (o OpenCode) Apply(home string, spec ApplySpec) error {
	provID := providerOrDefault(spec.ProviderID)
	models := EnsurePrimaryIncluded(spec.Primary, spec.Models)
	baseV1 := gateway.NormalizeBaseURL(spec.BaseURL) + "/v1"

	providerNPM := "@ai-sdk/openai-compatible"
	if spec.Protocol != "" {
		providerNPM = openCodeNPM(spec.Protocol)
	}

	if spec.AppendOnly {
		providerNPM, _ = configedit.GetJSON(o.configPath(home), "provider."+provID+".npm")
	}
	modelMap := make(map[string]any, len(models))
	for _, m := range models {
		api := m.Protocol
		if spec.Protocol != "" {
			api = spec.Protocol
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		entry := map[string]any{
			"name": name,
		}
		if in := openCodeInputs(m); len(in) > 0 {
			entry["modalities"] = map[string]any{
				"input":  in,
				"output": []string{"text"},
			}
		}
		if m.ContextWindow > 0 || m.MaxOutput > 0 {
			maxOut := m.MaxOutput
			if m.ContextWindow > 0 && maxOut > m.ContextWindow {
				maxOut = m.ContextWindow
			}
			entry["limit"] = map[string]any{
				"context": m.ContextWindow,
				"output":  maxOut,
			}
		}
		if openCodeReasons(m) {
			entry["reasoning"] = true
		}
		if variants := openCodeVariants(m, api); len(variants) > 0 {
			entry["variants"] = variants
		}
		if m.Cost != nil {
			entry["cost"] = map[string]any{
				"input":       m.Cost.Input,
				"output":      m.Cost.Output,
				"cache_read":  m.Cost.CacheRead,
				"cache_write": m.Cost.CacheWrite,
			}
		}
		// In auto mode, override per-model npm package when it differs from the provider default.
		if spec.Protocol == "" {
			if npm := openCodeNPM(m.Protocol); npm != providerNPM {
				entry["provider"] = map[string]any{"npm": npm}
			}
		}
		modelMap[m.ID] = entry
	}

	block := map[string]any{
		"npm":  providerNPM,
		"name": provID,
		"options": map[string]any{
			"baseURL":     baseV1,
			"apiKey":      spec.APIKey,
			"setCacheKey": true,
		},
		"models": modelMap,
	}

	if spec.AppendOnly {
		block = map[string]any{"models": modelMap}
	}
	if err := mergeProvider(o.configPath(home), "provider."+provID, block); err != nil {
		return err
	}
	return configedit.PatchJSON(o.configPath(home), []configedit.KV{
		{Path: "provider." + configedit.EscapeJSONKey(provID), Value: block},
		{Path: "model", Value: provID + "/" + spec.Primary.ID},
	}, nil)
}

func (o OpenCode) Remove(home string, spec RemoveSpec) (bool, []string, error) {
	if spec.ProviderID == "" {
		return false, nil, fmt.Errorf("provider id is required to remove from OpenCode")
	}
	provID := providerOrDefault(spec.ProviderID)
	p := o.configPath(home)
	provKey := "provider." + configedit.EscapeJSONKey(provID)

	hasProv := configedit.HasJSON(p, provKey)
	curModel, _ := configedit.GetJSON(p, "model")
	curSmall, _ := configedit.GetJSON(p, "small_model")
	prefix := provID + "/"

	delKeys := []string{}
	details := []string{fmt.Sprintf("file: %s", p)}

	if hasProv {
		delKeys = append(delKeys, provKey)
		details = append(details, fmt.Sprintf("removed provider.%s", provID))
	}
	if len(curModel) > len(prefix) && curModel[:len(prefix)] == prefix {
		delKeys = append(delKeys, "model")
		details = append(details, fmt.Sprintf("cleared model (was %q)", curModel))
	}
	if len(curSmall) > len(prefix) && curSmall[:len(prefix)] == prefix {
		delKeys = append(delKeys, "small_model")
		details = append(details, fmt.Sprintf("cleared small_model (was %q)", curSmall))
	}

	if len(delKeys) == 0 {
		return false, nil, nil
	}
	if err := configedit.PatchJSON(p, nil, delKeys); err != nil {
		return false, nil, err
	}
	return true, details, nil
}
