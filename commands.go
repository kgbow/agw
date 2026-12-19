package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/gateway"
	"github.com/kgbow/agw/internal/service"
	"github.com/kgbow/agw/internal/tui"
)

func cmdSwitch(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("switch", flag.ContinueOnError)
	var name, model string
	fs.StringVar(&name, "a", "", "agent")
	fs.StringVar(&name, "agent", "", "agent")
	fs.StringVar(&model, "m", "", "model ID")
	fs.StringVar(&model, "model", "", "model ID")
	prev := fs.Bool("previous", false, "use previous model from latest backup")
	dry := fs.Bool("dry-run", false, "show changes only")
	offline := fs.Bool("offline", false, "skip model discovery")
	check := fs.Bool("check", false, "probe before writing (may incur charges)")
	if err := fs.Parse(flagsFirst(args, map[string]bool{"previous": true, "dry-run": true, "check": true, "offline": true, "help": true, "h": true})); err != nil {
		return err
	}
	rest := fs.Args()
	if name == "" && len(rest) > 0 {
		name, rest = rest[0], rest[1:]
	}
	if model == "" && len(rest) > 0 {
		model, rest = rest[0], rest[1:]
	}
	if len(rest) > 0 || (*prev && model != "") || (*offline && *check) {
		return errors.New("usage: agw switch [agent] [model | --previous] [--check | --offline] [--dry-run]")
	}
	if name == "" || (model == "" && !*prev) {
		return tui.Switch(ctx, home, name, model, *prev, *offline, *check, *dry)
	}
	a, err := adapter.Find(name)
	if err != nil {
		return err
	}
	if *prev {
		model, err = service.Previous(home, a)
		if err != nil {
			return err
		}
	}
	plan := service.Plan{Home: home}
	if err := plan.Switch(ctx, a, model, *offline, *check && !*dry); err != nil {
		return err
	}
	return execute(&plan, *dry, true)
}

func cmdUse(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("use", flag.ContinueOnError)
	var target, model string
	fs.StringVar(&target, "a", "", "agent or all (omit to set agw default only)")
	fs.StringVar(&target, "agent", "", "agent or all")
	fs.StringVar(&model, "m", "", "replacement model for one agent")
	fs.StringVar(&model, "model", "", "replacement model for one agent")
	env := fs.String("env-key", "", "Codex credential variable for destination")
	dry := fs.Bool("dry-run", false, "preview changes")
	check := fs.Bool("check", false, "probe before writing (may incur charges)")
	if err := fs.Parse(flagsFirst(args, map[string]bool{"dry-run": true, "check": true, "help": true, "h": true})); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: agw use NAME [-a agent|all] [-m MODEL]")
	}
	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	p, name, err := cfg.Resolve(fs.Arg(0), "", "", "")
	if err != nil {
		return err
	}
	if target == "" {
		if model != "" || *check || *env != "" {
			return errors.New("specify -a to change an agent")
		}
		fmt.Printf("agw default gateway: %s → %s (agents unchanged)\n", cfg.Default, name)
		if *dry {
			return nil
		}
		cfg.Default = name
		return gateway.SaveConfig(home, cfg)
	}
	plan := service.Plan{Home: home}
	if err := plan.Use(ctx, p, target, model, *env, *check && !*dry, nil); err != nil {
		return err
	}
	return execute(&plan, *dry, true)
}

func execute(plan *service.Plan, dry, backup bool) error {
	plan.Print()
	if dry {
		fmt.Println("Dry run: no configuration written.")
		return nil
	}
	if err := plan.Commit(backup, nil); err != nil {
		return err
	}
	fmt.Println("Done.")
	return nil
}

func cmdDoctor(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	var name string
	fs.StringVar(&name, "a", "all", "agent or all")
	fs.StringVar(&name, "agent", "all", "agent or all")
	var opt service.Checks
	fs.BoolVar(&opt.Online, "online", false, "verify gateway model lists")
	fs.BoolVar(&opt.Probe, "check", false, "also send real model requests (may incur charges)")
	fs.BoolVar(&opt.Fix, "fix", false, "restrict permissions on credential files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: agw doctor [-a agent|all] [--online | --check] [--fix]")
	}
	r, err := service.Diagnose(ctx, home, name, opt)
	if err != nil {
		return err
	}
	fmt.Println(strings.Join(r.Lines, "\n"))
	if r.Problems != 0 {
		return fmt.Errorf("doctor: %d problem(s) found", r.Problems)
	}
	return nil
}
