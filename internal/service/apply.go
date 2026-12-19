package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/gateway"
)

func Protocol(a adapter.Adapter, m gateway.Model, override gateway.Protocol) (gateway.Protocol, error) {
	proto := override
	if a != nil && a.FixedProtocol() != "" {
		if override != "" && override != a.FixedProtocol() {
			return "", fmt.Errorf("%s requires %s", a.Name(), a.FixedProtocol())
		}
		proto = a.FixedProtocol()
	}
	if proto == "" {
		proto = m.Protocol
	}
	if len(m.Supported) > 0 && !slices.Contains(m.Supported, proto) {
		return "", fmt.Errorf("%s does not advertise %s (available: %v)", m.ID, proto, m.Supported)
	}
	return proto, nil
}

// ResolveModel uses live metadata when available, retaining support for gateways
// with private model aliases or no model-list endpoint.
func ResolveModel(home string, models []gateway.Model, id string) gateway.Model {
	if m, ok := gateway.Lookup(models, id); ok {
		return m
	}
	return gateway.BuildModel(id, "", nil, catalog.Default(home))
}

func EffectiveKey(spec adapter.ApplySpec) (string, error) {
	if spec.EnvKey == "" {
		return spec.APIKey, nil
	}
	key := strings.TrimSpace(os.Getenv(spec.EnvKey))
	if key == "" {
		return "", fmt.Errorf("set %s before checking this Codex configuration", spec.EnvKey)
	}
	return key, nil
}

func (p *Plan) Apply(ctx context.Context, a adapter.Adapter, spec adapter.ApplySpec, check bool) error {
	if spec.EnvKey != "" && a.ID() != "codex" {
		return fmt.Errorf("--env-key is only valid for Codex")
	}
	if spec.Primary.ID == "" {
		return fmt.Errorf("model is required")
	}
	if err := gateway.ValidateURL(spec.BaseURL); err != nil {
		return err
	}
	proto, err := Protocol(a, spec.Primary, spec.Protocol)
	if err != nil {
		return err
	}
	for _, m := range spec.Models {
		if a.SupportsMultiModel() {
			if _, err := Protocol(a, m, spec.Protocol); err != nil {
				return err
			}
		}
	}
	current, err := adapter.ReadState(p.Home, a)
	if err != nil {
		return err
	}
	if check {
		key, err := EffectiveKey(spec)
		if err != nil {
			return err
		}
		if err := gateway.ProbeEndpoint(ctx, spec.BaseURL, key, spec.Primary.ID, proto); err != nil {
			return fmt.Errorf("probe failed before writing: %w", err)
		}
	}
	err = p.stage(a, func(tmp adapter.Adapter) error {
		if err := tmp.Apply(p.Home, spec); err != nil {
			return err
		}
		next, err := adapter.ReadState(p.Home, tmp)
		if err != nil {
			return err
		}
		if (a.ID() != "claude" && next.Provider != spec.ProviderID) || next.EnvKey != spec.EnvKey || (spec.EnvKey == "" && next.Key != spec.APIKey) {
			return fmt.Errorf("%s: generated provider or authentication did not match selection", a.Name())
		}
		if next.Model != spec.Primary.ID || !next.Defined || gateway.NormalizeBaseURL(next.URL) != gateway.NormalizeBaseURL(spec.BaseURL) || next.Protocol != proto {
			return fmt.Errorf("%s: generated provider, model or protocol did not match selection", a.Name())
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.Lines = append(p.Lines, fmt.Sprintf("%s · %s → %s (%s)", a.Name(), current.Model, spec.Primary.ID, proto))
	if spec.AppendOnly {
		p.Lines = append(p.Lines, "Add model to "+spec.ProviderID+"; preserve provider settings")
	} else {
		p.Lines = append(p.Lines, a.Preview(p.Home, spec)...)
	}
	if spec.EnvKey != "" && strings.TrimSpace(os.Getenv(spec.EnvKey)) == "" {
		p.Lines = append(p.Lines, "注意：启动 Codex 前请设置环境变量 "+spec.EnvKey)
	}
	return nil
}
