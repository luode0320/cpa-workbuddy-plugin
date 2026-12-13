package main

import (
	"errors"
	"testing"
	"time"
)

// 模型级冷却与失败分类（2026-12-13）。
//
// 判据：冷却阶梯 60 秒基数、10 分钟封顶；同账号不同模型互不影响；
// 成功一次清零；账号级失败不进冷却表；冷却状态不产生任何文件写入。

// resetCooldowns 清空冷却表，供每个用例独立起步。
func resetCooldowns() {
	modelCooldownMu.Lock()
	modelCooldowns = map[string]modelCooldownEntry{}
	modelCooldownMu.Unlock()
}

// TestModelCooldownDurationEscalatesAndCaps 验证阶梯递增与封顶。
func TestModelCooldownDurationEscalatesAndCaps(t *testing.T) {
	if got := modelCooldownDuration(1); got != modelCooldownBase {
		t.Errorf("duration(1) = %s, want %s", got, modelCooldownBase)
	}
	if got := modelCooldownDuration(3); got != 3*modelCooldownBase {
		t.Errorf("duration(3) = %s, want %s", got, 3*modelCooldownBase)
	}
	if got := modelCooldownDuration(100); got != modelCooldownMax {
		t.Errorf("duration(100) = %s, want the cap %s", got, modelCooldownMax)
	}
	if got := modelCooldownDuration(0); got != modelCooldownBase {
		t.Errorf("duration(0) = %s, want %s", got, modelCooldownBase)
	}
}

// TestMarkModelCooldownEscalatesOnRepeatedFailure 验证连续失败时长递增。
func TestMarkModelCooldownEscalatesOnRepeatedFailure(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	first := markModelCooldown("deveco-u-1.json", "GLM-5.3")
	second := markModelCooldown("deveco-u-1.json", "GLM-5.3")
	if second <= first {
		t.Errorf("second duration %s must be longer than the first %s", second, first)
	}
}

// TestModelCooldownIsolatesModels 验证同账号不同模型互不影响。
func TestModelCooldownIsolatesModels(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	if !isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("the failed model must be cooling down")
	}
	if isModelCoolingDown("deveco-u-1.json", "DeepSeek-V4.1-Flash-1017") {
		t.Error("another model of the same account must stay available")
	}
}

// TestModelCooldownIsolatesAccounts 验证不同账号互不影响。
func TestModelCooldownIsolatesAccounts(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	if isModelCoolingDown("deveco-u-2.json", "GLM-5.3") {
		t.Error("another account must stay available")
	}
}

// TestClearModelCooldownResetsStrikes 验证成功一次清零计数。
func TestClearModelCooldownResetsStrikes(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	clearModelCooldown("deveco-u-1.json", "GLM-5.3")
	if isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("a success must clear the cooldown")
	}
	fresh := markModelCooldown("deveco-u-1.json", "GLM-5.3")
	if fresh != modelCooldownBase {
		t.Errorf("duration after a success = %s, want the base %s", fresh, modelCooldownBase)
	}
}

// TestModelCooldownNormalizesModelName 验证模型名归一化。
func TestModelCooldownNormalizesModelName(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	markModelCooldown("deveco-u-1.json", "GLM-5.3")
	if !isModelCoolingDown("deveco-u-1.json", " glm-5.3 ") {
		t.Error("the model name must be normalized before lookup")
	}
}

// TestModelCooldownDisabledByConfig 验证开关关闭时不冷却。
func TestModelCooldownDisabledByConfig(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	setConfigForTest(featureConfig{ModelCooldownEnabled: boolPtr(false)})
	resetCooldowns()
	defer resetCooldowns()
	if markModelCooldown("deveco-u-1.json", "GLM-5.3") != 0 {
		t.Error("the cooldown duration must be zero when the switch is off")
	}
	if isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("nothing must be cooling down when the switch is off")
	}
}

// TestPruneModelCooldownsRemovesExpiredEntries 验证过期冷却被清理。
func TestPruneModelCooldownsRemovesExpiredEntries(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	modelCooldownMu.Lock()
	modelCooldowns[modelCooldownKey("deveco-u-1.json", "GLM-5.3")] = modelCooldownEntry{
		Until:   time.Now().Add(-time.Minute),
		Strikes: 1,
	}
	modelCooldownMu.Unlock()
	if isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("an expired entry must not block the model")
	}
	modelCooldownMu.Lock()
	remaining := len(modelCooldowns)
	modelCooldownMu.Unlock()
	if remaining != 0 {
		t.Errorf("entries = %d, want 0 after the expiry sweep", remaining)
	}
}

// TestClassifyFailureSeparatesAccountAndModel 验证失败分类。
func TestClassifyFailureSeparatesAccountAndModel(t *testing.T) {
	if got := classifyFailure(&upstreamStatusError{Status: 401}); got != failureClassAccount {
		t.Errorf("401 class = %q, want %q", got, failureClassAccount)
	}
	if got := classifyFailure(&upstreamStatusError{Status: 404}); got != failureClassModel {
		t.Errorf("404 class = %q, want %q", got, failureClassModel)
	}
	if got := classifyFailure(errors.New("model glm-5.3 not found")); got != failureClassModel {
		t.Errorf("model-not-found class = %q, want %q", got, failureClassModel)
	}
	if got := classifyFailure(errors.New("token expired")); got != failureClassAccount {
		t.Errorf("token-expired class = %q, want %q", got, failureClassAccount)
	}
	if got := classifyFailure(errors.New("connection reset")); got != failureClassTransient {
		t.Errorf("connection-reset class = %q, want %q", got, failureClassTransient)
	}
	if got := classifyFailure(nil); got != failureClassNone {
		t.Errorf("nil class = %q, want %q", got, failureClassNone)
	}
}

// TestRecordExecutorOutcomeIgnoresAccountFailure 验证账号级失败不进冷却。
func TestRecordExecutorOutcomeIgnoresAccountFailure(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	req := executorRequestForTest("deveco-u-1.json", "GLM-5.3")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 401})
	if isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("an account-level failure must not enter the model cooldown table")
	}
}

// TestRecordExecutorOutcomeCoolsDownOnModelFailure 验证模型级失败进冷却。
func TestRecordExecutorOutcomeCoolsDownOnModelFailure(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	req := executorRequestForTest("deveco-u-1.json", "GLM-5.3")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 404})
	if !isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("a model-level failure must enter the model cooldown table")
	}
}

// TestRecordExecutorOutcomeClearsOnSuccess 验证成功清零冷却。
func TestRecordExecutorOutcomeClearsOnSuccess(t *testing.T) {
	resetConfigForTest()
	defer resetConfigForTest()
	resetCooldowns()
	defer resetCooldowns()
	req := executorRequestForTest("deveco-u-1.json", "GLM-5.3")
	recordExecutorOutcome(req, &upstreamStatusError{Status: 404})
	recordExecutorOutcome(req, nil)
	if isModelCoolingDown("deveco-u-1.json", "GLM-5.3") {
		t.Error("a success must clear the cooldown")
	}
}
