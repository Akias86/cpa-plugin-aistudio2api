package cpa

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/config"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

// CPA retains the per-credential response until it registers that credential again.
const catalogSyncWait = 10 * time.Second

func (p *Plugin) handleModelStatic(raw []byte) (any, error) {
	var req pluginapi.StaticModelRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	p.setHostModelAliases(req.Host.OAuthModelAlias)
	models := p.collectCatalogModels()
	return pluginapi.ModelResponse{
		Provider: ProviderID,
		Models:   models,
	}, nil
}

func (p *Plugin) handleModelForAuth(raw []byte) (any, error) {
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if !isAIStudioProvider(req.AuthProvider) {
		var header struct{ Type, Provider string }
		_ = json.Unmarshal(req.StorageJSON, &header)
		if !isAIStudioProvider(header.Type) && !isAIStudioProvider(header.Provider) {
			return pluginapi.ModelResponse{}, nil
		}
	}
	p.setHostModelAliases(req.Host.OAuthModelAlias)
	c, err := decodeCredential(req.StorageJSON, req.Metadata, req.Attributes)
	if err != nil {
		return nil, err
	}
	if len(req.StorageJSON) > 0 {
		rt, err := p.Runtime()
		if err != nil {
			return nil, err
		}
		if err := p.applyCredential(p.pluginCtx(), rt, &c); err != nil {
			return nil, err
		}
	}
	if c.disabled() || c.id == "" {
		return pluginapi.ModelResponse{Provider: ProviderID}, nil
	}
	// CPA applies per-credential exclusions, prefixes and aliases after discovery.
	return pluginapi.ModelResponse{Provider: ProviderID, Models: p.collectCatalogModelsForAccount(c.id)}, nil
}

func hasAIStudioProvider(providers []string) bool {
	for _, p := range providers {
		if isAIStudioProvider(p) {
			return true
		}
	}
	return false
}

func (p *Plugin) handleModelRoute(raw []byte) (any, error) {
	var req pluginapi.ModelRouteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	model := strings.TrimSpace(req.RequestedModel)
	if p.serviceStopped.Load() || !hasAIStudioProvider(req.AvailableProviders) || p.hasHostModelAlias(model) {
		return pluginapi.ModelRouteResponse{}, nil
	}
	// Only rewrite the legacy explicit prefix. Never route around CPA's OAuth selector.
	clean := StripModelPrefix(model, p.Config().ModelPrefix)
	if clean == "" || clean == model || p.isModelHidden(clean) {
		return pluginapi.ModelRouteResponse{}, nil
	}
	return pluginapi.ModelRouteResponse{
		Handled: true, TargetKind: pluginapi.ModelRouteTargetProvider, Target: ProviderID, TargetModel: clean,
	}, nil
}

func StripModelPrefix(model string, configuredPrefix string) string {
	trimmed := strings.TrimSpace(model)
	lower := strings.ToLower(trimmed)
	for _, pfx := range []string{strings.ToLower(strings.TrimSpace(configuredPrefix)), "aistudio/", "aistudio2api/"} {
		if pfx != "" && strings.HasPrefix(lower, pfx) {
			return strings.TrimSpace(trimmed[len(pfx):])
		}
	}
	return trimmed
}

func (p *Plugin) collectCatalogModels() []pluginapi.ModelInfo {
	return p.collectCatalogModelsForAccount("")
}

func (p *Plugin) collectCatalogModelsForAccount(accountID string) []pluginapi.ModelInfo {
	rawModels := p.collectRawCatalogModels(accountID)
	if rawModels == nil {
		return nil
	}
	hidden := p.hiddenModelSet()
	rawModels = filterVisibleModels(rawModels, p.assistantModelsEnabled(), hidden)
	searchAliases := boolOrDefault(p.Config().SearchModelAliases, true)

	out := make([]pluginapi.ModelInfo, 0, len(rawModels)*2)
	seen := make(map[string]struct{}, len(rawModels)*2)
	addModel := func(info pluginapi.ModelInfo) {
		key := strings.ToLower(strings.TrimSpace(info.ID))
		if key == "" {
			return
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, info)
	}

	for _, m := range rawModels {
		info := convertAIStudioModel(m)
		if info.ID == "" {
			continue
		}
		// Register canonical unprefixed model ID (e.g., "gemini-3.8-flash")
		addModel(info)

		// Register -search alias for models supporting Google Search grounding
		if searchAliases && !m.Capabilities["assistant_route"] && aistudio.SearchAliasEligible(m) {
			searchInfo := info
			searchInfo.ID = info.ID + "-search"
			searchInfo.Name = "models/" + searchInfo.ID
			searchInfo.DisplayName = info.DisplayName + " (Search)"
			addModel(searchInfo)
		}
	}

	mappings := p.cachedModelMappings()
	if len(mappings) > 0 {
		// The runtime resolves the first mapping even when it shadows a real
		// model. Only an entitled target can supply metadata for that name.
		byID := make(map[string]pluginapi.ModelInfo, len(out))
		for _, item := range out {
			byID[strings.ToLower(item.ID)] = item
		}
		mapped := make(map[string]bool, len(mappings))
		for _, m := range mappings {
			mapped[strings.ToLower(m.Alias)] = true
		}
		original := out
		out = out[:0]
		clear(seen)
		for _, item := range original {
			key := strings.ToLower(item.ID)
			if !mapped[key] && !mapped[strings.TrimSuffix(key, "-search")] {
				addModel(item)
			}
		}
		for _, m := range mappings {
			alias := strings.TrimSpace(m.Alias)
			key := strings.ToLower(alias)
			if !mapped[key] || hidden[key] {
				continue
			}
			delete(mapped, key)
			target := strings.TrimPrefix(strings.TrimSpace(m.Model), "models/")
			if alias == "" || target == "" {
				continue
			}
			baseID, _, err := aistudio.ApplyModelSuffix(target, aistudio.GenerationConfig{})
			if err != nil {
				continue
			}
			if base, ok := byID[strings.ToLower(baseID)]; ok {
				aliasInfo := base
				aliasInfo.ID = alias
				aliasInfo.Name = "models/" + alias
				aliasInfo.DisplayName = alias + " -> " + base.DisplayName
				addModel(aliasInfo)
			}
		}
	}
	return out
}

func (p *Plugin) assistantModelsEnabled() bool {
	if rt, err := p.Runtime(); err == nil && rt != nil && rt.Pool() != nil {
		return rt.Pool().AssistantEnabled()
	}
	return boolOrDefault(p.Config().EnableAssistantModels, false)
}

func (p *Plugin) hiddenModelSet() map[string]bool {
	p.mu.RLock()
	raw := p.appCfg.HideModels
	p.mu.RUnlock()
	ids := config.ModelList(raw)
	if len(ids) == 0 {
		return nil
	}
	hidden := make(map[string]bool, len(ids))
	for _, id := range ids {
		hidden[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(id), "models/"))] = true
	}
	return hidden
}

func (p *Plugin) isModelHidden(modelID string) bool {
	hidden := p.hiddenModelSet()
	if len(hidden) == 0 {
		return false
	}
	clean := strings.TrimPrefix(strings.TrimSpace(StripModelPrefix(modelID, p.Config().ModelPrefix)), "models/")
	clean = strings.TrimSuffix(clean, "-search")
	if base, _, err := aistudio.ApplyModelSuffix(clean, aistudio.GenerationConfig{}); err == nil && base != "" {
		clean = base
	}
	return hidden[strings.ToLower(strings.TrimSpace(clean))]
}

func filterVisibleModels(models []aistudio.Model, allowAssistant bool, hidden map[string]bool) []aistudio.Model {
	if allowAssistant && len(hidden) == 0 {
		return models
	}
	out := make([]aistudio.Model, 0, len(models))
	for _, m := range models {
		id := strings.TrimPrefix(strings.TrimSpace(m.ID), "models/")
		if !allowAssistant && (m.Capabilities["assistant_route"] || aistudio.IsAssistantModelID(id)) {
			continue
		}
		if len(hidden) > 0 && hidden[strings.ToLower(id)] {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (p *Plugin) collectRawCatalogModels(accountID string) []aistudio.Model {
	rt, err := p.Runtime()
	if err != nil {
		return nil
	}
	pool := rt.Pool()
	if pool == nil {
		return nil
	}
	if accountID != "" {
		ctx, cancel := context.WithTimeout(p.pluginCtx(), catalogSyncWait)
		defer cancel()
		catalog, needsSync := pool.WaitAccountModels(ctx, accountID)
		if needsSync {
			// Startup can race registration. Obtain this account's own metadata
			// within the remaining wait budget instead of advertising defaults.
			if err := rt.RefreshQuotaCatalog(ctx, pool, accountID); err != nil {
				return nil
			}
			catalog, _ = pool.WaitAccountModels(ctx, accountID)
		}
		return catalog
	}
	// The bootstrap list is never evidence of an account's permissions.
	if models, enabled := pool.CallableModels(); enabled {
		return models
	}
	return defaultFallbackModels()
}

func convertAIStudioModel(m aistudio.Model) pluginapi.ModelInfo {
	id := strings.TrimPrefix(strings.TrimSpace(m.ID), "models/")
	if id == "" {
		return pluginapi.ModelInfo{}
	}
	displayName := resolveAIStudioDisplayName(m, id)
	inLimit := m.InputTokenLimit
	if inLimit <= 0 {
		inLimit = 1048576
	}
	outLimit := m.OutputTokenLimit
	if outLimit <= 0 {
		outLimit = 65536
	}

	methods := append([]string(nil), m.Methods...)
	if len(methods) == 0 {
		methods = []string{"generateContent", "streamGenerateContent", "countTokens"}
	}

	var thinking *pluginapi.ThinkingSupport
	if m.ThinkingBudget != nil || len(m.ThinkingLevels) > 0 {
		thinking = &pluginapi.ThinkingSupport{
			DynamicAllowed: true,
			Levels:         append([]string(nil), m.ThinkingLevels...),
		}
		if m.ThinkingBudget != nil {
			if m.ThinkingBudget.Min != nil {
				thinking.Min = int(*m.ThinkingBudget.Min)
			}
			if m.ThinkingBudget.Max != nil {
				thinking.Max = int(*m.ThinkingBudget.Max)
			} else {
				thinking.Max = 32768
			}
			if m.ThinkingBudget.CanDisable != nil {
				thinking.ZeroAllowed = *m.ThinkingBudget.CanDisable
			}
		}
	}

	inputModalities := []string{"text", "image", "audio", "video", "pdf"}
	outputModalities := []string{"text"}
	if m.Capabilities["image_generation"] || strings.Contains(id, "image") || strings.Contains(id, "imagen") {
		outputModalities = append(outputModalities, "image")
	}
	if m.Capabilities["tts"] || strings.Contains(id, "tts") {
		outputModalities = []string{"audio"}
	}
	if m.Capabilities["video_generation"] || strings.Contains(id, "veo") {
		outputModalities = []string{"video"}
	}

	desc := cleanAIStudioDescription(id, m.Description)
	if m.Capabilities["assistant_route"] {
		desc = "[⚠️ 高风控 Build 写代码助手通道 — 仅建议在测试账号开启] " + desc
	}

	return pluginapi.ModelInfo{
		ID:                         id,
		Object:                     "model",
		OwnedBy:                    ProviderID,
		Type:                       ProviderID,
		DisplayName:                displayName,
		Name:                       "models/" + id,
		Version:                    m.Version,
		Description:                desc,
		InputTokenLimit:            inLimit,
		OutputTokenLimit:           outLimit,
		ContextLength:              inLimit,
		MaxCompletionTokens:        outLimit,
		SupportedGenerationMethods: methods,
		SupportedInputModalities:   inputModalities,
		SupportedOutputModalities:  outputModalities,
		Thinking:                   thinking,
		UserDefined:                true,
	}
}

func defaultFallbackModels() []aistudio.Model {
	canDisableTrue := true
	canDisableFalse := false
	minBudget := int64(128)
	maxBudgetPro := int64(32768)
	maxBudgetFlash := int64(24576)

	return []aistudio.Model{
		{
			ID:               "models/gemini-helium",
			Name:             "Gemini Helium",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 65536,
			ThinkingLevels:   []string{"minimal", "low", "medium", "high", "xhigh"},
			Capabilities:     map[string]bool{"chat_model": true, "thinking": true, "google_search": true, "code_execution": true, "function_declarations": true},
		},
		{
			ID:               "models/gemini-4-hydrogen",
			Name:             "Gemini Hydrogen",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 65536,
			ThinkingLevels:   []string{"low", "medium", "high", "xhigh"},
			Capabilities:     map[string]bool{"chat_model": true, "thinking": true, "google_search": true, "code_execution": true, "function_declarations": true},
		},
		{
			ID:               "models/gemini-3.8-flash",
			Name:             "Gemini 3.8 Flash",
			Description:      "Google AI Studio Gemini 3.8 Flash hybrid reasoning model",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 65536,
			ThinkingLevels:   []string{"minimal", "low", "medium", "high"},
			ThinkingBudget:   &aistudio.ThinkingBudget{Min: &minBudget, Max: &maxBudgetFlash, CanDisable: &canDisableTrue},
			Capabilities:     map[string]bool{"chat_model": true, "thinking": true, "google_search": true, "code_execution": true, "url_context": true, "function_calling": true, "structured_outputs": true},
		},
		{
			ID:               "models/gemini-3.6-flash",
			Name:             "Gemini 3.6 Flash",
			Description:      "Google AI Studio Gemini 3.6 Flash efficient model",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 65536,
			ThinkingLevels:   []string{"minimal", "low", "medium", "high"},
			ThinkingBudget:   &aistudio.ThinkingBudget{Min: &minBudget, Max: &maxBudgetFlash, CanDisable: &canDisableTrue},
			Capabilities:     map[string]bool{"chat_model": true, "thinking": true, "google_search": true, "code_execution": true, "url_context": true, "function_calling": true, "structured_outputs": true},
		},
		{
			ID:               "models/gemini-3.1-pro-preview",
			Name:             "Gemini 3.1 Pro Preview",
			Description:      "Google AI Studio Gemini 3.1 Pro Preview with thinking & multimodal reasoning",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 65536,
			ThinkingLevels:   []string{"low", "medium", "high"},
			ThinkingBudget:   &aistudio.ThinkingBudget{Min: &minBudget, Max: &maxBudgetPro, CanDisable: &canDisableFalse},
			Capabilities:     map[string]bool{"chat_model": true, "thinking": true, "google_search": true, "code_execution": true, "url_context": true, "function_calling": true, "structured_outputs": true},
		},
		{
			ID:               "models/gemini-2.5-flash-image",
			Name:             "Gemini 2.5 Flash Image",
			Description:      "Google AI Studio native multimodal image generation & editing",
			Methods:          []string{"generateContent", "streamGenerateContent", "countTokens"},
			InputTokenLimit:  32768,
			OutputTokenLimit: 8192,
			Capabilities:     map[string]bool{"image_generation": true},
		},
		{
			ID:               "models/gemini-3.8-flash-tts",
			Name:             "Gemini 3.8 Flash TTS",
			Description:      "Google AI Studio Gemini 3.8 Flash Text-to-Speech",
			Methods:          []string{"generateContent"},
			InputTokenLimit:  8192,
			OutputTokenLimit: 16384,
			Capabilities:     map[string]bool{"tts": true},
		},
		{
			ID:               "models/gemini-embedding-001",
			Name:             "Gemini Embedding 001",
			Description:      "Google AI Studio text embedding model",
			Methods:          []string{"embedContent", "batchEmbedContents"},
			InputTokenLimit:  8192,
			OutputTokenLimit: 3072,
		},
		{
			ID:               "models/gemini-decision-2",
			Name:             "Gemini Decision 2",
			Methods:          []string{"createDecision"},
			InputTokenLimit:  262144,
			OutputTokenLimit: 1,
		},
		{
			ID:               "models/gemini-decision-1",
			Name:             "Gemini Decision 1",
			Description:      "Google AI Studio Gemini Decision model for noul, choice, and score questions",
			Methods:          []string{"createDecision"},
			InputTokenLimit:  1048576,
			OutputTokenLimit: 0,
		},
	}
}

func (p *Plugin) setHostModelAliases(aliases map[string][]pluginapi.ModelAlias) {
	p.mu.Lock()
	p.hostAliases = aliases
	p.mu.Unlock()
}

func stripOptionalThinkingSuffix(model string) string {
	model = strings.TrimSpace(model)
	if idx := strings.LastIndex(model, "("); idx > 0 && strings.HasSuffix(model, ")") {
		return strings.TrimSpace(model[:idx])
	}
	return model
}

func (p *Plugin) hasHostModelAlias(requestedModel string) bool {
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		return false
	}
	baseRequested := stripOptionalThinkingSuffix(requestedModel)
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, key := range []string{ProviderID, "aistudio", "google-aistudio"} {
		for _, entry := range p.hostAliases[key] {
			alias := strings.TrimSpace(entry.Alias)
			if alias != "" && (strings.EqualFold(alias, requestedModel) || strings.EqualFold(alias, baseRequested)) {
				return true
			}
		}
	}
	return false
}

func resolveAIStudioDisplayName(m aistudio.Model, id string) string {
	if m.Details != nil {
		alias := strings.TrimSpace(m.Details.Alias)
		if alias != "" && !strings.HasPrefix(strings.ToLower(alias), "points to ") {
			return alias
		}
	}
	return cleanAIStudioDisplayName(id, m.Name)
}

func cleanAIStudioDisplayName(id, rawName string) string {
	cleanID := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(id), "models/"))
	switch cleanID {
	case "gemini-3.1-flash-image":
		return "Gemini 3.1 Flash Image"
	case "gemini-3-pro-image":
		return "Gemini 3 Pro Image"
	case "gemini-3.1-flash-lite-image":
		return "Gemini 3.1 Flash Lite Image"
	case "gemini-nano-banana-2.1":
		return "Gemini Nano Banana 2.1"
	case "gemini-2.5-flash-image":
		return "Gemini 2.5 Flash Image"
	case "gemini-2.5-flash-image-preview":
		return "Gemini 2.5 Flash Image Preview"
	default:
		name := strings.TrimSpace(rawName)
		if name != "" {
			return name
		}
		return id
	}
}

func cleanAIStudioDescription(id, rawDesc string) string {
	cleanID := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(id), "models/"))
	switch cleanID {
	case "gemini-embedding-001":
		return "Google 文本向量嵌入端点，供 RAG 知识库与向量检索计算文本特征使用"
	case "gemini-3.1-flash-image":
		return "Google AI Studio 新一代主力多模态生图引擎 (原内部代号 Nano Banana 2)"
	case "gemini-3-pro-image":
		return "Google AI Studio 旗舰级高质量多模态生图引擎 (原内部代号 Nano Banana Pro)"
	case "gemini-3.1-flash-lite-image":
		return "Google AI Studio 极速轻量多模态生图引擎 (原内部代号 Nano Banana 2 Lite)"
	case "gemini-nano-banana-2.1":
		return "Google AI Studio 多轮角色与风格一致性多模态生图引擎 (原内部代号 Nano Banana 2.1)"
	case "gemini-2.5-flash-image":
		return "Google AI Studio 第一代基线多模态生图引擎 (原内部代号 Nano Banana)"
	case "gemini-2.5-flash-image-preview":
		return "Google AI Studio 早期预览版多模态生图引擎"
	default:
		desc := strings.TrimSpace(rawDesc)
		if desc != "" {
			return desc
		}
		return "Google AI Studio model " + cleanID
	}
}
