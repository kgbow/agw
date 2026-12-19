package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
	"github.com/kgbow/agw/internal/service"
)

func Cancelled(err error) bool { return errors.Is(err, huh.ErrUserAborted) }

func form(fields ...huh.Field) *huh.Form {
	keys := huh.NewDefaultKeyMap()
	keys.Quit.SetKeys("ctrl+c", "esc")
	return huh.NewForm(huh.NewGroup(fields...)).WithKeyMap(keys)
}

type option = huh.Option[string]

var opt = huh.NewOption[string]

func choose(title string, items []option, selected string) (string, error) {
	if len(items) == 0 {
		return "", errors.New("暂无选项，请先完成快速配置")
	}
	if selected == "" {
		selected = items[0].Value
	}
	err := form(huh.NewSelect[string]().Title(title).Options(items...).Value(&selected)).Run()
	return selected, err
}

func confirm(title string) (bool, error) {
	yes := false
	err := form(huh.NewConfirm().Title(title).Affirmative("确认").Negative("取消").Value(&yes)).Run()
	return yes, err
}

func commit(p *service.Plan, dry bool) error {
	p.Print()
	if dry {
		return nil
	}
	ok, err := confirm("备份并应用以上变更？")
	if err != nil || !ok {
		return err
	}
	if err := p.Commit(true, nil); err != nil {
		return err
	}
	fmt.Println("✓ 已应用配置。可用 agw restore -a <agent> 恢复。")
	return nil
}

func summary(home string, cfg *gateway.Config) string {
	name := cfg.Default
	if name == "" {
		name = "未设置"
		if _, _, err := cfg.Resolve("", "", "", ""); err == nil {
			name = "环境变量"
		}
	}
	lines := []string{"默认网关  " + name, ""}
	for _, a := range adapter.All() {
		s, err := adapter.ReadState(home, a)
		status := "未检测到"
		if a.Detect(home) {
			status = "已检测 · 未配置"
		}
		if err != nil {
			status = "配置异常 · 请运行诊断"
		} else if s.Active() || s.Model != "" {
			source := s.Provider
			if source == "" {
				source = gateway.NormalizeBaseURL(s.URL)
			}
			for _, n := range cfg.Names() {
				g := cfg.Gateways[n]
				if g.BaseURL == gateway.NormalizeBaseURL(s.URL) && (s.Provider == g.ProviderID || (s.Provider == "" && s.Key == g.APIKey)) {
					source = n
					break
				}
			}
			status = source + "  " + s.Model
		}
		lines = append(lines, fmt.Sprintf("%-13s %s", a.Name(), status))
	}
	return strings.Join(lines, "\n") + "\n\nEnter 选择  ·  Esc 返回  ·  q 退出\n"
}

// RunWizard renders the dashboard from disk; opening it never contacts a gateway.
func RunWizard(ctx context.Context, home string) error {
	for {
		cfg, err := gateway.LoadConfig(home)
		if err != nil {
			return err
		}
		action := "setup"
		keys := huh.NewDefaultKeyMap()
		keys.Quit.SetKeys("q", "esc", "ctrl+c")
		menu := huh.NewSelect[string]().Title("agw   /   Agent Gateway Wire").Description(summary(home, cfg)).
			Options(opt("快速配置 Agent", "setup"), opt("切换模型", "switch"), opt("切换网关", "use"), opt("检测与修复", "doctor"), opt("管理网关与移除配置", "manage"), opt("恢复上次备份", "restore"), opt("退出", "quit")).Value(&action)
		if err := form(menu).WithKeyMap(keys).Run(); err != nil {
			return err
		}
		switch action {
		case "quit":
			return nil
		case "setup":
			err = setup(ctx, home, cfg)
		case "switch":
			err = Switch(ctx, home, "", "", false, false, false, false)
		case "use":
			err = use(ctx, home, cfg)
		case "doctor":
			err = diagnose(ctx, home)
		case "manage":
			err = manage(home, cfg)
		case "restore":
			err = restore(home)
		}
		if err != nil && !Cancelled(err) {
			fmt.Println("✗", err)
		}
	}
}

func agentLabel(home string, a adapter.Adapter) string {
	s, err := adapter.ReadState(home, a)
	if err != nil {
		return a.Name() + "  ·  配置异常"
	}
	if s.Model != "" {
		return a.Name() + "  ·  " + s.Model
	}
	if a.Detect(home) {
		return a.Name() + "  ·  未设置默认模型"
	}
	return a.Name() + "  ·  未检测到"
}
func agentMenu(home, title string, all bool) (string, error) {
	var options []option
	for _, a := range adapter.All() {
		options = append(options, opt(agentLabel(home, a), a.ID()))
	}
	if all {
		options = append(options, opt("全部 Agent", "all"))
	}
	return choose(title, options, "")
}

func gatewayMenu(cfg *gateway.Config) (string, error) {
	var options []option
	for _, n := range cfg.Names() {
		options = append(options, opt(n+"  ·  "+cfg.Gateways[n].BaseURL, n))
	}
	return choose("选择网关", options, cfg.Default)
}

func Switch(ctx context.Context, home, name, id string, previous, offline, check, dry bool) error {
	var err error
	if name == "" {
		var options []option
		for _, a := range adapter.All() {
			if _, e := service.Current(home, a); e == nil {
				options = append(options, opt(agentLabel(home, a), a.ID()))
			}
		}
		if len(options) == 1 {
			name = options[0].Value
		} else {
			name, err = choose("切换哪个 Agent 的模型？", options, "")
		}
		if err != nil {
			return err
		}
	}
	a, err := adapter.Find(name)
	if err != nil {
		return err
	}
	s, err := service.Current(home, a)
	if err != nil {
		return err
	}
	if previous {
		id, err = service.Previous(home, a)
		if err != nil {
			return err
		}
	}
	if id == "" {
		models, err := service.ActiveModels(ctx, home, s, offline)
		if err != nil {
			if len(s.Models) == 0 {
				return err
			}
			fmt.Println("使用本地模型列表")
			for _, v := range s.Models {
				models = append(models, gateway.Model{ID: v})
			}
		}
		id, err = pickModel(a, models, s.Model)
		if err != nil {
			return err
		}
	}
	p := &service.Plan{Home: home}
	if err := p.Switch(ctx, a, id, offline, check && !dry); err != nil {
		return err
	}
	return commit(p, dry)
}

func use(ctx context.Context, home string, cfg *gateway.Config) error {
	name, err := gatewayMenu(cfg)
	if err != nil {
		return err
	}
	items := []option{opt("仅设为 agw 默认网关", "default")}
	for _, a := range adapter.All() {
		items = append(items, opt(agentLabel(home, a), a.ID()))
	}
	items = append(items, opt("全部已配置自定义网关的 Agent", "all"))
	target, err := choose("切换到 "+name, items, "")
	if err != nil {
		return err
	}
	if target == "default" {
		cfg.Default = name
		return gateway.SaveConfig(home, cfg)
	}
	prof := cfg.Gateways[name]
	model, env := "", ""
	var list []gateway.Model
	if target != "all" {
		a, _ := adapter.Find(target)
		s, err := adapter.ReadState(home, a)
		if err != nil {
			return err
		}
		list, err = gateway.Models(ctx, home, prof, true, false)
		if err != nil {
			return err
		}
		model, err = pickModel(a, list, s.Model)
		if err != nil {
			return err
		}
		if s.EnvKey != "" {
			env, _ = adapter.CodexEnvKey(home, prof.ProviderID, prof.BaseURL)
			if err := form(huh.NewInput().Title("新网关的 Codex 密钥环境变量").Value(&env).Validate(required)).Run(); err != nil {
				return err
			}
		}
	}
	p := &service.Plan{Home: home}
	if err := p.Use(ctx, prof, target, model, env, false, list); err != nil {
		return err
	}
	return commit(p, false)
}

func diagnose(ctx context.Context, home string) error {
	mode, err := choose("检测与修复", []option{opt("本地配置诊断 · 不联网", "local"), opt("检查网关模型列表", "online"), opt("发送真实模型请求 · 可能计费", "probe"), opt("收紧密钥文件权限并复查", "fix")}, "")
	if err != nil {
		return err
	}
	r, err := service.Diagnose(ctx, home, "all", service.Checks{Online: mode == "online", Probe: mode == "probe", Fix: mode == "fix"})
	if err != nil {
		return err
	}
	fmt.Println(strings.Join(r.Lines, "\n"))
	fmt.Printf("发现 %d 个问题\n", r.Problems)
	return nil
}

func restore(home string) error {
	name, err := agentMenu(home, "从最近的整文件备份恢复", false)
	if err != nil {
		return err
	}
	ok, err := confirm("恢复 " + name + " 会覆盖备份后的所有手动修改，继续？")
	if err != nil || !ok {
		return err
	}
	_, files, err := configedit.RestoreLatest(gateway.BackupDir(home), name)
	if err == nil {
		fmt.Println("✓ 已恢复", files)
	}
	return err
}
