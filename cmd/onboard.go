package cmd

import (
	"embed"
	"fmt"
	"github.com/linanwx/nagobot/prompts"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/linanwx/nagobot/agent"
	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/provider"
)

//go:embed all:templates
var templateFS embed.FS

var onboardCmd = &cobra.Command{
	Use:   "onboard",
	Short: "Initialize nagobot configuration and workspace",
	Long:  `Create or reconfigure nagobot configuration and workspace interactively.`,
	RunE:  runOnboard,
}

func init() {
	onboardCmd.Flags().Bool("sync", false, "Skip configuration wizard, only sync template files to workspace")
	rootCmd.AddCommand(onboardCmd)
}

const backSentinel = "__back__"

// providerURLs maps provider names to their API key portal URLs.
var providerURLs = map[string]string{
	"openai":          "https://platform.openai.com/api-keys",
	"deepseek":        "https://platform.deepseek.com",
	"openrouter":      "https://openrouter.ai/keys",
	"opencode-go":     "https://opencode.ai/auth",
	"moonshot-cn":     "https://platform.moonshot.cn",
	"moonshot-global": "https://platform.moonshot.ai",
	"zhipu-cn":        "https://open.bigmodel.cn",
	"zhipu-global":    "https://z.ai",
}

func runOnboard(cmd *cobra.Command, _ []string) error {
	syncOnly, _ := cmd.Flags().GetBool("sync")
	if syncOnly {
		return runSync()
	}

	configPath, err := config.ConfigPath()
	if err != nil {
		return err
	}

	// Load existing config as defaults, or start fresh.
	existing, _ := config.Load()
	if existing == nil {
		existing = config.DefaultConfig()
	}
	defaults := loadOnboardDefaults(existing)

	// --- interactive wizard ---

	var (
		selectedProvider = defaults.provider
		selectedModel    = defaults.model
		configureTG      bool
	)

	// Step 1+2: select default provider + model
	if defaults.provider != "" && defaults.model != "" {
		keepDefault := true
		err = huh.NewForm(huh.NewGroup(
			huh.NewConfirm().
				Title(fmt.Sprintf("Keep current default (%s/%s)?", defaults.provider, defaults.model)).
				Value(&keepDefault),
		)).Run()
		if err != nil {
			return err
		}
		if !keepDefault {
			selectedProvider = ""
			selectedModel = ""
		}
	}
	if selectedProvider == "" || selectedModel == "" {
		for {
			providerOptions := buildProviderOptions()
			err = huh.NewForm(
				huh.NewGroup(
					huh.NewSelect[string]().
						Title("Choose your default LLM provider").
						Description("nagobot supports multiple LLM providers. Choose one to get started.\nRecommend: openrouter + google/gemini-3.7-flash").
						Options(providerOptions...).
						Value(&selectedProvider),
				),
			).Run()
			if err != nil {
				return err
			}
			if selectedProvider != defaults.provider {
				selectedModel = ""
			}
			modelOptions := buildModelOptions(selectedProvider, "")
			modelOptions = append(modelOptions, huh.NewOption("← Back", backSentinel))
			selectedModel = ""
			err = huh.NewForm(
				huh.NewGroup(
					huh.NewSelect[string]().
						Title("Choose default model for " + selectedProvider).
						Description("Only whitelisted models are supported. The first option is the recommended default.").
						Options(modelOptions...).
						Value(&selectedModel),
				),
			).Run()
			if err != nil {
				return err
			}
			if selectedModel != backSentinel {
				break
			}
		}
	}

	// Step 3: Per-specialty override (deduplicated across agents)
	defaultLabel := selectedProvider + " / " + selectedModel
	groups := groupAgentModelSlots(scanAgentModelSlots())
	modelOverrides := make(map[string]*config.ModelConfig)
	for _, g := range groups {
		agentsLabel := strings.Join(g.AgentNames, ", ")

		// Check existing override from prior onboard.
		var existingMC *config.ModelConfig
		if r := config.FindModelRule(existing.Thread.Models, config.ModelRuleSpecialty, g.ModelType); r != nil && r.Executor == "" {
			existingMC = &config.ModelConfig{Provider: r.Provider, ModelType: r.ModelType}
		}

		// Restricted specialty: the global default may not satisfy the
		// constraint, so never fall through to it — always write an explicit
		// rule chosen from the whitelist.
		if provider.SpecialtyRestricted(g.ModelType) {
			mc, err := selectRestrictedSpecialtyModel(g.ModelType, agentsLabel, existingMC)
			if err != nil {
				return err
			}
			// nil = optional specialty left disabled: write no rule so the
			// feature stays off (it never falls back to the default model).
			if mc != nil {
				modelOverrides[g.ModelType] = mc
			}
			continue
		}
		hasExistingOverride := existingMC != nil &&
			(existingMC.Provider != selectedProvider || existingMC.ModelType != selectedModel)

		if !hasExistingOverride {
			// No prior override: 2-choice (use default / pick new).
			useDefault := true
			err = huh.NewForm(huh.NewGroup(
				huh.NewConfirm().
					Title(fmt.Sprintf("Model '%s' (used by: %s): use default (%s)?", g.ModelType, agentsLabel, defaultLabel)).
					Value(&useDefault),
			)).Run()
			if err != nil {
				return err
			}
			if useDefault {
				// Don't write explicit entry — let it fall through to outer default.
				// This way, changing the default later automatically applies here too.
				continue
			}
		} else {
			// Has prior override: 3-choice (keep / default / new).
			choice := "keep"
			currentLabel := existingMC.Provider + " / " + existingMC.ModelType
			err = huh.NewForm(huh.NewGroup(
				huh.NewSelect[string]().
					Title(fmt.Sprintf("Model '%s' (used by: %s):", g.ModelType, agentsLabel)).
					Options(
						huh.NewOption("Keep current ("+currentLabel+")", "keep"),
						huh.NewOption("Use default ("+defaultLabel+")", "default"),
						huh.NewOption("Choose different", "new"),
					).
					Value(&choice),
			)).Run()
			if err != nil {
				return err
			}
			if choice == "keep" {
				modelOverrides[g.ModelType] = existingMC
				continue
			}
			if choice == "default" {
				// Don't write explicit entry — let it fall through to outer default.
				continue
			}
		}

		// Pick new provider + model for this model type.
		var overrideProvider, overrideModel string
		for {
			err = huh.NewForm(huh.NewGroup(
				huh.NewSelect[string]().
					Title(fmt.Sprintf("Choose provider for '%s' (used by: %s)", g.ModelType, agentsLabel)).
					Options(buildProviderOptions()...).
					Value(&overrideProvider),
			)).Run()
			if err != nil {
				return err
			}
			modelOpts := buildModelOptions(overrideProvider, g.ModelType)
			modelOpts = append(modelOpts, huh.NewOption("← Back", backSentinel))
			overrideModel = ""
			err = huh.NewForm(huh.NewGroup(
				huh.NewSelect[string]().
					Title(fmt.Sprintf("Choose model for '%s' (used by: %s)", g.ModelType, agentsLabel)).
					Options(modelOpts...).
					Value(&overrideModel),
			)).Run()
			if err != nil {
				return err
			}
			if overrideModel != backSentinel {
				break
			}
		}
		modelOverrides[g.ModelType] = &config.ModelConfig{
			Provider: overrideProvider, ModelType: overrideModel,
		}
	}

	// Step 4: Authentication for all unique providers.
	uniqueProviders := collectUniqueProviders(selectedProvider, modelOverrides)
	for _, provName := range uniqueProviders {
		if err := authenticateProvider(existing, provName); err != nil {
			return err
		}
	}

	// Step 5: optional Telegram
	configureTG = defaults.tgToken != ""
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title("Configure Telegram bot?").
				Description("You can skip and configure later in config.yaml.").
				Value(&configureTG),
		),
	).Run()
	if err != nil {
		return err
	}

	tgToken := defaults.tgToken
	tgAllowedIDs := defaults.tgAllowedIDs
	if configureTG {
		err = huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Telegram Bot Token").
					Description("Open @BotFather on Telegram, run /newbot, and paste the token here.").
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("bot token is required")
						}
						return nil
					}).
					Value(&tgToken),
				huh.NewInput().
					Title("Allowed User IDs").
					Description("Open @userinfobot for each user, paste their IDs comma-separated. Leave empty to allow all.").
					Value(&tgAllowedIDs),
			),
		).Run()
		if err != nil {
			return err
		}
	}

	// Step 6: optional Discord
	configureDiscord := defaults.discordToken != ""
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title("Configure Discord bot?").
				Description("Setup: https://discord.com/developers/applications → New Application → Bot → Reset Token.\nEnable MESSAGE CONTENT INTENT under Privileged Gateway Intents.\nOAuth2 → URL Generator → scope: bot → permissions: Send Messages, Add Reactions → invite to server.").
				Value(&configureDiscord),
		),
	).Run()
	if err != nil {
		return err
	}

	discordToken := defaults.discordToken
	if configureDiscord {
		err = huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Discord Bot Token").
					Description("Bot → Reset Token → copy and paste here. Also enable MESSAGE CONTENT INTENT on the same page.").
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("bot token is required")
						}
						return nil
					}).
					Value(&discordToken),
			),
		).Run()
		if err != nil {
			return err
		}
	}

	// Step 7: optional Feishu
	configureFeishu := defaults.feishuAppID != ""
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title("Configure Feishu (Lark) bot?").
				Description("Setup: https://open.feishu.cn/app → Create Enterprise App\n" +
					"1. Credentials: copy App ID & App Secret\n" +
					"2. App Capability → enable Bot\n" +
					"3. Permissions → batch import: im:message, im:message:send_as_bot, im:resource\n" +
					"4. Events → use LONG CONNECTION → subscribe im.message.receive_v1\n" +
					"5. Create version & publish (admin approval may be required)\n" +
					"Note: all 5 steps must be done BEFORE the bot can send/receive messages.").
				Value(&configureFeishu),
		),
	).Run()
	if err != nil {
		return err
	}

	feishuAppID := defaults.feishuAppID
	feishuAppSecret := defaults.feishuAppSecret
	if configureFeishu {
		err = huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Feishu App ID").
					Description("Found in your app's 'Credentials & Basic Info' page.").
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("App ID is required")
						}
						return nil
					}).
					Value(&feishuAppID),
				huh.NewInput().
					Title("Feishu App Secret").
					Description("Found in your app's 'Credentials & Basic Info' page.").
					EchoMode(huh.EchoModePassword).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("App Secret is required")
						}
						return nil
					}).
					Value(&feishuAppSecret),
			),
		).Run()
		if err != nil {
			return err
		}
	}

	// Step 8: optional WeCom (WeChat Work)
	configureWeCom := defaults.wecomBotID != ""
	err = huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title("Configure WeCom (WeChat Work) AI Bot?").
				Description("Setup: 企业微信管理后台 → 应用管理 → 创建应用\n" +
					"1. 开启「API 模式机器人」\n" +
					"2. 选择「长连接」类型\n" +
					"3. 复制 Bot ID (aib-xxx) 和 Secret\n" +
					"4. 无需配置回调 URL（WebSocket 长连接，无需公网 IP）").
				Value(&configureWeCom),
		),
	).Run()
	if err != nil {
		return err
	}

	wecomBotID := defaults.wecomBotID
	wecomSecret := defaults.wecomSecret
	if configureWeCom {
		err = huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("WeCom Bot ID").
					Description("Starts with 'aib-', found in the AI Bot settings page.").
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("Bot ID is required")
						}
						return nil
					}).
					Value(&wecomBotID),
				huh.NewInput().
					Title("WeCom Secret").
					Description("Found alongside the Bot ID in the AI Bot settings page.").
					EchoMode(huh.EchoModePassword).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return fmt.Errorf("Secret is required")
						}
						return nil
					}).
					Value(&wecomSecret),
			),
		).Run()
		if err != nil {
			return err
		}
	}

	// --- apply config ---

	// Start from existing config to preserve all provider keys and settings.
	cfg := existing
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	cfg.SetProvider(selectedProvider)
	cfg.SetModelType(selectedModel)
	// Replace models entirely — specialties that chose "use default" are
	// intentionally absent, so stale entries from previous onboard runs get cleaned up.
	// Sorted by specialty for deterministic config output.
	cfg.Thread.Models = nil
	overrideSpecialties := make([]string, 0, len(modelOverrides))
	for s := range modelOverrides {
		overrideSpecialties = append(overrideSpecialties, s)
	}
	sort.Strings(overrideSpecialties)
	for _, s := range overrideSpecialties {
		mc := modelOverrides[s]
		cfg.Thread.Models = config.UpsertModelRule(cfg.Thread.Models, config.ModelRuleSpecialty, s, mc.Provider, mc.ModelType)
	}

	if configureTG {
		if cfg.Channels.Telegram == nil {
			cfg.Channels.Telegram = &config.TelegramChannelConfig{}
		}
		cfg.Channels.Telegram.Token = strings.TrimSpace(tgToken)
		cfg.Channels.Telegram.AllowedIDs = parseAllowedIDs(tgAllowedIDs)
	}

	if configureDiscord {
		if cfg.Channels.Discord == nil {
			cfg.Channels.Discord = &config.DiscordChannelConfig{}
		}
		cfg.Channels.Discord.Token = strings.TrimSpace(discordToken)
	}

	if configureFeishu {
		if cfg.Channels.Feishu == nil {
			cfg.Channels.Feishu = &config.FeishuChannelConfig{}
		}
		cfg.Channels.Feishu.AppID = strings.TrimSpace(feishuAppID)
		cfg.Channels.Feishu.AppSecret = strings.TrimSpace(feishuAppSecret)
	}

	if configureWeCom {
		if cfg.Channels.WeCom == nil {
			cfg.Channels.WeCom = &config.WeComChannelConfig{}
		}
		cfg.Channels.WeCom.BotID = strings.TrimSpace(wecomBotID)
		cfg.Channels.WeCom.Secret = strings.TrimSpace(wecomSecret)
	}

	// --- create directories and files ---

	configDir, err := config.ConfigDir()
	if err != nil {
		return fmt.Errorf("failed to determine config directory: %w", err)
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	if err := cfg.EnsureWorkspace(); err != nil {
		return fmt.Errorf("failed to create workspace: %w", err)
	}
	workspace, err := cfg.WorkspacePath()
	if err != nil {
		return fmt.Errorf("failed to determine workspace path: %w", err)
	}
	if err := createBootstrapFiles(workspace); err != nil {
		return fmt.Errorf("failed to create bootstrap files: %w", err)
	}
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	fmt.Println()
	fmt.Println("nagobot initialized successfully!")
	fmt.Println()
	fmt.Println("  Config:", configPath)
	fmt.Println("  Workspace:", workspace)
	fmt.Println("  Default:", selectedProvider+"/"+selectedModel)
	if len(cfg.Thread.Models) > 0 {
		fmt.Println("  Models:")
		for _, r := range cfg.Thread.Models {
			fmt.Printf("    %s:%s: %s/%s\n", r.Type, r.Name, r.Provider, r.ModelType)
		}
	}
	fmt.Println()
	fmt.Println("Run 'nagobot cli' to start chatting.")
	return nil
}

// onboardDefaults holds pre-filled values from existing config.
type onboardDefaults struct {
	provider        string
	model           string
	tgToken         string
	tgAllowedIDs    string
	discordToken    string
	feishuAppID     string
	feishuAppSecret string
	wecomBotID      string
	wecomSecret     string
}

func loadOnboardDefaults(cfg *config.Config) onboardDefaults {
	if cfg == nil {
		return onboardDefaults{}
	}
	return onboardDefaults{
		provider:        cfg.GetProvider(),
		model:           cfg.GetModelType(),
		tgToken:         cfg.GetTelegramToken(),
		tgAllowedIDs:    formatAllowedIDs(cfg.GetTelegramAllowedIDs()),
		discordToken:    cfg.GetDiscordToken(),
		feishuAppID:     cfg.GetFeishuAppID(),
		feishuAppSecret: cfg.GetFeishuAppSecret(),
		wecomBotID:      cfg.GetWeComBotID(),
		wecomSecret:     cfg.GetWeComSecret(),
	}
}

func formatAllowedIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ", ")
}

// allowedSpecialtyPairs returns every allowed (provider, model) pair for a
// restricted specialty, ordered by provider then registry order.
func allowedSpecialtyPairs(specialty string) []config.ModelConfig {
	providers, restricted := provider.ProvidersForSpecialty(specialty)
	if !restricted {
		return nil
	}
	var pairs []config.ModelConfig
	for _, p := range providers {
		models, _ := provider.AllowedModelsForSpecialty(specialty, p)
		for _, m := range models {
			pairs = append(pairs, config.ModelConfig{Provider: p, ModelType: m})
		}
	}
	return pairs
}

// specialtyAllowsModel reports whether (provider, model) is in the specialty's
// whitelist. Unrestricted specialties allow everything.
func specialtyAllowsModel(specialty, providerName, model string) bool {
	allowed, restricted := provider.AllowedModelsForSpecialty(specialty, providerName)
	if !restricted {
		return true
	}
	for _, m := range allowed {
		if m == model {
			return true
		}
	}
	return false
}

// buildProviderOptionsForSpecialty lists only providers that offer an allowed
// model for the (restricted) specialty.
func buildProviderOptionsForSpecialty(specialty string) []huh.Option[string] {
	providers, restricted := provider.ProvidersForSpecialty(specialty)
	if !restricted {
		return buildProviderOptions()
	}
	options := make([]huh.Option[string], 0, len(providers))
	for _, name := range providers {
		models, _ := provider.AllowedModelsForSpecialty(specialty, name)
		label := name + " (" + strings.Join(models, ", ") + ")"
		options = append(options, huh.NewOption(label, name))
	}
	return options
}

// selectRestrictedSpecialtyModel resolves a model for a restricted specialty.
// With a single allowed pair it auto-assigns (no prompt); otherwise it offers a
// "keep current" shortcut when the existing override is still allowed, then a
// whitelist-constrained provider→model picker.
func selectRestrictedSpecialtyModel(specialty, agentsLabel string, existingMC *config.ModelConfig) (*config.ModelConfig, error) {
	pairs := allowedSpecialtyPairs(specialty)
	if len(pairs) == 0 {
		// Whitelist references models no configured provider offers — surface
		// it rather than silently falling back to an unrestricted choice.
		return nil, fmt.Errorf("specialty %q is restricted but no provider offers an allowed model; check provider registries", specialty)
	}

	// Optional specialties are on/off features: declining leaves the feature
	// disabled (no rule written; it never falls back to the default model).
	if provider.SpecialtyOptional(specialty) {
		modelLabel := "a whitelisted model"
		if len(pairs) == 1 {
			modelLabel = pairs[0].Provider + "/" + pairs[0].ModelType
		}
		// Default to the current state: enabled only if a valid rule exists
		// (so a fresh onboard defaults to disabled — opt-in).
		enable := existingMC != nil && specialtyAllowsModel(specialty, existingMC.Provider, existingMC.ModelType)
		if err := huh.NewForm(huh.NewGroup(
			huh.NewConfirm().
				Title(fmt.Sprintf("Enable '%s' (used by: %s)?", specialty, agentsLabel)).
				Description(fmt.Sprintf("Runs %s. Declining leaves it disabled — it will NOT fall back to the default model.", modelLabel)).
				Value(&enable),
		)).Run(); err != nil {
			return nil, err
		}
		if !enable {
			return nil, nil // disabled: caller writes no rule
		}
		if len(pairs) == 1 {
			mc := pairs[0]
			return &mc, nil
		}
		// Enabled with multiple choices: fall through to keep/pick below.
	} else if len(pairs) == 1 {
		// Non-optional single allowed pair: assign automatically.
		mc := pairs[0]
		fmt.Printf("  Model '%s' (used by: %s): restricted to %s/%s — assigned automatically.\n",
			specialty, agentsLabel, mc.Provider, mc.ModelType)
		return &mc, nil
	}

	if existingMC != nil && specialtyAllowsModel(specialty, existingMC.Provider, existingMC.ModelType) {
		choice := "keep"
		if err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title(fmt.Sprintf("Model '%s' (used by: %s) — restricted to whitelisted models:", specialty, agentsLabel)).
				Options(
					huh.NewOption("Keep current ("+existingMC.Provider+" / "+existingMC.ModelType+")", "keep"),
					huh.NewOption("Choose different", "new"),
				).
				Value(&choice),
		)).Run(); err != nil {
			return nil, err
		}
		if choice == "keep" {
			return existingMC, nil
		}
	}

	var op, om string
	for {
		if err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title(fmt.Sprintf("Choose provider for '%s' (restricted; used by: %s)", specialty, agentsLabel)).
				Options(buildProviderOptionsForSpecialty(specialty)...).
				Value(&op),
		)).Run(); err != nil {
			return nil, err
		}
		modelOpts := append(buildModelOptions(op, specialty), huh.NewOption("← Back", backSentinel))
		om = ""
		if err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title(fmt.Sprintf("Choose model for '%s' (restricted; used by: %s)", specialty, agentsLabel)).
				Options(modelOpts...).
				Value(&om),
		)).Run(); err != nil {
			return nil, err
		}
		if om != backSentinel {
			break
		}
	}
	return &config.ModelConfig{Provider: op, ModelType: om}, nil
}

func buildProviderOptions() []huh.Option[string] {
	names := provider.SupportedProviders()
	// Put deepseek first.
	sorted := make([]string, 0, len(names))
	for _, n := range names {
		if n == "deepseek" {
			sorted = append([]string{n}, sorted...)
		} else {
			sorted = append(sorted, n)
		}
	}
	options := make([]huh.Option[string], 0, len(sorted))
	for _, name := range sorted {
		models := provider.SupportedModelsForProvider(name)
		label := name + " (" + strings.Join(models, ", ") + ")"
		options = append(options, huh.NewOption(label, name))
	}
	return options
}

// buildModelOptions lists a provider's selectable models. When specialty is a
// restricted specialty, the list is narrowed to that specialty's whitelist
// (capability-derived for image/audio/pdf, explicit for the rest); an empty
// specialty means no restriction.
func buildModelOptions(providerName, specialty string) []huh.Option[string] {
	models := provider.SupportedModelsForProvider(providerName)
	if specialty != "" {
		if allowed, restricted := provider.AllowedModelsForSpecialty(specialty, providerName); restricted {
			models = allowed
		}
	}
	options := make([]huh.Option[string], 0, len(models))
	for _, m := range models {
		label := m
		if provider.SupportsVision(providerName, m) {
			label += " [vision]"
		}
		if provider.SupportsAudio(providerName, m) {
			label += " [audio]"
		}
		options = append(options, huh.NewOption(label, m))
	}
	return options
}

func parseAllowedIDs(raw string) []int64 {
	var ids []int64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, err := strconv.ParseInt(part, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// writeTemplate writes an embedded template file to the workspace.
// If overwrite is false, existing files are skipped.
func writeTemplate(workspace, templateName, destName string, overwrite bool) error {
	destPath := filepath.Join(workspace, destName)
	if !overwrite {
		if _, err := os.Stat(destPath); err == nil {
			return nil
		}
	}
	data, err := templateFS.ReadFile("templates/" + templateName)
	if err != nil {
		return fmt.Errorf("read embedded template %s: %w", templateName, err)
	}
	return os.WriteFile(destPath, data, 0644)
}

func createBootstrapFiles(workspace string) error {
	const (
		skillsDir        = "skills"
		builtinSkillsDir = "skills-builtin"
		builtinAgentsDir = "agents-builtin"
		sessionsDir      = "sessions"
	)

	for _, dir := range []string{
		".tmp",
		"agents",
		builtinAgentsDir,
		"bin",
		"docs",
		"system",
		filepath.Join("system", "sections"),
		filepath.Join("system", "prompts"),
		"save",
		skillsDir,
		builtinSkillsDir,
		filepath.Join(sessionsDir, "cli"),
		filepath.Join(sessionsDir, "cron"),
	} {
		if err := os.MkdirAll(filepath.Join(workspace, dir), 0755); err != nil {
			return err
		}
	}

	// System sections: clean and re-copy to stay current.
	sectionsDest := filepath.Join(workspace, "system", "sections")
	if err := cleanAndCopyEmbeddedDir("templates/system/sections", sectionsDest); err != nil {
		return err
	}

	// Prompt files (package prompts): clean and re-copy, like sections. A
	// running daemon reads these, so a hand edit on the deployment takes effect
	// live but is overwritten here: the canonical copy is prompts/templates.
	if err := cleanAndCopyFS(prompts.Embedded(), filepath.Join(workspace, "system", "prompts")); err != nil {
		return err
	}

	// Built-in agents: clean and re-copy to ensure deleted agents are removed.
	builtinAgentsDest := filepath.Join(workspace, builtinAgentsDir)
	if err := cleanAndCopyEmbeddedDir("templates/agents", builtinAgentsDest); err != nil {
		return err
	}

	// Built-in skills: clean and re-copy to ensure deleted skills are removed.
	builtinDest := filepath.Join(workspace, builtinSkillsDir)
	if err := cleanAndCopyEmbeddedDir("templates/skills", builtinDest); err != nil {
		return err
	}

	// Copy embedded scripts into workspace.
	if err := copyEmbeddedDir("templates/scripts", filepath.Join(workspace, "scripts")); err != nil {
		return err
	}

	return nil
}

// agentModelSlot represents an agent that declares a model type in its frontmatter.
type agentModelSlot struct {
	AgentName string
	ModelType string
}

// modelSlotGroup groups agents that share the same model type.
type modelSlotGroup struct {
	ModelType  string
	AgentNames []string
}

// groupAgentModelSlots deduplicates slots by ModelType, returning one group
// per unique model type with all agent names that use it.
func groupAgentModelSlots(slots []agentModelSlot) []modelSlotGroup {
	order := make([]string, 0)
	byType := make(map[string][]string)
	for _, s := range slots {
		if _, seen := byType[s.ModelType]; !seen {
			order = append(order, s.ModelType)
		}
		byType[s.ModelType] = append(byType[s.ModelType], s.AgentName)
	}
	sort.Strings(order)
	groups := make([]modelSlotGroup, 0, len(order))
	for _, mt := range order {
		groups = append(groups, modelSlotGroup{ModelType: mt, AgentNames: byType[mt]})
	}
	return groups
}

// scanAgentModelSlots reads embedded agent templates and returns those with a model: field.
func scanAgentModelSlots() []agentModelSlot {
	entries, err := templateFS.ReadDir("templates/agents")
	if err != nil {
		return nil
	}
	var slots []agentModelSlot
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, err := templateFS.ReadFile("templates/agents/" + e.Name())
		if err != nil {
			continue
		}
		meta, _, _, _ := agent.ParseTemplate(string(raw))
		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = strings.TrimSuffix(e.Name(), ".md")
		}
		// One slot per specialty (agents with no specialty produce none).
		for _, sp := range meta.Specialties {
			if sp = strings.TrimSpace(sp); sp != "" {
				slots = append(slots, agentModelSlot{AgentName: name, ModelType: sp})
			}
		}
	}
	sort.Slice(slots, func(i, j int) bool {
		if slots[i].AgentName != slots[j].AgentName {
			return slots[i].AgentName < slots[j].AgentName
		}
		return slots[i].ModelType < slots[j].ModelType
	})
	return slots
}

// collectUniqueProviders returns a sorted list of unique provider names
// from the default provider and all model overrides.
func collectUniqueProviders(defaultProv string, models map[string]*config.ModelConfig) []string {
	seen := map[string]bool{defaultProv: true}
	for _, mc := range models {
		if mc != nil {
			seen[mc.Provider] = true
		}
	}
	providers := make([]string, 0, len(seen))
	for p := range seen {
		providers = append(providers, p)
	}
	sort.Strings(providers)
	return providers
}

// authenticateProvider handles authentication for a single provider,
// supporting both OAuth and API key flows.
func authenticateProvider(existing *config.Config, providerName string) error {
	// Check existing OAuth token.
	hasOAuth := existing.GetOAuthToken(providerName) != nil &&
		existing.GetOAuthToken(providerName).AccessToken != ""

	// Check existing API key.
	pc := existing.Providers.GetProviderConfig(providerName)
	hasAPIKey := pc != nil && strings.TrimSpace(pc.APIKey) != ""

	if hasOAuth || hasAPIKey {
		return nil // Already authenticated.
	}

	if _, supportsOAuth := authProviders[providerName]; supportsOAuth {
		authChoice := "oauth"
		err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title("How to authenticate with "+providerName+"?").
				Options(
					huh.NewOption("Login with OAuth (use your existing account)", "oauth"),
					huh.NewOption("Enter API key manually", "apikey"),
				).
				Value(&authChoice),
		)).Run()
		if err != nil {
			return err
		}
		if authChoice == "oauth" {
			return runOAuthLogin(providerName)
		}
	}

	// API key input.
	keyURL := providerURLs[providerName]
	var apiKey string
	err := huh.NewForm(huh.NewGroup(
		huh.NewInput().
			Title("Enter your " + providerName + " API key").
			Description("Create one at " + keyURL).
			EchoMode(huh.EchoModePassword).
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return fmt.Errorf("API key is required")
				}
				return nil
			}).
			Value(&apiKey),
	)).Run()
	if err != nil {
		return err
	}
	if pc := existing.EnsureProviderConfigFor(providerName); pc != nil {
		pc.APIKey = strings.TrimSpace(apiKey)
	}
	return nil
}

func runSync() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	if cfg == nil {
		return fmt.Errorf("no config found — run 'nagobot onboard' first")
	}
	workspace, err := cfg.WorkspacePath()
	if err != nil {
		return fmt.Errorf("failed to determine workspace path: %w", err)
	}
	if err := createBootstrapFiles(workspace); err != nil {
		return fmt.Errorf("failed to sync files: %w", err)
	}
	fmt.Println("Synced template files to", workspace)
	return nil
}

// cleanAndCopyEmbeddedDir removes all contents of dest, then copies the
// embedded directory tree into it. This ensures deleted templates are removed.
func cleanAndCopyEmbeddedDir(embeddedRoot, dest string) error {
	// Remove existing contents but keep the directory itself.
	entries, err := os.ReadDir(dest)
	if err == nil {
		for _, entry := range entries {
			os.RemoveAll(filepath.Join(dest, entry.Name()))
		}
	}
	if err := os.MkdirAll(dest, 0755); err != nil {
		return err
	}
	return copyEmbeddedDir(embeddedRoot, dest)
}

// cleanAndCopyFS replaces the contents of dest with the tree in fsys.
func cleanAndCopyFS(fsys fs.FS, dest string) error {
	entries, err := os.ReadDir(dest)
	if err == nil {
		for _, entry := range entries {
			os.RemoveAll(filepath.Join(dest, entry.Name()))
		}
	}
	return fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0644)
	})
}

// copyEmbeddedDir recursively copies an embedded directory tree to dest,
// always overwriting existing files.
func copyEmbeddedDir(embeddedRoot, dest string) error {
	entries, err := templateFS.ReadDir(embeddedRoot)
	if err != nil {
		return fmt.Errorf("read embedded dir %s: %w", embeddedRoot, err)
	}
	// The top-level dest may not exist yet on a fresh workspace (subdirs are
	// created in the walk below, but the root was the caller's problem —
	// which every caller forgot on first boot).
	if err := os.MkdirAll(dest, 0755); err != nil {
		return err
	}
	for _, entry := range entries {
		srcPath := embeddedRoot + "/" + entry.Name()
		dstPath := filepath.Join(dest, entry.Name())
		if entry.IsDir() {
			if err := os.MkdirAll(dstPath, 0755); err != nil {
				return err
			}
			if err := copyEmbeddedDir(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		data, err := templateFS.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("read embedded file %s: %w", srcPath, err)
		}
		mode := os.FileMode(0644)
		if ext := filepath.Ext(entry.Name()); ext == ".py" || ext == ".sh" {
			mode = 0755
		}
		if err := os.WriteFile(dstPath, data, mode); err != nil {
			return err
		}
		// WriteFile only applies mode on file create; an existing file keeps
		// its old mode. Force the intended mode explicitly.
		if err := os.Chmod(dstPath, mode); err != nil {
			return err
		}
	}
	return nil
}
