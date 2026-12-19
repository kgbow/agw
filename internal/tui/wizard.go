package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/gateway"
	"github.com/kgbow/agw/internal/service"
)

func required(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("不能为空")
	}
	return nil
}

func PromptGatewayLogin(home string, cfg *gateway.Config, defaultName string) (gateway.Profile, string, error) {
	name := defaultName
	if name == "" {
		name = "newapi"
		for i := 2; cfg.Gateways[name].BaseURL != ""; i++ {
			name = fmt.Sprintf("newapi-%d", i)
		}
	}
	prof := cfg.Gateways[name]
	existing := prof.BaseURL != ""
	fields := []huh.Field{}
	if !existing {
		fields = append(fields, huh.NewInput().Title("网关名称").Value(&name).Validate(func(s string) error {
			if _, ok := cfg.Gateways[gateway.ProfileName(s)]; ok {
				return errors.New("该网关已存在，请选择编辑")
			}
			return required(s)
		}))
	}
	old := prof
	fields = append(fields, huh.NewInput().Title("网关地址 · "+name).Placeholder("https://api.example.com").Value(&prof.BaseURL).Validate(gateway.ValidateURL),
		huh.NewInput().Title("API Key").EchoMode(huh.EchoModePassword).Value(&prof.APIKey).Validate(required),
		huh.NewInput().Title("Provider ID · 留空自动生成").Value(&prof.ProviderID))
	if err := form(fields...).Run(); err != nil {
		return prof, "", err
	}
	if existing && gateway.NormalizeBaseURL(prof.BaseURL) != old.BaseURL && old.APIKey == prof.APIKey {
		return prof, "", errors.New("地址已变更，请为新网关提供独立的密钥")
	}
	if err := cfg.Upsert(name, prof, true); err != nil {
		return prof, "", err
	}
	if err := gateway.SaveConfig(home, cfg); err != nil {
		return prof, "", err
	}
	name = gateway.ProfileName(name)
	return cfg.Gateways[name], name, nil
}

func modelOptions(a adapter.Adapter, models []gateway.Model) []option {
	var options []option
	for _, m := range models {
		proto, err := service.Protocol(a, m, "")
		if err != nil {
			continue
		}
		meta := ""
		if m.ContextWindow > 0 {
			meta += fmt.Sprintf("  %dK", m.ContextWindow/1000)
		}
		if m.Vision {
			meta += "  视觉"
		}
		if m.Reasoning {
			meta += "  推理"
		}
		options = append(options, opt(fmt.Sprintf("%-30s  %s%s", m.ID, proto, meta), m.ID))
	}
	return options
}

func pickModel(a adapter.Adapter, list []gateway.Model, current string) (string, error) {
	options := modelOptions(a, list)
	if len(options) == 0 {
		return "", fmt.Errorf("网关未列出与 %s 协议兼容的模型", a.Name())
	}
	id := options[0].Value
	for _, o := range options {
		if o.Value == current {
			id = current
		}
	}
	err := form(huh.NewSelect[string]().Title(a.Name() + " · 选择模型  / 搜索").Options(options...).Height(12).Value(&id)).Run()
	return id, err
}

func setup(ctx context.Context, home string, cfg *gateway.Config) error {
	var prof gateway.Profile
	var err error
	if len(cfg.Gateways) == 0 {
		prof, _, err = cfg.Resolve("", "", "", "")
		if err != nil {
			prof, _, err = PromptGatewayLogin(home, cfg, "")
		}
	} else {
		name := cfg.Default
		if len(cfg.Gateways) > 1 || name == "" {
			name, err = gatewayMenu(cfg)
			if err != nil {
				return err
			}
		}
		prof = cfg.Gateways[name]
	}
	if err != nil {
		return err
	}
	fmt.Println("正在获取模型 ·", prof.BaseURL)
	models, err := gateway.Models(ctx, home, prof, true, false)
	if err != nil {
		return err
	}
	name, err := agentMenu(home, "选择目标 Agent", false)
	if err != nil {
		return err
	}
	a, _ := adapter.Find(name)
	current, err := adapter.ReadState(home, a)
	if err != nil {
		return err
	}
	id, err := pickModel(a, models, current.Model)
	if err != nil {
		return err
	}
	m, _ := gateway.Lookup(models, id)
	spec := adapter.ApplySpec{Primary: m, ProviderID: prof.ProviderID, BaseURL: prof.BaseURL, APIKey: prof.APIKey}
	if a.ID() == "codex" {
		mode, err := choose("Codex 认证方式", []option{opt("写入密钥到 config.toml", "token"), opt("引用环境变量", "env")}, "")
		if err != nil {
			return err
		}
		if mode == "env" {
			spec.EnvKey = current.EnvKey
			if spec.EnvKey == "" {
				spec.EnvKey = "NEWAPI_API_KEY"
			}
			if err := form(huh.NewInput().Title("环境变量名").Value(&spec.EnvKey).Validate(required)).Run(); err != nil {
				return err
			}
		}
	}
	if a.SupportsMultiModel() {
		mode, err := choose("同步范围 · 保留已有模型", []option{opt("仅当前模型", "primary"), opt("选择多个模型", "pick"), opt("网关全部模型", "all")}, "")
		if err != nil {
			return err
		}
		switch mode {
		case "all":
			spec.Models = models
		case "pick":
			ids := []string{id}
			if err := form(huh.NewMultiSelect[string]().Title("空格多选 · / 搜索").Options(modelOptions(a, models)...).Height(12).Filterable(true).Value(&ids)).Run(); err != nil {
				return err
			}
			for _, v := range ids {
				item, _ := gateway.Lookup(models, v)
				spec.Models = append(spec.Models, item)
			}
		}
		choices := []option{opt("自动匹配每个模型", "auto")}
		for _, v := range gateway.AllProtocols() {
			choices = append(choices, opt(string(v), string(v)))
		}
		proto, err := choose("请求协议", choices, "auto")
		if err != nil {
			return err
		}
		if proto != "auto" {
			spec.Protocol = gateway.Protocol(proto)
		}
	}
	action, err := choose("写入前验证", []option{opt("仅校验配置", "local"), opt("发送模型请求 · 可能计费", "probe")}, "")
	if err != nil {
		return err
	}
	p := &service.Plan{Home: home}
	if err := p.Apply(ctx, a, spec, action == "probe"); err != nil {
		return err
	}
	return commit(p, false)
}

func manage(home string, cfg *gateway.Config) error {
	action, err := choose("网关与配置", []option{opt("添加网关", "add"), opt("编辑已保存的网关", "edit"), opt("从 Agent 移除 Provider", "remove"), opt("删除已保存的网关", "delete")}, "")
	if err != nil {
		return err
	}
	if action == "remove" {
		return remove(home, cfg)
	}
	name := ""
	if action != "add" {
		name, err = gatewayMenu(cfg)
		if err != nil {
			return err
		}
	}
	if action != "delete" {
		_, _, err = PromptGatewayLogin(home, cfg, name)
		return err
	}
	purge, err := confirm("同时从所有 Agent 移除 " + name + " 的配置？")
	if err != nil {
		return err
	}
	ok, err := confirm("删除已保存的网关 " + name + "？")
	if err != nil || !ok {
		return err
	}
	deleted, _, _ := cfg.Delete(name)
	return service.DeleteGateway(home, cfg, deleted, purge, true)
}

func remove(home string, cfg *gateway.Config) error {
	name, err := agentMenu(home, "选择清理范围", true)
	if err != nil {
		return err
	}
	targets, err := service.Targets(name)
	if err != nil {
		return err
	}
	var spec adapter.RemoveSpec
	if name != "claude" {
		var ids []string
		for _, a := range targets {
			if a.ID() != "claude" {
				ids = append(ids, a.ConfiguredProviders(home)...)
			}
		}
		for _, g := range cfg.Gateways {
			ids = append(ids, g.ProviderID)
		}
		slices.Sort(ids)
		var options []option
		for _, id := range slices.Compact(ids) {
			if id == gateway.SanitizeProviderID(id) {
				options = append(options, opt(id, id))
			}
		}
		spec.ProviderID, err = choose("选择要移除的 Provider", options, "")
		if err != nil {
			return err
		}
		for _, g := range cfg.Gateways {
			if g.ProviderID == spec.ProviderID {
				spec.BaseURL, spec.APIKey = g.BaseURL, g.APIKey
				break
			}
		}
	}
	p, err := service.RemovalPlan(home, targets, spec)
	if err != nil {
		return err
	}
	return commit(p, false)
}
