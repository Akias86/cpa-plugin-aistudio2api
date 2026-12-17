package cpa

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/config"
	"gopkg.in/yaml.v3"
)

const (
	PluginID      = "aistudio2api"
	PluginVersion = "2.1.1"
	ProviderID    = "aistudio2api"
)

// PluginConfig defines the YAML/JSON configuration under plugins.configs.aistudio2api in CLIProxyAPI's config.yaml.
type PluginConfig struct {
	DataDir                 string   `json:"data_dir" yaml:"data_dir"`
	AccountsDir             string   `json:"accounts_dir" yaml:"accounts_dir"`
	Proxy                   string   `json:"proxy" yaml:"proxy"`
	WAABackend              string   `json:"waa_backend" yaml:"waa_backend"`
	WarmWorkers             *int     `json:"warm_workers" yaml:"warm_workers"`
	MaxActiveWorkers        *int     `json:"max_active_workers" yaml:"max_active_workers"`
	WarmStartupConc         *int     `json:"warm_startup_concurrency" yaml:"warm_startup_concurrency"`
	PerAccountConcurrency   *int     `json:"per_account_concurrency" yaml:"per_account_concurrency"`
	UpstreamChannels        []string `json:"upstream_channels" yaml:"upstream_channels"`
	ModelChannels           string   `json:"model_channels" yaml:"model_channels"`
	MaxRegenerations        *int     `json:"max_regenerations" yaml:"max_regenerations"`
	ModelAliases            string   `json:"model_aliases" yaml:"model_aliases"`
	ModelMapping            string   `json:"model_mapping,omitempty" yaml:"model_mapping,omitempty"`
	BuildNativeNonstream    *bool    `json:"build_native_nonstream" yaml:"build_native_nonstream"`
	NonstreamKeepalive      *bool    `json:"nonstream_keepalive" yaml:"nonstream_keepalive"`
	FakeStream              *bool    `json:"fake_stream" yaml:"fake_stream"`
	StripThoughtSignatures  *bool    `json:"strip_thought_signatures" yaml:"strip_thought_signatures"`
	YouTubeLinks            *bool    `json:"youtube_links" yaml:"youtube_links"`
	FirstEventHedge         string   `json:"first_event_hedge" yaml:"first_event_hedge"`
	FirstEventHedgeModels   string   `json:"first_event_hedge_models" yaml:"first_event_hedge_models"`
	FirstEventTimeout       string   `json:"first_event_timeout" yaml:"first_event_timeout"`
	SearchModelAliases      *bool    `json:"search_model_aliases" yaml:"search_model_aliases"`
	DiscoverHiddenModels    *bool    `json:"discover_hidden_models" yaml:"discover_hidden_models"`
	GoogleSearch            *bool    `json:"google_search" yaml:"google_search"`
	EnableAssistantModels   *bool    `json:"enable_assistant_models" yaml:"enable_assistant_models"`
	BuildChatModels         *bool    `json:"build_chat_models" yaml:"build_chat_models"`
	BuildChatProtocol       string   `json:"build_chat_protocol" yaml:"build_chat_protocol"`
	HideModels              string   `json:"hide_models" yaml:"hide_models"`
	GenerateContentAccounts string   `json:"generate_content_accounts" yaml:"generate_content_accounts"`
	ContinuationRewrite     *bool    `json:"continuation_rewrite" yaml:"continuation_rewrite"`
	ContinuationPrompt      string   `json:"continuation_prompt" yaml:"continuation_prompt"`
	ReplyTool               *bool    `json:"reply_tool" yaml:"reply_tool"`
	UserMessageRewrite      string   `json:"user_message_rewrite" yaml:"user_message_rewrite"`
	ThinkingGuard           *bool    `json:"thinking_guard" yaml:"thinking_guard"`
	AutoStart               *bool    `json:"auto_start" yaml:"auto_start"`
	ModelPrefix             string   `json:"model_prefix" yaml:"model_prefix"`
	AllowedMCPHosts         string   `json:"allowed_mcp_hosts" yaml:"allowed_mcp_hosts"`
	AllowedWebhookHosts     string   `json:"allowed_webhook_hosts" yaml:"allowed_webhook_hosts"`
}

func ParsePluginConfig(raw []byte) (PluginConfig, config.Config, error) {
	// Support the legacy options wrapper; explicit top-level values (including false and 0) win.
	var legacy struct {
		Options PluginConfig `yaml:"options"`
	}
	if err := yaml.Unmarshal(raw, &legacy); err != nil {
		return PluginConfig{}, config.Config{}, err
	}
	pcfg := legacy.Options
	if err := yaml.Unmarshal(raw, &pcfg); err != nil {
		return PluginConfig{}, config.Config{}, err
	}

	dataDir := strings.TrimSpace(pcfg.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("AISTUDIO2API_DATA_DIR"))
	}
	if dataDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dataDir = filepath.Join(home, ".aistudio2api")
		} else {
			dataDir = filepath.Join(".", "data", "aistudio2api")
		}
	}
	if strings.HasPrefix(dataDir, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dataDir = filepath.Join(home, dataDir[2:])
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		legacyInAuthDir := filepath.Join(home, ".cli-proxy-api", "aistudio2api")
		if filepath.Clean(dataDir) == filepath.Clean(legacyInAuthDir) {
			dataDir = filepath.Join(home, ".aistudio2api")
		}
	}
	accountsDir := strings.TrimSpace(pcfg.AccountsDir)
	if accountsDir == "" {
		accountsDir = strings.TrimSpace(os.Getenv("AISTUDIO_AUTH_STATES"))
	}
	if accountsDir == "" {
		accountsDir = filepath.Join(dataDir, "accounts")
	}
	if strings.HasPrefix(accountsDir, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			accountsDir = filepath.Join(home, accountsDir[2:])
		}
	}
	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		return PluginConfig{}, config.Config{}, err
	}

	waaBackend := strings.ToLower(strings.TrimSpace(pcfg.WAABackend))
	if waaBackend == "" {
		waaBackend = strings.ToLower(strings.TrimSpace(os.Getenv("WAA_BACKEND")))
	}
	if waaBackend != config.WAABackendCamoufox && waaBackend != config.WAABackendSpiderMonkey {
		waaBackend = config.WAABackendSpiderMonkey
	}

	warmWorkers := 2
	if pcfg.WarmWorkers != nil && *pcfg.WarmWorkers >= 0 {
		warmWorkers = *pcfg.WarmWorkers
	}
	maxActive := 5
	if pcfg.MaxActiveWorkers != nil && *pcfg.MaxActiveWorkers >= 1 {
		maxActive = *pcfg.MaxActiveWorkers
	}
	if maxActive < warmWorkers {
		maxActive = warmWorkers
	}
	warmStartup := 2
	if pcfg.WarmStartupConc != nil && *pcfg.WarmStartupConc >= 1 {
		warmStartup = *pcfg.WarmStartupConc
	}
	perAccountConc := 2
	if pcfg.PerAccountConcurrency != nil && *pcfg.PerAccountConcurrency >= 1 {
		perAccountConc = *pcfg.PerAccountConcurrency
	}

	channels := pcfg.UpstreamChannels
	if len(channels) == 0 {
		channels = []string{"playground"}
	}

	hedge := strings.TrimSpace(pcfg.FirstEventHedge)
	if hedge == "" {
		hedge = config.FirstEventHedgeAuto
	}

	cfg := config.Default()
	cfg.AuthStates = accountsDir
	cfg.Proxy = strings.TrimSpace(pcfg.Proxy)
	cfg.WAABackend = waaBackend
	cfg.InitTimeout = 2 * time.Minute
	cfg.RequestTimeout = 10 * time.Minute
	cfg.WarmWorkerLimit = warmWorkers
	cfg.MaxActiveWorkers = maxActive
	cfg.WarmStartupConcurrency = warmStartup
	cfg.PerAccountConcurrency = perAccountConc
	cfg.UpstreamChannels = channels
	cfg.ModelChannels = strings.TrimSpace(pcfg.ModelChannels)
	// Only CPA can retry a request on another credential.
	cfg.MaxAccountSwitches = 0
	cfg.MaxQuotaSwitches = "0"
	if pcfg.MaxRegenerations != nil && *pcfg.MaxRegenerations >= 0 {
		cfg.MaxRegenerations = *pcfg.MaxRegenerations
	}
	aliasesRaw := strings.TrimSpace(pcfg.ModelAliases)
	if aliasesRaw == "" {
		aliasesRaw = strings.TrimSpace(pcfg.ModelMapping)
	}
	cfg.ModelMapping = normalizeModelAliasesString(aliasesRaw)
	cfg.BuildNativeNonstream = boolOrDefault(pcfg.BuildNativeNonstream, true)
	cfg.NonstreamKeepalive = boolOrDefault(pcfg.NonstreamKeepalive, false)
	cfg.FakeStream = boolOrDefault(pcfg.FakeStream, false)
	cfg.StripThoughtSignatures = boolOrDefault(pcfg.StripThoughtSignatures, false)
	cfg.YouTubeLinks = boolOrDefault(pcfg.YouTubeLinks, true)
	hedgeModels := strings.TrimSpace(pcfg.FirstEventHedgeModels)
	if hedgeModels == "" {
		hedgeModels = strings.TrimSpace(os.Getenv("FIRST_EVENT_HEDGE_MODELS"))
	}
	if hedgeModels == "" {
		hedgeModels = config.DefaultFirstEventHedgeModels
	}
	cfg.FirstEventHedge = hedge
	cfg.FirstEventHedgeModels = hedgeModels
	firstEventTimeout := strings.ToLower(strings.TrimSpace(pcfg.FirstEventTimeout))
	if firstEventTimeout == "" {
		firstEventTimeout = strings.ToLower(strings.TrimSpace(os.Getenv("FIRST_EVENT_TIMEOUT")))
	}
	if firstEventTimeout == "" {
		firstEventTimeout = config.FirstEventTimeoutOff
	}
	if _, err := config.ParseFirstEventTimeout(firstEventTimeout); err == nil {
		cfg.FirstEventTimeout = firstEventTimeout
	}
	cfg.SearchModelAliases = boolOrDefault(pcfg.SearchModelAliases, true)
	cfg.DiscoverHiddenModels = boolOrDefault(pcfg.DiscoverHiddenModels, false)
	cfg.GoogleSearch = boolOrDefault(pcfg.GoogleSearch, false)
	enableAssistant := false
	switch {
	case pcfg.EnableAssistantModels != nil && pcfg.BuildChatModels != nil:
		enableAssistant = *pcfg.EnableAssistantModels && *pcfg.BuildChatModels
	case pcfg.EnableAssistantModels != nil:
		enableAssistant = *pcfg.EnableAssistantModels
	case pcfg.BuildChatModels != nil:
		enableAssistant = *pcfg.BuildChatModels
	}
	cfg.EnableAssistantModels = enableAssistant
	cfg.BuildChatModels = enableAssistant
	protocol := strings.TrimSpace(pcfg.BuildChatProtocol)
	if protocol == "" {
		protocol = strings.TrimSpace(os.Getenv("BUILD_CHAT_PROTOCOL"))
	}
	switch mode := strings.ToLower(protocol); mode {
	case config.BuildChatProtocolAgency, config.BuildChatProtocolLegacy:
		cfg.BuildChatProtocol = mode
	}
	hideModels := strings.TrimSpace(pcfg.HideModels)
	if hideModels == "" {
		hideModels = strings.TrimSpace(os.Getenv("HIDE_MODELS"))
	}
	cfg.HideModels = hideModels
	generateContentAccounts := strings.TrimSpace(pcfg.GenerateContentAccounts)
	if generateContentAccounts == "" {
		generateContentAccounts = strings.TrimSpace(os.Getenv("GENERATE_CONTENT_ACCOUNTS"))
	}
	cfg.GenerateContentAccounts = generateContentAccounts
	cfg.ContinuationRewrite = boolOrDefault(pcfg.ContinuationRewrite, true)
	if strings.TrimSpace(pcfg.ContinuationPrompt) != "" {
		cfg.ContinuationPrompt = strings.TrimSpace(pcfg.ContinuationPrompt)
	}
	cfg.ReplyTool = boolOrDefault(pcfg.ReplyTool, false)
	userMessageRewrite := strings.ToLower(strings.TrimSpace(pcfg.UserMessageRewrite))
	if userMessageRewrite == "" {
		userMessageRewrite = strings.ToLower(strings.TrimSpace(os.Getenv("USER_MESSAGE_REWRITE")))
	}
	switch userMessageRewrite {
	case config.UserMessageRewriteTraditional, config.UserMessageRewriteMartian:
		cfg.UserMessageRewrite = userMessageRewrite
	default:
		cfg.UserMessageRewrite = config.UserMessageRewriteOff
	}
	cfg.ThinkingGuard = boolOrDefault(pcfg.ThinkingGuard, false)
	cfg.AutoStart = boolOrDefault(pcfg.AutoStart, true)
	cfg.MediaOutput = config.MediaOutputInline
	cfg.AllowedMCPHosts = strings.TrimSpace(pcfg.AllowedMCPHosts)
	cfg.AllowedWebhookHosts = strings.TrimSpace(pcfg.AllowedWebhookHosts)

	pcfg.ModelPrefix = strings.TrimSpace(pcfg.ModelPrefix)
	return pcfg, cfg, nil
}

func boolOrDefault(ptr *bool, def bool) bool {
	if ptr == nil {
		return def
	}
	return *ptr
}

func normalizeModelAliasesString(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, ":") && strings.Contains(part, "=") {
			part = strings.Replace(part, "=", ":", 1)
		}
		out = append(out, part)
	}
	return strings.Join(out, ",")
}
