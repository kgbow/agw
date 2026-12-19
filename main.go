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
	"github.com/kgbow/agw/internal/service"
	"github.com/kgbow/agw/internal/tui"
	"github.com/kgbow/agw/internal/updater"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) && !tui.Cancelled(err) {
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
	case "logout", "delete-gateway":
		return cmdLogout(home, args[1:])
	case "gateways", "gw":
		return cmdGateways(home)
	case "models":
		return cmdModels(ctx, home, args[1:])
	case "status", "ls":
		return cmdStatus(home)
	case "switch":
		return cmdSwitch(ctx, home, args[1:])
	case "use":
		return cmdUse(ctx, home, args[1:])
	case "doctor":
		return cmdDoctor(ctx, home, args[1:])
	case "apply":
		return cmdApply(ctx, home, args[1:])
	case "remove", "rm", "unwire":
		return cmdRemove(home, args[1:])
	case "restore":
		return cmdRestore(home, args[1:])
	case "sync-catalog", "sync":
		return cmdSyncCatalog(ctx, home)
	case "update", "self-update":
		return cmdUpdate(ctx, args[1:])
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
  agw                                 Open local dashboard
  agw login [flags]                   Save or update a gateway profile
  agw logout [flags] <name>           Delete a saved gateway profile (optional --purge)
  agw gateways                        List saved gateway profiles
  agw models [flags]                  Fetch and list models from the gateway
  agw status                          Show detected agents and current configs
  agw switch [agent] [model]          Change model on the active provider (--previous)
  agw use NAME [-a agent|all]         Set agw default or switch targeted agents
  agw doctor [-a agent|all]           Check configs (--online, --check, --fix)
  agw apply [flags]                   Apply gateway + model config non-interactively
  agw remove -a <agent|all> [-p <id>] Remove a specific provider/gateway from agent(s)
  agw restore -a <agent>              Restore the latest full-file backup for an agent
  agw sync-catalog                    Update local models.dev metadata cache
  agw update [flags]                  Self-update agw binary from GitHub Releases
  agw test -a <agent> -m <model>      Send a minimal probe to verify protocol & routing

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
  agw switch codex gpt-5.3-codex
  agw use company -a all --dry-run
  agw doctor --online
  agw apply -a claude -m claude-sonnet-4-5
  agw apply -a codex -m gpt-5.3-codex --env-key NEWAPI_API_KEY
  agw apply -a opencode -m claude-sonnet-4-5 --models all
  agw apply -a pi -m deepseek-chat --protocol openai-completions
  agw remove -a pi -p newapi
  agw remove -a all -g newapi
  agw logout newapi --purge
  agw restore -a claude
  agw update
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

	if err := cfg.Upsert(*name, gateway.Profile{
		BaseURL:    *baseURL,
		APIKey:     *apiKey,
		ProviderID: *provID,
	}, true); err != nil {
		return err
	}
	if err := gateway.SaveConfig(home, cfg); err != nil {
		return err
	}
	savedName := gateway.ProfileName(*name)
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
	offline := fs.Bool("offline", false, "use cached gateway models")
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
	models, err := gateway.Models(ctx, home, prof, !*offline, *offline)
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
			state = "detected"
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
	dry := fs.Bool("dry-run", false, "preview changes")
	offline := fs.Bool("offline", false, "do not fetch gateway metadata")
	doCheck := fs.Bool("check", false, "send a minimal test request before writing (may incur charges)")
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
	keyOverride := *apiKey
	if *envKey != "" && target.ID() == "codex" && *doCheck {
		key, err := service.EffectiveKey(adapter.ApplySpec{EnvKey: strings.TrimSpace(*envKey)})
		if err != nil {
			return err
		}
		keyOverride = key
	}
	prof, _, err := cfg.Resolve(*gwName, *baseURL, keyOverride, *provID)
	if err != nil {
		return err
	}
	proto, err := parseProtocol(*protoStr)
	if err != nil {
		return err
	}

	if *offline && *doCheck {
		return errors.New("--offline and --check are mutually exclusive")
	}
	if *modelsList != "" && !target.SupportsMultiModel() {
		return errors.New("--models is for OpenCode and Pi")
	}
	all := strings.EqualFold(strings.TrimSpace(*modelsList), "all")
	var fetched []gateway.Model
	if all || target.SupportsMultiModel() || *doCheck {
		fetched, err = gateway.Models(ctx, home, prof, all && !*offline, *offline)
		if err != nil && all {
			return err
		}
		if err != nil && !*offline {
			fmt.Fprintln(os.Stderr, "Model list unavailable; using local metadata.")
		}
	}
	if !target.SupportsMultiModel() && !*doCheck {
		// Fixed-protocol agents need no extra network request when metadata is absent.
		fetched, _ = gateway.Models(ctx, home, prof, false, true)
	}
	primary := service.ResolveModel(home, fetched, chosenModel)
	var synced []gateway.Model
	if all {
		synced = fetched
	} else {
		for _, part := range strings.Split(*modelsList, ",") {
			if id := strings.TrimSpace(part); id != "" {
				synced = append(synced, service.ResolveModel(home, fetched, id))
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

	plan := service.Plan{Home: home}
	if err := plan.Apply(ctx, target, spec, *doCheck && !*dry); err != nil {
		return err
	}
	return execute(&plan, *dry, !*noBackup)
}

func cmdLogout(home string, args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	nameFlag := fs.String("name", "", "saved gateway profile name")
	purge := fs.Bool("purge", false, "also remove this provider/gateway from all agent configs")
	noBackup := fs.Bool("no-backup", false, "skip automatic backup when --purge modifies agent configs")
	if err := fs.Parse(flagsFirst(args, map[string]bool{"purge": true, "no-backup": true})); err != nil {
		return err
	}

	targetName := strings.TrimSpace(*nameFlag)
	if targetName == "" && fs.NArg() > 0 {
		targetName = strings.TrimSpace(fs.Arg(0))
	}
	if targetName == "" {
		return errors.New("usage: agw logout <gateway-name> [--purge]")
	}

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	deleted, key, ok := cfg.Delete(targetName)
	if !ok {
		return fmt.Errorf("gateway profile %q not found", targetName)
	}
	if err := service.DeleteGateway(home, cfg, deleted, *purge, !*noBackup); err != nil {
		return err
	}
	fmt.Printf("Deleted saved gateway %q (%s)\n", key, deleted.BaseURL)
	return nil
}

func cmdRemove(home string, args []string) error {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	agentShort := fs.String("a", "", "target agent (claude|codex|opencode|pi|all)")
	agentLong := fs.String("agent", "", "target agent (claude|codex|opencode|pi|all)")
	provShort := fs.String("p", "", "provider id to remove")
	provLong := fs.String("provider", "", "provider id to remove")
	gwShort := fs.String("g", "", "saved gateway profile name to remove")
	gwLong := fs.String("gateway", "", "saved gateway profile name to remove")
	dry := fs.Bool("dry-run", false, "preview removal")
	noBackup := fs.Bool("no-backup", false, "skip automatic config backup before removal")
	if err := fs.Parse(flagsFirst(args, map[string]bool{"no-backup": true, "dry-run": true})); err != nil {
		return err
	}

	chosenAgent := firstNonEmpty(*agentShort, *agentLong)
	if chosenAgent == "" {
		return errors.New("missing required flag: -a / --agent (claude|codex|opencode|pi|all)")
	}

	var targets []adapter.Adapter
	if strings.EqualFold(chosenAgent, "all") {
		targets = adapter.All()
	} else {
		a, err := adapter.Find(chosenAgent)
		if err != nil {
			return err
		}
		targets = []adapter.Adapter{a}
	}

	provID := firstNonEmpty(*provShort, *provLong)
	gwName := firstNonEmpty(*gwShort, *gwLong)
	var baseURL, matchKey string

	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}
	if gwName != "" {
		g, ok := cfg.Gateways[gateway.ProfileName(gwName)]
		if !ok {
			return fmt.Errorf("unknown gateway %q", gwName)
		}
		if provID != "" && provID != g.ProviderID {
			return errors.New("provider and gateway do not match")
		}
		provID, baseURL, matchKey = g.ProviderID, g.BaseURL, g.APIKey
	} else if provID != "" {
		if gateway.SanitizeProviderID(provID) != provID {
			return errors.New("use the exact provider ID shown by agw status")
		}
		for _, g := range cfg.Gateways {
			if g.ProviderID == provID {
				baseURL, matchKey = g.BaseURL, g.APIKey
				break
			}
		}
	}
	needsProv := false
	for _, a := range targets {
		if a.ID() != "claude" {
			needsProv = true
			break
		}
	}
	if needsProv && provID == "" {
		var hints []string
		for _, a := range targets {
			if a.ID() == "claude" {
				continue
			}
			if ps := a.ConfiguredProviders(home); len(ps) > 0 {
				hints = append(hints, fmt.Sprintf("%s=%v", a.ID(), ps))
			}
		}
		if len(hints) > 0 {
			return fmt.Errorf("missing -p / --provider (or -g / --gateway); configured providers: %s", strings.Join(hints, ", "))
		}
		return errors.New("missing required flag: -p / --provider (or -g / --gateway)")
	}

	plan, err := service.RemovalPlan(home, targets, adapter.RemoveSpec{
		ProviderID: provID,
		BaseURL:    baseURL,
		APIKey:     matchKey,
	})
	if err != nil {
		return err
	}
	return execute(plan, *dry, !*noBackup)
}

func cmdUpdate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "only check latest release version without updating")
	targetVer := fs.String("version", "", "target version tag (defaults to latest)")
	proxy := fs.String("proxy", "", "GitHub mirror/proxy prefix (or set GH_PROXY)")
	force := fs.Bool("force", false, "re-download even if already on target version")
	if err := fs.Parse(flagsFirst(args, map[string]bool{"check": true, "force": true})); err != nil {
		return err
	}

	fmt.Printf("Checking releases (current: %s) ...\n", version)
	res, err := updater.Run(ctx, updater.Options{
		CurrentVersion: version,
		TargetVersion:  *targetVer,
		Proxy:          *proxy,
		CheckOnly:      *checkOnly,
		Force:          *force,
	})
	if err != nil {
		return err
	}
	if res.AlreadyCurrent {
		fmt.Printf("agw is already up to date (%s).\n", res.TargetVersion)
		return nil
	}
	if *checkOnly {
		fmt.Printf("Update available: %s -> %s (run `agw update` to install)\n", version, res.TargetVersion)
		return nil
	}
	fmt.Printf("Updated agw: %s -> %s (%s)\n", version, res.TargetVersion, res.ExePath)
	return nil
}

// flagsFirst moves flag tokens ahead of positional arguments so commands like
// `agw logout newapi --purge` work regardless of argument order.
func flagsFirst(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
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

	proto, err := parseProtocol(*protoStr)
	if err != nil {
		return err
	}
	var target adapter.Adapter
	if name := firstNonEmpty(*agentName, *agentLong); name != "" {
		target, err = adapter.Find(name)
		if err != nil {
			return err
		}
	}
	var prof gateway.Profile
	if target != nil && *gwName == "" && *baseURL == "" && *apiKey == "" {
		state, err := adapter.ReadState(home, target)
		if err != nil {
			return err
		}
		if state.Defined && state.URL != "" {
			if state.Key == "" {
				return fmt.Errorf("missing credential for %s (env_key=%s)", target.Name(), state.EnvKey)
			}
			prof = gateway.Profile{BaseURL: gateway.NormalizeBaseURL(state.URL), APIKey: state.Key}
			if chosenModel == state.Model && proto == "" {
				proto = state.Protocol
			}
		}
	}
	if prof.BaseURL == "" {
		cfg, err := gateway.LoadConfig(home)
		if err != nil {
			return err
		}
		prof, _, err = cfg.Resolve(*gwName, *baseURL, *apiKey, "")
		if err != nil {
			return err
		}
	}
	models, _ := gateway.Models(ctx, home, prof, false, false)
	proto, err = service.Protocol(target, service.ResolveModel(home, models, chosenModel), proto)
	if err != nil {
		return err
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
