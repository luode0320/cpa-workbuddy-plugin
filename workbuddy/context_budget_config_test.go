package main

import "testing"

// applyContextBudgetYAML 把一段 config_yaml 喂给 configure()，模拟宿主重载配置。
//
// [参数] t: 当前测试；yaml: 待应用的配置片段。
// [返回] 无。
func applyContextBudgetYAML(t *testing.T, yaml string) {
	t.Helper()
	configure(configYAMLForTest(t, yaml))
}

// TestContextCharBudgetConfigApplies 锁定 context_char_budget 配置键真的生效。
//
// 为什么需要这个用例: 裁剪模块自带 setContextCharBudget，但接线前生产代码里
// 没有任何调用点——CHANGELOG 承诺的「填 0 关闭裁剪」实际不存在，一旦裁剪在
// 上游引发协议性 400（2026-11-29 的 11148 就是这样），运维没有不回滚版本的
// 止血手段。本用例从 config_yaml 走完整解析链路，断言该键能改到运行时预算。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestContextCharBudgetConfigApplies(t *testing.T) {
	orig := loadedContextCharBudget()
	t.Cleanup(func() { setContextCharBudget(orig) })

	cases := []struct {
		name string
		yaml string
		want int
	}{
		{"填 0 关闭裁剪", "context_char_budget: 0\n", 0},
		{"自定义预算", "context_char_budget: 123456\n", 123456},
		{"带引号", "context_char_budget: \"8000\"\n", 8000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setContextCharBudget(orig)
			applyContextBudgetYAML(t, c.yaml)
			if got := loadedContextCharBudget(); got != c.want {
				t.Fatalf("预算 = %d; want %d", got, c.want)
			}
		})
	}
}

// TestContextCharBudgetConfigAbsentKeepsCurrent 锁定缺键时不覆盖当前预算。
//
// 语义要求：无关的重载不能把「运维手工填 0 关闭裁剪」这个止血状态悄悄打开。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestContextCharBudgetConfigAbsentKeepsCurrent(t *testing.T) {
	orig := loadedContextCharBudget()
	t.Cleanup(func() { setContextCharBudget(orig) })

	setContextCharBudget(0)
	applyContextBudgetYAML(t, "retry_on_4xx: 3\n")
	if got := loadedContextCharBudget(); got != 0 {
		t.Fatalf("缺键时预算被改写为 %d; want 保持 0", got)
	}
}

// TestContextCharBudgetConfigInvalidIgnored 锁定非法值不生效。
//
// [参数] t: 当前测试。
// [返回] 无。
func TestContextCharBudgetConfigInvalidIgnored(t *testing.T) {
	orig := loadedContextCharBudget()
	t.Cleanup(func() { setContextCharBudget(orig) })

	setContextCharBudget(5000)
	applyContextBudgetYAML(t, "context_char_budget: -1\n")
	if got := loadedContextCharBudget(); got != 5000 {
		t.Fatalf("负数应被忽略，预算 = %d; want 5000", got)
	}
	applyContextBudgetYAML(t, "context_char_budget: abc\n")
	if got := loadedContextCharBudget(); got != 5000 {
		t.Fatalf("非数字应被忽略，预算 = %d; want 5000", got)
	}
}
