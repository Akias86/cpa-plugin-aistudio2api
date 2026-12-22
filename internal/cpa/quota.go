package cpa

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

func (p *Plugin) handleQuotaIdentifier() (any, error) {
	return rpcIdentifierResponse{
		Identifier:          ProviderID,
		Identifiers:         nil,
		CredentialProviders: []string{"aistudio2api", "aistudio", "google-aistudio"},
	}, nil
}

func (p *Plugin) handleQuotaDescribe() (any, error) {
	return pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{"aistudio2api", "aistudio", "google-aistudio"},
		DisplayName:        "Google AI Studio (WAA)",
		SupportsReset:      true,
	}, nil
}

func (p *Plugin) handleQuotaFetch(raw []byte) (any, error) {
	var req pluginapi.QuotaFetchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if p.hostCredentialDisabled(req) {
		return nil, disabledCredentialError()
	}
	c, err := decodeCredential(req.StorageJSON, req.Metadata, req.Attributes)
	if err != nil {
		return nil, err
	}
	if c.id == "" {
		return nil, aistudio.ErrAccountNotFound
	}
	if c.disabled() {
		return nil, disabledCredentialError()
	}
	if p.serviceStopped.Load() {
		return nil, checkFailedError("AI Studio 插件已停止")
	}
	rt, err := p.Runtime()
	if err != nil {
		return nil, err
	}
	pool := rt.Pool()
	if err := p.checkSelectedCredential(pool, c); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(p.pluginCtx(), sessionCheckTimeout)
	defer cancel()
	checkErr := rt.RefreshQuotaCatalog(ctx, pool, c.id)
	status, found := pool.AdminAccountStatus(c.id)
	if !found {
		return nil, aistudio.ErrAccountNotFound
	}
	if err := credentialProbeError(status.Enabled, status.State, status.VerificationRequired, checkErr); err != nil {
		return nil, err
	}
	var verificationModelMissing bool
	if status.VerificationRequired {
		_, err := pool.VerificationModel(c.id)
		verificationModelMissing = err != nil
	}
	return p.quotaResponse(status, time.Now(), verificationModelMissing), nil
}

// The host's in-memory switch can change before its auth file is re-parsed.
func (p *Plugin) hostCredentialDisabled(req pluginapi.QuotaFetchRequest) bool {
	if req.AuthIndex == "" {
		return false
	}
	raw, err := p.callHost(pluginabi.MethodHostAuthGetRuntime, pluginapi.HostAuthGetRequest{AuthIndex: req.AuthIndex})
	var resp pluginapi.HostAuthGetRuntimeResponse
	if err != nil || json.Unmarshal(raw, &resp) != nil || resp.Auth.AuthIndex != req.AuthIndex {
		return false
	}
	return resp.Auth.Disabled || strings.EqualFold(resp.Auth.Status, "disabled")
}

// The Studio catalog has no remaining-balance field. Report counts separately
// and emit a zero-availability bucket only for a known, active cooldown.
func (p *Plugin) quotaResponse(status aistudio.AccountStatus, now time.Time, verificationModelMissing bool) pluginapi.QuotaFetchResponse {
	tier := status.BenefitTier
	plan := "Google AI Studio"
	if tier == "" || strings.EqualFold(tier, "unknown") {
		tier = "Unknown"
	} else {
		plan += " · " + tier
	}
	hidden := p.hiddenModelSet()
	allowAssistant := p.assistantModelsEnabled()
	catalog := make(map[string]bool, len(status.CallableModels))
	addVisible := func(id string) bool {
		id = strings.TrimPrefix(strings.TrimSpace(id), "models/")
		if id == "" || hidden[strings.ToLower(id)] || (!allowAssistant && aistudio.IsAssistantModelID(id)) || catalog[id] {
			return false
		}
		catalog[id] = true
		return true
	}
	available := 0
	var buckets []pluginapi.QuotaBucket
	addCooldown := func(scope string, cd aistudio.CooldownState) {
		buckets = append(buckets, pluginapi.QuotaBucket{
			Window: scope, Description: scope + " · 冷却中", RemainingFraction: 0,
			ResetTime: cd.Until.UTC().Format(time.RFC3339),
		})
	}
	global := status.Cooldowns["*"]
	if global.Active(now) {
		addCooldown("全部模型", global)
	}
	for _, id := range status.CallableModels {
		// Build can supply models that aren't in the Playground catalog.
		if !addVisible(id) {
			continue
		}
		cd := status.ModelCooldowns[id]
		if cd.Active(now) && cd.Until.After(global.Until) {
			addCooldown(id, cd)
		} else if !global.Active(now) {
			available++
		}
	}
	label := "登录已验证 · 有权限的模型"
	switch {
	case status.CatalogError != "" || status.Message != "":
		label = "目录刷新失败 · 缓存权限"
	case len(catalog) == 0 && len(status.Models) > 0:
		label = "当前套餐或通道无可用模型"
	case len(catalog) == 0:
		label = "登录已验证 · 目录为空"
	case status.State == aistudio.AccountBusy:
		label = "账号忙碌 · 有权限的模型"
	}
	availableLabel := "支持且未冷却的模型"
	if status.VerificationRequired {
		plan += " · 需验证账号"
		if status.CatalogError == "" {
			label = "登录有效 · 有权限的模型"
		}
		availableLabel = "请完成 Google 账号验证后刷新凭证 · 可用模型"
		if verificationModelMissing {
			availableLabel = "验证模型 " + aistudio.VerificationModelID + " 不可用 · 可用模型"
		}
		available = 0
	}
	resp := pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{Plan: plan, TierName: tier, TierID: strings.ToLower(tier)},
		Summary: []pluginapi.QuotaMetric{
			{Key: "models", Label: label, Value: float64(len(catalog)), Format: "number"},
			{Key: "available_models", Label: availableLabel, Value: float64(available), Format: "number"},
		},
	}
	if len(buckets) > 0 {
		resp.Groups = []pluginapi.QuotaGroup{{DisplayName: "本地调度冷却", Buckets: buckets}}
	}
	return resp
}

func (p *Plugin) handleQuotaReset(raw []byte) (any, error) {
	var req pluginapi.QuotaResetRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	rt, err := p.Runtime()
	if err != nil {
		return nil, err
	}

	c, err := decodeCredential(req.StorageJSON, req.Metadata, req.Attributes)
	if err != nil {
		return nil, err
	}
	accID := c.id
	if accID == "" {
		return nil, aistudio.ErrAccountNotFound
	}
	if err := rt.Admin.ClearCooldown(p.pluginCtx(), accID, ""); err != nil {
		return pluginapi.QuotaResetResponse{Message: err.Error()}, nil
	}
	return pluginapi.QuotaResetResponse{Success: true, Message: "Cleared AI Studio cooldowns for account " + accID}, nil
}
