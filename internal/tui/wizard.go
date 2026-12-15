package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/huh"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

const (
	addGatewaySentinel    = "__add_new_gateway__"
	removeManageSentinel  = "__remove_or_manage__"
)

// PromptGatewayLogin interactively asks for gateway details and saves them into cfg.
func PromptGatewayLogin(home string, cfg *gateway.Config, defaultName string) (gateway.Profile, string, error) {
	name := defaultName
	if name == "" {
		name = "newapi"
	}
	var baseURL, apiKey, providerID string
	if existing, ok := cfg.Gateways[name]; ok {
		baseURL = existing.BaseURL
		apiKey = existing.APIKey
		providerID = existing.ProviderID
	}

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Gateway profile name").
				Description("Used as default provider id in agent configs (e.g. newapi, company)").
				Placeholder("newapi").
				Value(&name).
				Validate(func(s string) error {
					if strings.TrimSpace(s) == "" {
						return errors.New("profile name cannot be empty")
					}
					return nil
				}),
			huh.NewInput().
				Title("Gateway Base URL").
				Description("Root URL or /v1 URL (e.g. https://api.example.com)").
				Placeholder("https://api.example.com").
				Value(&baseURL).
				Validate(func(s string) error {
					u := strings.TrimSpace(s)
					if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
						return errors.New("URL must start with http:// or https://")
					}
					return nil
				}),
			huh.NewInput().
				Title("Gateway API Key").
				EchoMode(huh.EchoModePassword).
				Placeholder("sk-...").
				Value(&apiKey).
				Validate(func(s string) error {
					if strings.TrimSpace(s) == "" {
						return errors.New("API key cannot be empty")
					}
					return nil
				}),
			huh.NewInput().
				Title("Provider ID (optional)").
				Description("Leave blank to reuse the profile name").
				Placeholder(gateway.SanitizeProviderID(name)).
				Value(&providerID),
		),
	)
	if err := form.Run(); err != nil {
		return gateway.Profile{}, "", err
	}

	p := gateway.Profile{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		ProviderID: providerID,
	}
	cfg.Upsert(name, p, true)
	if err := gateway.SaveConfig(home, cfg); err != nil {
		return gateway.Profile{}, "", err
	}
	savedName := gateway.SanitizeProviderID(name)
	return cfg.Gateways[savedName], savedName, nil
}

// RunWizard runs the end-to-end interactive setup flow:
// select/add gateway -> fetch models -> select agent -> pick model(s) -> preview & apply.
func RunWizard(ctx context.Context, home string) error {
	cfg, err := gateway.LoadConfig(home)
	if err != nil {
		return err
	}

	var prof gateway.Profile
	var profName string

	names := cfg.Names()
	if len(names) == 0 {
		// Try env vars first; if absent, guide through login.
		if envProf, _, envErr := cfg.Resolve("", "", "", ""); envErr == nil {
			prof = envProf
			profName = "env"
			fmt.Printf("Using gateway from environment: %s\n", prof.BaseURL)
		} else {
			fmt.Println("No saved gateway found. Let's add your custom gateway first.")
			prof, profName, err = PromptGatewayLogin(home, cfg, "newapi")
			if err != nil {
				return err
			}
			fmt.Printf("Saved gateway %q to %s\n\n", profName, gateway.ConfigPath(home))
		}
	} else {
		opts := make([]huh.Option[string], 0, len(names)+1)
		for _, n := range names {
			g := cfg.Gateways[n]
			label := fmt.Sprintf("%s  (%s)", n, g.BaseURL)
			if n == cfg.Default {
				label += " [default]"
			}
			opts = append(opts, huh.NewOption(label, n))
		}
		opts = append(opts,
			huh.NewOption("+ Add / update a gateway", addGatewaySentinel),
			huh.NewOption("- Remove provider from agent(s) / delete saved gateway", removeManageSentinel),
		)

		selected := cfg.Default
		if selected == "" {
			selected = names[0]
		}
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title("Select gateway or action").
					Options(opts...).
					Value(&selected),
			),
		).Run(); err != nil {
			return err
		}

		switch selected {
		case removeManageSentinel:
			return runRemoveMenu(home, cfg)
		case addGatewaySentinel:
			prof, profName, err = PromptGatewayLogin(home, cfg, "")
			if err != nil {
				return err
			}
		default:
			prof = cfg.Gateways[selected]
			profName = selected
		}
	}

	cat := catalog.Default(home)
	fmt.Printf("Fetching models from %s/v1/models (catalog: %s) ...\n", prof.BaseURL, cat.Source)
	models, err := gateway.FetchModels(ctx, prof.BaseURL, prof.APIKey, cat)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		return errors.New("gateway returned 0 models")
	}
	fmt.Printf("Found %d models.\n\n", len(models))

	// Step 2: Select target agent.
	allAgents := adapter.All()
	agentOpts := make([]huh.Option[string], 0, len(allAgents))
	defaultAgent := allAgents[0].ID()
	foundInstalled := false
	for _, a := range allAgents {
		badge := "not found"
		if a.Detect(home) {
			badge = "installed"
			if !foundInstalled {
				defaultAgent = a.ID()
				foundInstalled = true
			}
		}
		label := fmt.Sprintf("%-12s [%-9s]  %s", a.Name(), badge, a.CurrentSummary(home))
		agentOpts = append(agentOpts, huh.NewOption(label, a.ID()))
	}

	chosenAgentID := defaultAgent
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Select target agent").
				Options(agentOpts...).
				Value(&chosenAgentID),
		),
	).Run(); err != nil {
		return err
	}

	target, err := adapter.Find(chosenAgentID)
	if err != nil {
		return err
	}

	// Step 3: Select primary model (with fuzzy filter).
	modelByID := make(map[string]gateway.Model, len(models))
	modelOpts := make([]huh.Option[string], 0, len(models))
	for _, m := range models {
		modelByID[m.ID] = m
		label := fmt.Sprintf("%-40s [%s%s]", m.ID, m.Protocol, formatModelMeta(m))
		modelOpts = append(modelOpts, huh.NewOption(label, m.ID))
	}

	primaryID := models[0].ID
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title(fmt.Sprintf("Select primary model for %s (type / to filter)", target.Name())).
				Options(modelOpts...).
				Filtering(true).
				Height(14).
				Value(&primaryID),
		),
	).Run(); err != nil {
		return err
	}

	spec := adapter.ApplySpec{
		ProviderID: prof.ProviderID,
		BaseURL:    prof.BaseURL,
		APIKey:     prof.APIKey,
		Primary:    modelByID[primaryID],
	}

	// Step 4: Agent-specific options.
	if target.ID() == "codex" {
		authMode := "token"
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title("Codex authentication mode").
					Options(
						huh.NewOption("Write API key in config.toml (experimental_bearer_token)", "token"),
						huh.NewOption("Reference environment variable (env_key)", "env"),
					).
					Value(&authMode),
			),
		).Run(); err != nil {
			return err
		}
		if authMode == "env" {
			envName := "NEWAPI_API_KEY"
			if err := huh.NewForm(
				huh.NewGroup(
					huh.NewInput().
						Title("Environment variable name for Codex env_key").
						Placeholder("NEWAPI_API_KEY").
						Value(&envName).
						Validate(func(s string) error {
							if strings.TrimSpace(s) == "" {
								return errors.New("env var name cannot be empty")
							}
							return nil
						}),
				),
			).Run(); err != nil {
				return err
			}
			spec.EnvKey = strings.TrimSpace(envName)
		}
	}

	if target.SupportsProtocolPick() {
		protoChoice := string(gateway.ProtoAuto)
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title(fmt.Sprintf("Wire protocol for %s", target.Name())).
					Options(
						huh.NewOption("Auto per model (Recommended: claude->messages, gpt-5/codex->responses, rest->chat)", string(gateway.ProtoAuto)),
						huh.NewOption("OpenAI Chat Completions (/v1/chat/completions)", string(gateway.ProtoOpenAIChat)),
						huh.NewOption("OpenAI Responses (/v1/responses)", string(gateway.ProtoOpenAIResponses)),
						huh.NewOption("Anthropic Messages (/v1/messages)", string(gateway.ProtoAnthropic)),
					).
					Value(&protoChoice),
			),
		).Run(); err != nil {
			return err
		}
		spec.Protocol = gateway.Protocol(protoChoice)
	}

	if target.SupportsMultiModel() {
		syncMode := "all"
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title(fmt.Sprintf("Models to sync into %s model picker", target.Name())).
					Options(
						huh.NewOption(fmt.Sprintf("All fetched models (%d)", len(models)), "all"),
						huh.NewOption("Pick specific models (multi-select)", "pick"),
						huh.NewOption("Only primary model (1)", "primary"),
					).
					Value(&syncMode),
			),
		).Run(); err != nil {
			return err
		}

		switch syncMode {
		case "all":
			spec.Models = models
		case "pick":
			picked := []string{primaryID}
			if err := huh.NewForm(
				huh.NewGroup(
					huh.NewMultiSelect[string]().
						Title("Select models to include in picker (Space to toggle, / to filter)").
						Options(modelOpts...).
						Filterable(true).
						Height(14).
						Value(&picked),
				),
			).Run(); err != nil {
				return err
			}
			for _, id := range picked {
				if m, ok := modelByID[id]; ok {
					spec.Models = append(spec.Models, m)
				}
			}
		case "primary":
			spec.Models = []gateway.Model{spec.Primary}
		}
	}

	// Step 5: Preview & confirm.
	fmt.Printf("\nPlanned changes for %s (gateway: %s):\n", target.Name(), profName)
	for _, line := range target.Preview(home, spec) {
		fmt.Printf("  - %s\n", line)
	}
	fmt.Println()

	confirm := true
	runProbe := false
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title("Backup existing config and apply changes?").
				Value(&confirm),
			huh.NewConfirm().
				Title("Run 1-token connectivity check after writing?").
				Value(&runProbe),
		),
	).Run(); err != nil {
		return err
	}
	if !confirm {
		fmt.Println("Cancelled. Nothing was modified.")
		return nil
	}

	snapDir, err := configedit.BackupFiles(target.TargetFiles(home), gateway.BackupDir(home), target.ID())
	if err != nil {
		return fmt.Errorf("backup failed: %w", err)
	}
	if err := target.Apply(home, spec); err != nil {
		return fmt.Errorf("apply failed: %w", err)
	}

	fmt.Printf("\nApplied configuration to %s!\n", target.Name())
	fmt.Printf("Backup saved at: %s\n", snapDir)
	fmt.Printf("To rollback:     agw restore -a %s\n", target.ID())
	if spec.EnvKey != "" {
		fmt.Printf("Reminder:        export %s=\"%s\"\n", spec.EnvKey, maskKey(spec.APIKey))
	}

	if runProbe {
		proto := effectiveProbeProtocol(target, spec)
		fmt.Printf("\nTesting %s via %s ...\n", spec.Primary.ID, proto)
		if err := gateway.ProbeEndpoint(ctx, spec.BaseURL, spec.APIKey, spec.Primary.ID, proto); err != nil {
			fmt.Printf("Probe FAILED: %v\n", err)
		} else {
			fmt.Println("Probe OK! Gateway accepted the request.")
		}
	}
	return nil
}

func effectiveProbeProtocol(target adapter.Adapter, spec adapter.ApplySpec) gateway.Protocol {
	if p := target.FixedProtocol(); p != "" {
		return p
	}
	if spec.Protocol != "" {
		return spec.Protocol
	}
	if spec.Primary.Protocol != "" {
		return spec.Primary.Protocol
	}
	return gateway.ProtoOpenAIChat
}

func runRemoveMenu(home string, cfg *gateway.Config) error {
	action := "agent"
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("What would you like to remove?").
				Options(
					huh.NewOption("Remove a provider from agent config(s) (keeps other providers)", "agent"),
					huh.NewOption("Delete a saved gateway profile from agw", "gateway"),
				).
				Value(&action),
		),
	).Run(); err != nil {
		return err
	}

	if action == "gateway" {
		names := cfg.Names()
		if len(names) == 0 {
			fmt.Println("No saved gateway profiles.")
			return nil
		}
		opts := make([]huh.Option[string], 0, len(names))
		for _, n := range names {
			g := cfg.Gateways[n]
			opts = append(opts, huh.NewOption(fmt.Sprintf("%s  (%s, provider=%s)", n, g.BaseURL, g.ProviderID), n))
		}
		chosen := names[0]
		purge := false
		confirm := true
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title("Select saved gateway profile to delete").
					Options(opts...).
					Value(&chosen),
				huh.NewConfirm().
					Title("Also purge this provider from all agent configs (Claude/Codex/OpenCode/Pi)?").
					Value(&purge),
				huh.NewConfirm().
					Title("Confirm deletion?").
					Value(&confirm),
			),
		).Run(); err != nil {
			return err
		}
		if !confirm {
			fmt.Println("Cancelled.")
			return nil
		}
		deleted, key, ok := cfg.Delete(chosen)
		if !ok {
			return fmt.Errorf("gateway %q not found", chosen)
		}
		if err := gateway.SaveConfig(home, cfg); err != nil {
			return err
		}
		fmt.Printf("Deleted saved gateway %q (%s)\n", key, deleted.BaseURL)
		if purge {
			return RemoveFromAgents(home, adapter.All(), adapter.RemoveSpec{
				ProviderID: deleted.ProviderID,
				BaseURL:    deleted.BaseURL,
			}, true)
		}
		return nil
	}

	// Remove a provider from one agent or all agents.
	allAgents := adapter.All()
	agentOpts := make([]huh.Option[string], 0, len(allAgents)+1)
	for _, a := range allAgents {
		agentOpts = append(agentOpts, huh.NewOption(fmt.Sprintf("%-12s  %s", a.Name(), a.CurrentSummary(home)), a.ID()))
	}
	agentOpts = append(agentOpts, huh.NewOption("All agents", "all"))

	chosenAgent := allAgents[0].ID()
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Select agent to clean up").
				Options(agentOpts...).
				Value(&chosenAgent),
		),
	).Run(); err != nil {
		return err
	}

	var targets []adapter.Adapter
	if chosenAgent == "all" {
		targets = allAgents
	} else {
		a, err := adapter.Find(chosenAgent)
		if err != nil {
			return err
		}
		targets = []adapter.Adapter{a}
	}

	// Claude alone needs no provider selection: confirm and unwire directly.
	if len(targets) == 1 && targets[0].ID() == "claude" {
		confirm := true
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewConfirm().
					Title("Remove custom gateway env vars from Claude Code (keeps permissions/MCP)?").
					Value(&confirm),
			),
		).Run(); err != nil {
			return err
		}
		if !confirm {
			fmt.Println("Cancelled.")
			return nil
		}
		return RemoveFromAgents(home, targets, adapter.RemoveSpec{}, true)
	}

	// Collect candidate provider IDs from target agents + saved gateways.
	var candidates []string
	addCand := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(candidates, p) {
			candidates = append(candidates, p)
		}
	}
	for _, a := range targets {
		if a.ID() == "claude" {
			continue
		}
		for _, p := range a.ConfiguredProviders(home) {
			addCand(p)
		}
	}
	for _, n := range cfg.Names() {
		addCand(cfg.Gateways[n].ProviderID)
	}

	var provID string
	if len(candidates) > 0 {
		pOpts := make([]huh.Option[string], 0, len(candidates))
		for _, c := range candidates {
			pOpts = append(pOpts, huh.NewOption(c, c))
		}
		provID = candidates[0]
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title("Select provider ID to remove").
					Options(pOpts...).
					Value(&provID),
			),
		).Run(); err != nil {
			return err
		}
	} else {
		if err := huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Provider ID to remove").
					Value(&provID).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return errors.New("provider ID cannot be empty")
						}
						return nil
					}),
			),
		).Run(); err != nil {
			return err
		}
	}

	// Look up matching BaseURL from saved gateways so `-a all` can safely match Claude Code too.
	var baseURL string
	for _, n := range cfg.Names() {
		g := cfg.Gateways[n]
		if g.ProviderID == provID || n == provID {
			baseURL = g.BaseURL
			break
		}
	}

	confirm := true
	if err := huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title(fmt.Sprintf("Backup and remove provider %q from %s?", provID, chosenAgent)).
				Value(&confirm),
		),
	).Run(); err != nil {
		return err
	}
	if !confirm {
		fmt.Println("Cancelled.")
		return nil
	}

	return RemoveFromAgents(home, targets, adapter.RemoveSpec{
		ProviderID: provID,
		BaseURL:    baseURL,
	}, true)
}

// RemoveFromAgents backs up and executes targeted removal across one or more adapters.
func RemoveFromAgents(home string, targets []adapter.Adapter, spec adapter.RemoveSpec, doBackup bool) error {
	anyRemoved := false
	for _, a := range targets {
		var snapDir string
		if doBackup {
			var err error
			snapDir, err = configedit.BackupFiles(a.TargetFiles(home), gateway.BackupDir(home), a.ID())
			if err != nil {
				return fmt.Errorf("backup %s failed: %w", a.Name(), err)
			}
		}
		removed, details, err := a.Remove(home, spec)
		if err != nil {
			return fmt.Errorf("remove from %s failed: %w", a.Name(), err)
		}
		if !removed {
			if snapDir != "" {
				_ = os.RemoveAll(snapDir)
			}
			continue
		}
		anyRemoved = true
		fmt.Printf("Removed from %s:\n", a.Name())
		for _, line := range details {
			fmt.Printf("  - %s\n", line)
		}
		if snapDir != "" {
			fmt.Printf("  - backup: %s\n", snapDir)
		}
	}
	if !anyRemoved {
		if spec.ProviderID != "" {
			fmt.Printf("Nothing matching provider %q was found in the selected agent(s).\n", spec.ProviderID)
		} else {
			fmt.Println("No custom gateway configuration found to remove.")
		}
	}
	return nil
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "..." + k[len(k)-4:]
}

func formatModelMeta(m gateway.Model) string {
	var parts []string
	if m.ContextWindow > 0 {
		parts = append(parts, "ctx:"+formatTokens(m.ContextWindow))
	}
	if m.MaxOutput > 0 {
		parts = append(parts, "out:"+formatTokens(m.MaxOutput))
	}
	if len(parts) == 0 {
		return ""
	}
	return "  " + strings.Join(parts, " ")
}

func formatTokens(n int) string {
	if n >= 1000000 && n%1000000 == 0 {
		return fmt.Sprintf("%dM", n/1000000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}
