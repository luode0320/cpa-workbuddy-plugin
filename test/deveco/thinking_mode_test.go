package main

import (
	"testing"
)

// 思考能力翻译（2026-12-13）。
//
// 判据：上游 thinking_mode 只有 on 与 configurable 允许开启思考推理；
// 兜底静态清单必须与上游声明一致，否则宿主会把模型判为不可开思考。

// TestThinkingSupportedByModeAcceptsOnAndConfigurable 验证可开思考的两种取值。
func TestThinkingSupportedByModeAcceptsOnAndConfigurable(t *testing.T) {
	for _, mode := range []string{"on", "configurable", "ON", " configurable "} {
		if !thinkingSupportedByMode(mode) {
			t.Errorf("thinkingSupportedByMode(%q) = false, want true", mode)
		}
	}
}

// TestThinkingSupportedByModeRejectsOffAndUnknown 验证不支持与未知取值。
func TestThinkingSupportedByModeRejectsOffAndUnknown(t *testing.T) {
	for _, mode := range []string{"off", "disabled", "", "auto", "unknown"} {
		if thinkingSupportedByMode(mode) {
			t.Errorf("thinkingSupportedByMode(%q) = true, want false", mode)
		}
	}
}

// TestNormalizeThinkingModeRecognizesKnownValues 验证归一化结果。
func TestNormalizeThinkingModeRecognizesKnownValues(t *testing.T) {
	cases := map[string]string{
		"on":           thinkingModeOn,
		"configurable": thinkingModeConfigurable,
		"off":          thinkingModeOff,
		" ON ":         thinkingModeOn,
		"weird":        "",
	}
	for input, want := range cases {
		if got := normalizeThinkingMode(input); got != want {
			t.Errorf("normalizeThinkingMode(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestStaticModelsAllDeclareThinkingSupport 验证兜底清单全部声明可开思考。
//
// 上游实测三个模型的 thinking_mode 均为可开思考，兜底表漏标会让宿主
// 在上游不可达时把真实模型判为不支持思考。
func TestStaticModelsAllDeclareThinkingSupport(t *testing.T) {
	if len(staticModels) == 0 {
		t.Fatal("staticModels is empty")
	}
	for _, spec := range staticModels {
		if !spec.thinkingSupported {
			t.Errorf("static model %s does not declare thinking support", spec.modelID)
		}
	}
}

// TestSpecFromEntryTranslatesThinkingMode 验证上游条目翻译到思考标记。
func TestSpecFromEntryTranslatesThinkingMode(t *testing.T) {
	on := specFromEntry(modelConfigEntry{ModelID: "m1", ThinkingMode: "on"})
	if !on.thinkingSupported {
		t.Error("thinking_mode on must translate to thinkingSupported")
	}
	configurable := specFromEntry(modelConfigEntry{ModelID: "m2", ThinkingMode: "configurable"})
	if !configurable.thinkingSupported {
		t.Error("thinking_mode configurable must translate to thinkingSupported")
	}
	off := specFromEntry(modelConfigEntry{ModelID: "m3", ThinkingMode: "off"})
	if off.thinkingSupported {
		t.Error("thinking_mode off must not translate to thinkingSupported")
	}
}

// TestThinkingSupportDeclaresZeroAllowed 验证思考能力只声明开关不虚构档位。
//
// 上游只接受开与不开两态，没有预算与档位概念。
func TestThinkingSupportDeclaresZeroAllowed(t *testing.T) {
	support := thinkingSupport(modelSpec{modelID: "m", thinkingSupported: true})
	if support == nil {
		t.Fatal("thinkingSupport is nil for a thinking-capable model")
	}
	if !support.ZeroAllowed {
		t.Error("ZeroAllowed = false, want true")
	}
	if support.Min != 0 || support.Max != 0 {
		t.Errorf("Min/Max = %d/%d, want 0/0 (the upstream has no budget concept)", support.Min, support.Max)
	}
	if support.DynamicAllowed {
		t.Error("DynamicAllowed = true, want false (the upstream has no dynamic budget)")
	}
	if len(support.Levels) != 0 {
		t.Errorf("Levels = %v, want empty (the upstream has no named levels)", support.Levels)
	}
}

// TestThinkingSupportIsNilForUnsupportedModel 验证不支持思考的模型不声明能力。
func TestThinkingSupportIsNilForUnsupportedModel(t *testing.T) {
	if support := thinkingSupport(modelSpec{modelID: "m", thinkingSupported: false}); support != nil {
		t.Errorf("thinkingSupport = %+v, want nil", support)
	}
}
