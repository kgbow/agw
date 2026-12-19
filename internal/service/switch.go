package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

func Current(home string, a adapter.Adapter) (adapter.State, error) {
	s, err := adapter.ReadState(home, a)
	if err != nil {
		return s, err
	}
	if !s.Defined || s.URL == "" {
		return s, fmt.Errorf("%s has no active custom gateway; run agw apply -a %s -m MODEL first", a.Name(), a.ID())
	}
	return s, nil
}

func Previous(home string, a adapter.Adapter) (string, error) {
	s, err := Current(home, a)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "agw-previous-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := configedit.CopyLatest(gateway.BackupDir(home), a.ID(), dir, a.TargetFiles(home)); err != nil {
		return "", err
	}
	prev, err := adapter.ReadState(dir, adapter.InDir(a, dir))
	if err != nil {
		return "", err
	}
	if prev.Provider != s.Provider || gateway.NormalizeBaseURL(prev.URL) != gateway.NormalizeBaseURL(s.URL) || prev.Model == "" || prev.Model == s.Model {
		return "", fmt.Errorf("latest backup has no previous model for this provider")
	}
	return prev.Model, nil
}

func ActiveModels(ctx context.Context, home string, s adapter.State, offline bool) ([]gateway.Model, error) {
	if s.Key == "" {
		return nil, fmt.Errorf("missing credentials for current provider (env_key=%s)", s.EnvKey)
	}
	return gateway.Models(ctx, home, gateway.Profile{BaseURL: gateway.NormalizeBaseURL(s.URL), APIKey: s.Key}, false, offline)
}

func (p *Plan) Switch(ctx context.Context, a adapter.Adapter, id string, offline, check bool) error {
	s, err := Current(p.Home, a)
	if err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("model ID is required")
	}
	local := slices.Contains(s.Models, id)
	var list []gateway.Model
	if !local && offline {
		list, _ = ActiveModels(ctx, p.Home, s, true)
	}
	if !local && !offline {
		list, err = ActiveModels(ctx, p.Home, s, false)
		if err != nil {
			return fmt.Errorf("%w (use --offline to skip model discovery)", err)
		}
		if _, ok := gateway.Lookup(list, id); !ok {
			return fmt.Errorf("model %q not found on active gateway; select another model or use --offline for a private alias", id)
		}
	}
	m := ResolveModel(p.Home, list, id)
	if _, err := Protocol(a, m, ""); err != nil {
		return err
	}
	if a.SupportsMultiModel() && !local {
		if s.Provider != gateway.SanitizeProviderID(s.Provider) {
			return fmt.Errorf("cannot add a model to external provider %q", s.Provider)
		}
		if s.Key == "" {
			return fmt.Errorf("active provider has no key")
		}
		return p.Apply(ctx, a, adapter.ApplySpec{AppendOnly: true, ProviderID: s.Provider, BaseURL: gateway.NormalizeBaseURL(s.URL), APIKey: s.Key, Primary: m}, check)
	}
	p.Lines = append(p.Lines, fmt.Sprintf("%s · %s · %s → %s", a.Name(), s.Provider, s.Model, id))
	return p.stage(a, func(tmp adapter.Adapter) error {
		if err := adapter.SwitchModel(p.Home, tmp, s, id); err != nil {
			return err
		}
		next, err := adapter.ReadState(p.Home, tmp)
		if err != nil {
			return err
		}
		if next.Model != id || next.Provider != s.Provider {
			return fmt.Errorf("failed to select %s", id)
		}
		if check {
			return ProbeState(ctx, next)
		}
		return nil
	})
}

func Targets(name string) ([]adapter.Adapter, error) {
	if name == "" || strings.EqualFold(name, "all") {
		return adapter.All(), nil
	}
	a, err := adapter.Find(name)
	if err != nil {
		return nil, err
	}
	return []adapter.Adapter{a}, nil
}

// Use keeps the agw default independent from each agent's active profile.
// Every target must validate before the caller commits the batch.
func (p *Plan) Use(ctx context.Context, prof gateway.Profile, target, model, envKey string, check bool, models []gateway.Model) error {
	all := strings.EqualFold(target, "all")
	if all && model != "" {
		return fmt.Errorf("use -m with a single agent")
	}
	targets, err := Targets(target)
	if err != nil {
		return err
	}
	if envKey != "" && !all && targets[0].ID() != "codex" {
		return fmt.Errorf("--env-key is only valid for Codex")
	}
	if models == nil {
		models, err = gateway.Models(ctx, p.Home, prof, true, false)
		if err != nil {
			return err
		}
	}
	count := 0
	for _, a := range targets {
		s, err := adapter.ReadState(p.Home, a)
		if err != nil {
			return err
		}
		if all && (!s.Defined || s.URL == "") {
			continue
		}
		id := model
		if id == "" {
			id = s.Model
		}
		if id == "" {
			return fmt.Errorf("%s: choose a model with -m", a.Name())
		}
		m, ok := gateway.Lookup(models, id)
		if !ok {
			return fmt.Errorf("%s: %q unavailable on target gateway; retry with -a %s -m MODEL", a.Name(), id, a.ID())
		}
		spec := adapter.ApplySpec{BaseURL: prof.BaseURL, APIKey: prof.APIKey, ProviderID: prof.ProviderID, Primary: m}
		if a.ID() == "codex" {
			spec.EnvKey = envKey
			if spec.EnvKey == "" {
				key, err := adapter.CodexEnvKey(p.Home, prof.ProviderID, prof.BaseURL)
				if err != nil {
					return err
				}
				spec.EnvKey = key
			}
			if spec.EnvKey == "" && s.EnvKey != "" {
				if s.Provider != prof.ProviderID || gateway.NormalizeBaseURL(s.URL) != prof.BaseURL {
					return fmt.Errorf("Codex uses env_key; specify --env-key for the new gateway")
				}
				spec.EnvKey = s.EnvKey
			}
			if spec.EnvKey != "" {
				key, err := EffectiveKey(spec)
				if err != nil {
					return err
				}
				if key != prof.APIKey {
					actual := prof
					actual.APIKey = key
					available, err := gateway.Models(ctx, p.Home, actual, true, false)
					if err != nil {
						return err
					}
					resolved, ok := gateway.Lookup(available, id)
					if !ok {
						return fmt.Errorf("%s: %s unavailable with %s", a.Name(), id, spec.EnvKey)
					}
					spec.Primary = resolved
				}
			}
		}
		if err := p.Apply(ctx, a, spec, check); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("no configured agents to switch")
	}
	return nil
}
