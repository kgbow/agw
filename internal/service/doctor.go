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

func ProbeState(ctx context.Context, s adapter.State) error {
	if err := gateway.ValidateURL(s.URL); err != nil {
		return err
	}
	if s.Key == "" {
		return fmt.Errorf("missing API key (env_key=%s)", s.EnvKey)
	}
	if !slices.Contains(gateway.AllProtocols(), s.Protocol) {
		return fmt.Errorf("unsupported protocol %q", s.Protocol)
	}
	return gateway.ProbeEndpoint(ctx, s.URL, s.Key, s.Model, s.Protocol)
}

type Checks struct{ Online, Probe, Fix bool }
type Report struct {
	Lines    []string
	Problems int
}

func (r *Report) problem(label, detail string) {
	r.Problems++
	r.Lines = append(r.Lines, "✗ "+label+" · "+detail)
}

func (r *Report) permissions(path string, fix bool) {
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm()&0077 == 0 {
		return
	}
	if fix {
		if err := os.Chmod(path, st.Mode().Perm()&0600); err == nil {
			r.Lines = append(r.Lines, "✓ 已收紧文件权限 "+path)
			return
		}
	}
	r.problem(path, fmt.Sprintf("权限 %04o 过宽，运行 agw doctor --fix", st.Mode().Perm()))
}

func Diagnose(ctx context.Context, home, target string, opt Checks) (Report, error) {
	var r Report
	agents, err := Targets(target)
	if err != nil {
		return r, err
	}
	// Check each endpoint/credential pair once, even when all agents share it.
	type identity struct{ url, key string }
	type result struct {
		list []gateway.Model
		err  error
	}
	seen := map[identity]result{}
	fetch := func(p gateway.Profile) ([]gateway.Model, error) {
		id := identity{p.BaseURL, p.APIKey}
		if prev, ok := seen[id]; ok {
			return prev.list, prev.err
		}
		list, err := gateway.Models(ctx, home, p, true, false)
		seen[id] = result{list, err}
		return list, err
	}
	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		r.problem("agw", err.Error())
	} else {
		r.permissions(gateway.ConfigPath(home), opt.Fix)
		if cfg.Default != "" || (len(cfg.Gateways) == 0 && os.Getenv("AGW_BASE_URL") != "") {
			prof, _, err := cfg.Resolve("", "", "", "")
			if err != nil {
				r.problem("agw", err.Error())
			} else {
				label := cfg.Default
				if label == "" {
					label = "环境变量"
				}
				if (opt.Online || opt.Probe) && (target == "" || strings.EqualFold(target, "all")) {
					models, err := fetch(prof)
					if err != nil {
						r.problem("默认网关 "+label, explain(err))
					} else if len(models) == 0 {
						r.problem("默认网关 "+label, "没有可用模型，请检查密钥权限")
					} else {
						r.Lines = append(r.Lines, fmt.Sprintf("✓ 默认网关 %s · %d 个模型", label, len(models)))
					}
				} else {
					r.Lines = append(r.Lines, "✓ 默认网关 "+label+" · 本地配置")
				}
			}
		}
	}
	for _, a := range agents {
		name := a.Name()
		s, err := adapter.ReadState(home, a)
		if err != nil {
			r.problem(name, err.Error()+" · 请修复配置格式或使用 agw restore -a "+a.ID())
			continue
		}
		if !s.Active() {
			if target != "" && target != "all" {
				r.problem(name, "未配置自定义网关，请运行 agw apply -a "+a.ID()+" -m MODEL")
			} else {
				r.Lines = append(r.Lines, "– "+name+" · 未启用自定义网关")
			}
			continue
		}
		if !s.Defined {
			r.problem(name, fmt.Sprintf("本地找不到 Provider %q，请核对内置 Provider 或重新配置", s.Provider))
			continue
		}
		before := r.Problems
		if s.Model == "" {
			r.problem(name, "缺少默认模型，请使用 agw switch "+a.ID()+" MODEL")
		}
		if a.SupportsMultiModel() && !slices.Contains(s.Models, s.Model) {
			r.problem(name, "默认模型不在本地列表，请重新同步或切换模型")
		}
		if s.EnvKey != "" && strings.TrimSpace(s.Key) == "" {
			r.problem(name, "请先设置环境变量 "+s.EnvKey)
		} else if s.Key == "" {
			r.problem(name, "缺少 API Key，请重新配置网关")
		} else if s.EnvKey == "" {
			r.permissions(a.TargetFiles(home)[0], opt.Fix)
		}
		if a.ID() == "claude" && configedit.HasJSON(a.TargetFiles(home)[0], "env.ANTHROPIC_MODEL") {
			r.problem(name, "ANTHROPIC_MODEL 会覆盖默认模型，请运行 agw switch cc MODEL")
		}
		if !slices.Contains(gateway.AllProtocols(), s.Protocol) {
			r.problem(name, "无法确认当前协议，请检查 Provider 设置")
		}
		root := gateway.NormalizeBaseURL(s.URL)
		expected := root + "/v1"
		if a.ID() == "claude" || (a.ID() == "pi" && s.Protocol == gateway.ProtoAnthropic) {
			expected = root
		}
		if gateway.ValidateURL(s.URL) != nil || strings.TrimRight(s.URL, "/") != expected || strings.HasSuffix(strings.ToLower(root), "/v1") {
			r.problem(name, "地址或 /v1 路径异常，请重新配置网关")
		}
		if r.Problems != before {
			continue
		}
		result := "本地配置通过"
		if opt.Online || opt.Probe {
			list, err := fetch(gateway.Profile{BaseURL: root, APIKey: s.Key})
			if err != nil {
				r.problem(name, explain(err))
				continue
			}
			m, ok := gateway.Lookup(list, s.Model)
			if !ok {
				r.problem(name, "网关未列出当前模型，请检查权限或切换模型")
				continue
			}
			if _, err := Protocol(a, m, s.Protocol); err != nil {
				r.problem(name, err.Error())
				continue
			}
			result += " · 网关已列出模型"
		}
		if opt.Probe {
			if err := ProbeState(ctx, s); err != nil {
				r.problem(name, explain(err))
				continue
			}
			result += " · 模型请求通过"
		}
		r.Lines = append(r.Lines, fmt.Sprintf("✓ %s · %s · %s · %s", name, s.Model, s.Protocol, result))
	}
	return r, nil
}

func explain(err error) string {
	msg := err.Error()
	for _, hint := range []struct{ code, tip string }{
		{"401", "密钥无效或过期，请更新 API Key"}, {"403", "请检查模型权限和网关分组"}, {"404", "请检查 API 地址及协议"}, {"429", "请求受限，请稍后重试或检查额度"},
	} {
		if strings.Contains(msg, "HTTP "+hint.code) {
			return "HTTP " + hint.code + " · " + hint.tip
		}
	}
	return msg
}
