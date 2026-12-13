package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
	"github.com/kgbow/agw/internal/tui"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	ctx := context.Background()

	if len(args) == 0 {
		return tui.RunWizard(ctx, home)
	}

	switch args[0] {
	case "-h", "--help", "help":
		printUsage()
		return nil
	case "-v", "--version", "version":
		fmt.Printf("agw %s\n", version)
		return nil
	case "login":
		return cmdLogin(home, args[1:])
	case "gateways", "gw":
		return cmdGateways(home)
	case "models":
		return cmdModels(ctx, home, args[1:])
	case "status", "ls":
		return cmdStatus(home)
	case "apply":
		return cmdApply(ctx, home, args[1:])
	case "restore":
		return cmdRestore(home, args[1:])
	case "sync-catalog", "sync":
		return cmdSyncCatalog(ctx, home)
	case "test":
		return cmdTest(ctx, home, args[1:])
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Printf(`agw %s - Wire custom LLM gateways (New API / One API) into local coding agents

Usage:
  agw                                 Launch interactive TUI wizard
  agw login [flags]                   Save or update a gateway profile
  agw gateways                        List saved gateway profiles
  agw models [flags]                  Fetch and list models from the gateway
  agw status                          Show detected agents and current configs
  agw apply [flags]                   Apply gateway + model config non-interactively
  agw restore -a <agent>              Restore the latest backup for an agent
  agw sync-catalog                    Update local models.dev metadata cache
  agw test -a <agent> -m <model>      Send a 1-token probe to verify protocol & routing

Supported agents:
  claude (cc, claude-code)   ~/.claude/settings.json
  codex                      ~/.codex/config.toml
  opencode (oc)              ~/.config/opencode/opencode.json[c]
  pi                         ~/.pi/agent/{models,settings}.json

Environment variables (optional fallback when no profile is saved):
  AGW_BASE_URL, AGW_API_KEY, AGW_PROVIDER_ID

Examples:
  agw
  agw login --name newapi --url https://api.example.com --key sk-xxx
  agw apply -a claude -m claude-sonnet-4-5
  agw apply -a codex -m gpt-5.3-codex --env-key NEWAPI_API_KEY
  agw apply -a opencode -m claude-sonnet-4-5 --models all
  agw apply -a pi -m deepseek-chat --protocol openai-completions
  agw restore -a claude
`, version)
}

func cmdLogin(home string, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	name := fs.String("name", "newapi", "profile name")
	baseURL := fs.String("url", "", "gateway base URL")
	apiKey := fs.String("key", "", "gateway API key")
	provID := fs.String("provider", "", "provider id written into agent configs (defaults to name)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}

	if *baseURL == "" || *apiKey == "" {
		prof, savedName, err := tui.PromptGatewayLogin(home, cfg, *name)
		if err != nil {
			return err
		}
		fmt.Printf("Saved gateway %q (%s) -> %s\n", savedName, prof.BaseURL, gateway.ConfigPath(home))
		return nil
	}

	cfg.Upsert(*name, gateway.Profile{
		BaseURL:    *baseURL,
		APIKey:     *apiKey,
		ProviderID: *provID,
	}, true)
	if err := gateway.SaveConfig(home, cfg); err != nil {
		return err
	}
	savedName := gateway.SanitizeProviderID(*name)
	fmt.Printf("Saved gateway %q (%s) -> %s\n", savedName, cfg.Gateways[savedName].BaseURL, gateway.ConfigPath(home))
	return nil
}

func cmdGateways(home string) error {
	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	names := cfg.Names()
	if len(names) == 0 {
		fmt.Println("No saved gateways. Run `agw login` or `agw` to add one.")
		return nil
	}
	for _, n := range names {
		p := cfg.Gateways[n]
		mark := " "
		if n == cfg.Default {
			mark = "*"
		}
		fmt.Printf("%s %-14s  %-36s  provider=%-10s  key=%s\n",
			mark, n, p.BaseURL, p.ProviderID, maskKey(p.APIKey))
	}
	return nil
}

func cmdModels(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	gwName := fs.String("gateway", "", "saved gateway profile name")
	baseURL := fs.String("url", "", "override gateway base URL")
	apiKey := fs.String("key", "", "override gateway API key")
	filter := fs.String("filter", "", "case-insensitive substring filter")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	prof, _, err := cfg.Resolve(*gwName, *baseURL, *apiKey, "")
	if err != nil {
		return err
	}

	cat := catalog.Default(home)
	models, err := gateway.FetchModels(ctx, prof.BaseURL, prof.APIKey, cat)
	if err != nil {
		return err
	}
	q := strings.ToLower(strings.TrimSpace(*filter))
	count := 0
	for _, m := range models {
		if q != "" && !strings.Contains(strings.ToLower(m.ID), q) {
			continue
		}
		ctxStr := "-"
		if m.ContextWindow > 0 {
			ctxStr = fmt.Sprintf("%d", m.ContextWindow)
		}
		outStr := "-"
		if m.MaxOutput > 0 {
			outStr = fmt.Sprintf("%d", m.MaxOutput)
		}
		effortStr := "-"
		if len(m.Efforts) > 0 {
			effortStr = strings.Join(catalog.ByStrength(m.Efforts), ",")
		}
		fmt.Printf("%-42s  %-18s  ctx=%-8s  out=%-7s  vision=%-5v  efforts=%s\n",
			m.ID, m.Protocol, ctxStr, outStr, m.Vision, effortStr)
		count++
	}
	fmt.Fprintf(os.Stderr, "\nTotal: %d models from %s (catalog: %s)\n", count, prof.BaseURL, cat.Source)
	return nil
}

func cmdStatus(home string) error {
	for _, a := range adapter.All() {
		state := "not found"
		if a.Detect(home) {
			state = "installed"
		}
		fmt.Printf("%-12s [%-9s]  %s\n", a.Name(), state, a.CurrentSummary(home))
		for _, f := range a.TargetFiles(home) {
			fmt.Printf("  file: %s\n", f)
		}
	}
	return nil
}

func cmdApply(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	agentName := fs.String("a", "", "target agent (claude|codex|opencode|pi)")
	agentLong := fs.String("agent", "", "target agent (claude|codex|opencode|pi)")
	modelID := fs.String("m", "", "primary model id")
	modelLong := fs.String("model", "", "primary model id")
	modelsList := fs.String("models", "", "comma-separated model ids or 'all' for OpenCode/Pi picker")
	protoStr := fs.String("protocol", "", "wire protocol override: auto|openai-completions|openai-responses|anthropic-messages")
	envKey := fs.String("env-key", "", "env var name for Codex env_key auth (instead of writing key into config.toml)")
	gwName := fs.String("gateway", "", "saved gateway profile name")
	baseURL := fs.String("url", "", "override gateway base URL")
	apiKey := fs.String("key", "", "override gateway API key")
	provID := fs.String("provider", "", "override provider id written into agent config")
	noBackup := fs.Bool("no-backup", false, "skip automatic config backup")
	doCheck := fs.Bool("check", false, "send a 1-token test request after writing")
	if err := fs.Parse(args); err != nil {
		return err
	}

	chosenAgent := firstNonEmpty(*agentName, *agentLong)
	chosenModel := firstNonEmpty(*modelID, *modelLong)
	if chosenAgent == "" {
		return errors.New("missing required flag: -a / --agent (claude|codex|opencode|pi)")
	}
	if chosenModel == "" {
		return errors.New("missing required flag: -m / --model")
	}

	target, err := adapter.Find(chosenAgent)
	if err != nil {
		return err
	}

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	prof, _, err := cfg.Resolve(*gwName, *baseURL, *apiKey, *provID)
	if err != nil {
		return err
	}

	proto, err := parseProtocol(*protoStr)
	if err != nil {
		return err
	}

	cat := catalog.Default(home)
	primary := gateway.BuildModel(chosenModel, "", nil, cat)
	var synced []gateway.Model

	switch strings.ToLower(strings.TrimSpace(*modelsList)) {
	case "":
		synced = []gateway.Model{primary}
	case "all":
		fetched, err := gateway.FetchModels(ctx, prof.BaseURL, prof.APIKey, cat)
		if err != nil {
			return err
		}
		synced = fetched
		for _, m := range fetched {
			if m.ID == chosenModel {
				primary = m
				break
			}
		}
	default:
		for _, part := range strings.Split(*modelsList, ",") {
			id := strings.TrimSpace(part)
			if id != "" {
				synced = append(synced, gateway.BuildModel(id, "", nil, cat))
			}
		}
	}

	spec := adapter.ApplySpec{
		ProviderID: prof.ProviderID,
		BaseURL:    prof.BaseURL,
		APIKey:     prof.APIKey,
		EnvKey:     strings.TrimSpace(*envKey),
		Primary:    primary,
		Models:     synced,
		Protocol:   proto,
	}

	if !*noBackup {
		snapDir, err := configedit.BackupFiles(target.TargetFiles(home), gateway.BackupDir(home), target.ID())
		if err != nil {
			return fmt.Errorf("backup failed: %w", err)
		}
		fmt.Printf("Backup saved: %s\n", snapDir)
	}

	if err := target.Apply(home, spec); err != nil {
		return err
	}

	fmt.Printf("Applied %s configuration:\n", target.Name())
	for _, line := range target.Preview(home, spec) {
		fmt.Printf("  - %s\n", line)
	}

	if *doCheck {
		probeProto := target.FixedProtocol()
		if probeProto == "" {
			probeProto = spec.Protocol
		}
		if probeProto == "" {
			probeProto = spec.Primary.Protocol
		}
		fmt.Printf("Probing %s (%s) ...\n", spec.Primary.ID, probeProto)
		if err := gateway.ProbeEndpoint(ctx, spec.BaseURL, spec.APIKey, spec.Primary.ID, probeProto); err != nil {
			return fmt.Errorf("probe failed: %w", err)
		}
		fmt.Println("Probe OK!")
	}
	return nil
}

func cmdRestore(home string, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	agentName := fs.String("a", "", "target agent (claude|codex|opencode|pi)")
	agentLong := fs.String("agent", "", "target agent (claude|codex|opencode|pi)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	chosen := firstNonEmpty(*agentName, *agentLong)
	if chosen == "" {
		return errors.New("missing required flag: -a / --agent")
	}
	target, err := adapter.Find(chosen)
	if err != nil {
		return err
	}
	snap, touched, err := configedit.RestoreLatest(gateway.BackupDir(home), target.ID())
	if err != nil {
		return err
	}
	fmt.Printf("Restored %s from %s:\n", target.Name(), snap)
	for _, f := range touched {
		fmt.Printf("  - %s\n", f)
	}
	return nil
}

func cmdSyncCatalog(ctx context.Context, home string) error {
	fmt.Printf("Downloading %s ...\n", catalog.ModelsDevURL)
	dst, count, err := catalog.Sync(ctx, home)
	if err != nil {
		return err
	}
	fmt.Printf("Updated models.dev catalog (%d provider model entries) -> %s\n", count, dst)
	return nil
}

func cmdTest(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	agentName := fs.String("a", "", "agent to determine protocol (claude|codex|opencode|pi)")
	agentLong := fs.String("agent", "", "agent to determine protocol")
	modelID := fs.String("m", "", "model id to test")
	modelLong := fs.String("model", "", "model id to test")
	protoStr := fs.String("protocol", "", "explicit protocol: openai-completions|openai-responses|anthropic-messages")
	gwName := fs.String("gateway", "", "saved gateway profile name")
	baseURL := fs.String("url", "", "override gateway base URL")
	apiKey := fs.String("key", "", "override gateway API key")
	if err := fs.Parse(args); err != nil {
		return err
	}

	chosenModel := firstNonEmpty(*modelID, *modelLong)
	if chosenModel == "" {
		return errors.New("missing required flag: -m / --model")
	}

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	prof, _, err := cfg.Resolve(*gwName, *baseURL, *apiKey, "")
	if err != nil {
		return err
	}

	proto, err := parseProtocol(*protoStr)
	if err != nil {
		return err
	}
	if proto == "" {
		if aName := firstNonEmpty(*agentName, *agentLong); aName != "" {
			target, err := adapter.Find(aName)
			if err != nil {
				return err
			}
			proto = target.FixedProtocol()
		}
	}
	if proto == "" {
		proto = gateway.InferProtocol(chosenModel, "", nil)
	}

	fmt.Printf("Probing %s on %s using %s ...\n", chosenModel, prof.BaseURL, proto)
	if err := gateway.ProbeEndpoint(ctx, prof.BaseURL, prof.APIKey, chosenModel, proto); err != nil {
		return err
	}
	fmt.Println("OK!")
	return nil
}

func parseProtocol(raw string) (gateway.Protocol, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "auto" {
		return gateway.ProtoAuto, nil
	}
	p := gateway.Protocol(s)
	if !slices.Contains(gateway.AllProtocols(), p) {
		return "", fmt.Errorf("invalid protocol %q (expected auto, openai-completions, openai-responses, or anthropic-messages)", raw)
	}
	return p, nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "..." + k[len(k)-4:]
}
