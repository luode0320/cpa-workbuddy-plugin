package config

import (
	"strings"
	"testing"
)

// TestCreditThresholdYAMLLoading 校验三条积分线能从 YAML 加载并生效。
//
// 三条线承载用户「积分低于 100 就提前禁用」的运营诉求：
//   - low-credit-disable-below：硬禁用线，低于它写盘停用；
//   - credit-preserve-below：保活线，低于它但不低于禁用线的账号降权让位；
//   - credit-reenable-below：恢复滞回线，被停用账号须回升到该值才恢复。
//
// [参数] t：测试句柄。
// [返回] 无。
func TestCreditThresholdYAMLLoading(t *testing.T) {
	cfg, err := Load([]byte(withKey + "low-credit-disable-below: 30\ncredit-preserve-below: 200\ncredit-reenable-below: 300\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.CreditThresholdValues()
	if got.Disable != 30 || got.Preserve != 200 || got.Reenable != 300 {
		t.Fatalf("thresholds = %+v, want disable=30 preserve=200 reenable=300", got)
	}
}

// TestCreditThresholdDefaultsWhenUnset 校验未配置时三条线取默认值。
// [参数] t：测试句柄。
// [返回] 无。
func TestCreditThresholdDefaultsWhenUnset(t *testing.T) {
	cfg, err := Load([]byte(withKey))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.CreditThresholdValues()
	if got.Disable != DefaultLowCreditDisableBelow || got.Preserve != DefaultCreditPreserveBelow || got.Reenable != DefaultCreditReenableBelow {
		t.Fatalf("thresholds = %+v, want defaults", got)
	}
}

// TestResolveCreditThresholdsRejectsIllegalOrder 校验三条线的次序约束。
//
// 次序错了档位语义就失效：保活线低于禁用线时保活档不可达；
// 恢复线低于保活线时账号还在保活档就被放回路由。
// [参数] t：测试句柄。
// [返回] 无。
func TestResolveCreditThresholdsRejectsIllegalOrder(t *testing.T) {
	num := func(v float64) *float64 { return &v }
	cases := []struct {
		name                        string
		disable, preserve, reenable float64
		wantErr                     string
	}{
		{name: "negative disable", disable: -1, preserve: 100, reenable: 100, wantErr: "low-credit-disable-below"},
		{name: "preserve below disable", disable: 50, preserve: 20, reenable: 100, wantErr: "credit-preserve-below"},
		{name: "reenable below preserve", disable: 20, preserve: 100, reenable: 50, wantErr: "credit-reenable-below"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveCreditThresholds(num(tc.disable), num(tc.preserve), num(tc.reenable))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestCreditThresholdValuesFallsBackOnIllegalConfig 校验非法配置回落到默认值。
//
// 阈值配错不该让插件整体起不来，但也不该悄悄改变判据：这里回落到默认值。
// [参数] t：测试句柄。
// [返回] 无。
func TestCreditThresholdValuesFallsBackOnIllegalConfig(t *testing.T) {
	// 保活线低于硬禁用线：保活档不可达，配置非法。
	disable := 50.0
	preserve := 20.0
	cfg := Config{LowCreditDisableBelow: &disable, CreditPreserveBelow: &preserve}
	got := cfg.CreditThresholdValues()
	if got.Disable != DefaultLowCreditDisableBelow || got.Preserve != DefaultCreditPreserveBelow || got.Reenable != DefaultCreditReenableBelow {
		t.Fatalf("thresholds = %+v, want defaults", got)
	}
}
