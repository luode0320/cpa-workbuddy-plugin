// quota_caps.go holds the published allowance tables.
//
// Source: https://opencode.ai/docs/go/ "Usage limits". Every value is a monthly
// cap in USD for one model on one plan. The rolling windows are fractions of
// this cap (5h = 20%, weekly = 50%, monthly = 100%), see windowShareOfMonthly.
//
// This file is data only and changes when OpenCode revises its plan; keeping it
// separate from quota.go makes those revisions a one-file diff.
package main

import (
	"strings"

	"github.com/tidwall/gjson"
)

// monthlyCapByPlan maps plan tier -> model id -> monthly cap in USD.
// A model absent from a tier's map has no published cap and therefore gets no
// quota group at all.
var monthlyCapByPlan = map[string]map[string]float64{
	"go": {
		"glm-5.3-flash": 60, "glm-5.3": 15, "glm-5.2": 60,
		"kimi-k3.1-pro": 15, "kimi-k3": 15, "kimi-k2.7-code": 60,
		"longcat-2.0": 60, "step-5-preview": 15,
		"mimo-v2.6-flash": 60, "mimo-v2.6-pro": 15, "mimo-v2.5": 60, "mimo-v2.5-pro": 15,
		"minimax-m3.1-flash": 20, "minimax-m3": 60,
		"muse-spark-1.3-contributor": 60, "muse-spark-1.2-contributor": 60,
		"qwen3.8-max": 15, "qwen3.8-flash": 30, "qwen3.7-plus": 60,
		"deepseek-v4.1-flash": 100, "deepseek-v4-pro": 15,
		"hy4": 60, "hy4-preview": 30, "hy3": 60,
		"grok-4.7": 15, "gpt-6-luna": 15, "gpt-5.6-luna": 15, "claude-haiku-5-5": 15,
		"gemini-4-argon": 30,
	},
	"go-plus": {
		"glm-5.3-flash": 180, "glm-5.3": 120, "glm-5.2": 180,
		"kimi-k3.1-pro": 60, "kimi-k3": 60, "kimi-k2.7-code": 180,
		"longcat-2.0": 240, "step-5-preview": 60,
		"mimo-v2.6-flash": 120, "mimo-v2.6-pro": 60, "mimo-v2.5": 120, "mimo-v2.5-pro": 60,
		"minimax-m3.1-flash": 80, "minimax-m3": 180,
		"muse-spark-1.3-contributor": 120, "muse-spark-1.2-contributor": 120,
		"qwen3.8-max": 60, "qwen3.8-flash": 90, "qwen3.7-plus": 180,
		"deepseek-v4.1-flash": 200, "deepseek-v4-pro": 60,
		"hy4": 240, "hy4-preview": 120, "hy3": 240,
		"grok-4.7": 60, "gpt-6-luna": 60, "gpt-5.6-luna": 60, "claude-haiku-5-5": 60,
		"gemini-4-argon": 120,
	},
}

// unlimitedModels are the free models the docs list as "Unlimited (limited
// time)" on every plan.
var unlimitedModels = map[string]bool{
	"beam-free":                true,
	"iceman-contributor-free":  true,
	"longcat-2.5-preview-free": true,
}

// windowShareOfMonthly is each rolling window's share of the monthly cap:
// 5h -> 20%, weekly -> 50%, monthly -> 100%.
var windowShareOfMonthly = [3]float64{0.2, 0.5, 1.0}

func planTierAndLabel(plan string) (tier, label string) {
	if normalizePlanTier(plan) == "go-plus" {
		return "go-plus", "OpenCode Go Plus ($40/mo)"
	}
	return "go", "OpenCode Go ($10/mo)"
}

// extractPlanOverrideFromAuth reads an explicit per-credential tier override.
// Order matters: an operator's note or header beats a stale stored plan field.
func extractPlanOverrideFromAuth(req rpcQuotaFetchRequest) string {
	if req.Attributes != nil {
		for _, k := range []string{"header:x-opencode-plan", "plan", "plan_type", "note"} {
			if tier := normalizePlanTier(req.Attributes[k]); tier != "" {
				return tier
			}
		}
	}
	if req.Metadata != nil {
		for _, k := range []string{"note", "plan", "plan_type"} {
			if tier := normalizePlanTier(stringFromMap(req.Metadata, k)); tier != "" {
				return tier
			}
		}
		if hdrs, ok := req.Metadata["headers"].(map[string]any); ok {
			if tier := normalizePlanTier(stringFromMap(hdrs, "x-opencode-plan", "X-Opencode-Plan")); tier != "" {
				return tier
			}
		}
	}
	if len(req.StorageJSON) > 0 {
		for _, path := range []string{"note", "plan", "plan_type", "headers.x-opencode-plan", "headers.X-Opencode-Plan"} {
			if tier := normalizePlanTier(gjson.GetBytes(req.StorageJSON, path).String()); tier != "" {
				return tier
			}
		}
	}
	return ""
}

// resolvePlanForAuth resolves the tier in strict order:
//  1. an explicit per-credential override (note / header / stored plan),
//  2. the tier observed on this auth's own traffic,
//  3. a live probe against the credential,
//  4. the plugin-wide configured default.
func resolvePlanForAuth(req rpcQuotaFetchRequest) string {
	if override := extractPlanOverrideFromAuth(req); override != "" {
		return override
	}
	authID := strings.TrimSpace(req.AuthID)
	if authID != "" {
		usageMu.RLock()
		cached := planByAuthID[authID]
		usageMu.RUnlock()
		if cached != "" {
			return cached
		}
	}
	token, orgID := extractAuthCredentials(req.StorageJSON, req.Attributes)
	if probed := probeAccountPlanTier(req.HostCallbackID, token, orgID); probed != "" {
		if authID != "" {
			usageMu.Lock()
			planByAuthID[authID] = probed
			usageMu.Unlock()
		}
		return probed
	}
	return currentConfig().Plan
}
