package cpa

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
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
	rt, err := p.Runtime()
	if err != nil {
		return nil, err
	}

	c, err := decodeCredential(req.StorageJSON, req.Metadata, req.Attributes)
	if err != nil {
		return nil, err
	}
	accID := c.id
	statuses := rt.Pool().Status()
	var matched *aistudio.AccountStatus
	for i := range statuses {
		if accID != "" && strings.EqualFold(statuses[i].ID, accID) {
			matched = &statuses[i]
			break
		}
	}
	if matched == nil {
		return nil, aistudio.ErrAccountNotFound
	}

	tierName := "FREE"
	remaining := 1.0
	resetTime := ""
	desc := "全部模型就绪可用"
	now := time.Now()
	if matched.BenefitTier != "" {
		tierName = string(matched.BenefitTier)
	}
	totalModels := len(matched.Models)

	activeCooldowns := make(map[string]aistudio.CooldownState)
	var earliestReset time.Time
	var primaryReason string
	for scope, cd := range matched.Cooldowns {
		if !cd.Until.IsZero() && now.After(cd.Until) {
			_ = rt.Admin.ClearCooldown(p.pluginCtx(), matched.ID, scope)
			continue
		}
		activeCooldowns[scope] = cd
		if earliestReset.IsZero() || (!cd.Until.IsZero() && cd.Until.Before(earliestReset)) {
			earliestReset = cd.Until
			primaryReason = cd.Reason
		}
	}

	if c.disabled() || matched.State == aistudio.AccountAuthRequired || matched.State == aistudio.AccountRestricted || !matched.Enabled {
		remaining = 0.0
		desc = "账户需要重新登录、服务受限或已停用"
		if matched.Message != "" {
			desc = matched.Message
		}
	} else if len(activeCooldowns) > 0 {
		if !earliestReset.IsZero() {
			resetTime = earliestReset.Format(time.RFC3339)
		}
		if primaryReason != "" {
			desc = primaryReason
		}
		if _, isGlobal := activeCooldowns["*"]; isGlobal || matched.State == aistudio.AccountCooldown || (totalModels > 0 && len(activeCooldowns) >= totalModels) {
			remaining = 0.0
		} else if totalModels > 0 {
			available := totalModels - len(activeCooldowns)
			if available < 0 {
				available = 0
			}
			remaining = float64(available) / float64(totalModels)
			desc = fmt.Sprintf("%d/%d 模型可用 | %s", available, totalModels, primaryReason)
		}
	} else {
		remaining = 1.0
		desc = "全部模型就绪可用"
	}
	return pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{
			Plan:     "Google AI Studio",
			TierName: tierName,
			TierID:   strings.ToLower(tierName),
		},
		Summary: []pluginapi.QuotaMetric{
			{Key: "models", Label: "Catalog Models", Value: float64(totalModels), Format: "number"},
		},
		Groups: []pluginapi.QuotaGroup{
			{
				DisplayName: "AI Studio Quota",
				Buckets: []pluginapi.QuotaBucket{
					{
						Window:            "current",
						RemainingFraction: remaining,
						ResetTime:         resetTime,
						Description:       desc,
					},
				},
			},
		},
	}, nil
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
