// thinking.go maps a client-requested reasoning level onto the four upstream
// wire protocols' native thinking controls.
//
// Clients select the level by appending "(level)" to the model id, e.g.
// "glm-5.3(high)". The upstream protocols express the same intent very
// differently:
//
//	openai     -> reasoning_effort: "low|medium|high|..."
//	responses  -> reasoning.effort: "low|medium|high|..."
//	anthropic  -> thinking: {type: enabled, budget_tokens: N} + max_tokens headroom
//	gemini     -> generationConfig.thinkingConfig.{thinkingBudget|thinkingLevel}
package main

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// thinkingLevelOrder is the canonical escalation order used to snap an
// unsupported level onto the nearest supported one.
var thinkingLevelOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

// levelToBudget maps a named anthropic level onto a thinking token budget.
var levelToBudget = map[string]int{
	"minimal": 4096,
	"low":     4096,
	"medium":  16384,
	"auto":    16384,
	"high":    32768,
}

func isDisableLevel(s string) bool {
	switch s {
	case "none", "off", "0", "false":
		return true
	}
	return false
}

func applyChatThinkingSuffix(payload []byte, spec goModelSpec, suffix string) []byte {
	s := strings.ToLower(strings.TrimSpace(suffix))
	if s == "" {
		return payload
	}
	if isDisableLevel(s) {
		if containsLevel(spec.Levels, "none") {
			out, _ := sjson.SetBytes(payload, "reasoning_effort", "none")
			return out
		}
		out, _ := sjson.DeleteBytes(payload, "reasoning_effort")
		return out
	}
	if level := clampSupportedLevel(s, spec.Levels); level != "" {
		out, _ := sjson.SetBytes(payload, "reasoning_effort", level)
		return out
	}
	return payload
}

func applyResponsesThinkingSuffix(payload []byte, spec goModelSpec, suffix string) []byte {
	s := strings.ToLower(strings.TrimSpace(suffix))
	if s == "" {
		return payload
	}
	if isDisableLevel(s) {
		if containsLevel(spec.Levels, "none") {
			out, _ := sjson.SetBytes(payload, "reasoning.effort", "none")
			return out
		}
		out, _ := sjson.DeleteBytes(payload, "reasoning")
		return out
	}
	level := clampSupportedLevel(s, spec.Levels)
	if level == "" {
		level = s
	}
	out, _ := sjson.SetBytes(payload, "reasoning.effort", level)
	return out
}

// applyAnthropicThinkingSuffix enables extended thinking with a token budget.
// Two constraints must hold or the upstream rejects the call:
//   - budget_tokens < max_tokens, so max_tokens is raised to leave headroom;
//   - budget_tokens <= the model's MaxBudget when one is published.
func applyAnthropicThinkingSuffix(payload []byte, spec goModelSpec, suffix string) []byte {
	s := strings.ToLower(strings.TrimSpace(suffix))
	if s == "" {
		return payload
	}
	if isDisableLevel(s) {
		out, _ := sjson.SetBytes(payload, "thinking", map[string]any{"type": "disabled"})
		return out
	}
	budget := resolveAnthropicBudget(s, spec)
	if spec.MaxBudget > 0 && budget > spec.MaxBudget {
		budget = spec.MaxBudget
	}
	maxTokens := int(gjson.GetBytes(payload, "max_tokens").Int())
	if maxTokens <= budget {
		maxTokens = budget + 8192
		if spec.MaxOutput > 0 && int64(maxTokens) > spec.MaxOutput {
			maxTokens = int(spec.MaxOutput)
			if budget >= maxTokens && maxTokens > 2048 {
				budget = maxTokens - 1024
			}
		}
		payload, _ = sjson.SetBytes(payload, "max_tokens", maxTokens)
	}
	out, _ := sjson.SetBytes(payload, "thinking", map[string]any{
		"type":          "enabled",
		"budget_tokens": budget,
	})
	return out
}

func resolveAnthropicBudget(s string, spec goModelSpec) int {
	if parsed, errInt := strconv.Atoi(s); errInt == nil && parsed > 0 {
		return parsed
	}
	if budget, ok := levelToBudget[s]; ok {
		return budget
	}
	switch s {
	case "xhigh", "max", "ultra":
		if spec.MaxBudget > 0 {
			return spec.MaxBudget / 2
		}
		return 65536
	}
	return 16384
}

func applyGeminiThinkingSuffix(payload []byte, _ goModelSpec, suffix string) []byte {
	s := strings.ToLower(strings.TrimSpace(suffix))
	if s == "" {
		return payload
	}
	if isDisableLevel(s) {
		out, _ := sjson.SetBytes(payload, "generationConfig.thinkingConfig.thinkingBudget", 0)
		return out
	}
	if parsed, errInt := strconv.Atoi(s); errInt == nil && parsed > 0 {
		out, _ := sjson.SetBytes(payload, "generationConfig.thinkingConfig.thinkingBudget", parsed)
		return out
	}
	level := strings.ToUpper(s)
	switch level {
	case "LOW", "MEDIUM", "HIGH":
		out, _ := sjson.SetBytes(payload, "generationConfig.thinkingConfig.thinkingLevel", level)
		return out
	case "MINIMAL":
		out, _ := sjson.SetBytes(payload, "generationConfig.thinkingConfig.thinkingLevel", "LOW")
		return out
	default:
		out, _ := sjson.SetBytes(payload, "generationConfig.thinkingConfig.thinkingLevel", "HIGH")
		return out
	}
}

// clampSupportedLevel snaps a requested level onto the nearest level the model
// advertises. An empty supported list means "no constraint", so the request
// passes through untouched.
func clampSupportedLevel(requested string, supported []string) string {
	if len(supported) == 0 {
		return requested
	}
	for _, lvl := range supported {
		if strings.EqualFold(lvl, requested) {
			return lvl
		}
	}
	reqRank := -1
	for i, name := range thinkingLevelOrder {
		if name == requested {
			reqRank = i
			break
		}
	}
	if reqRank < 0 {
		return supported[len(supported)-1]
	}
	best := supported[len(supported)-1]
	bestDist := 1 << 30
	for _, cand := range supported {
		for i, name := range thinkingLevelOrder {
			if !strings.EqualFold(cand, name) {
				continue
			}
			dist := i - reqRank
			if dist < 0 {
				dist = -dist
			}
			if dist < bestDist {
				bestDist = dist
				best = cand
			}
		}
	}
	return best
}

func containsLevel(levels []string, target string) bool {
	for _, l := range levels {
		if strings.EqualFold(l, target) {
			return true
		}
	}
	return false
}
