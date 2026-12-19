package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestConfigureKeepaliveIntervalHours 锁定 keepalive_interval_hours 的配置
// 解析与夹取口径：缺键回落缺省 8h，合法值生效，超过 8 被夹到 8（红线），
// 非法值不覆盖当前值。
//
// 为什么必须测配置解析：判定阈值完全由该配置决定，「配了不生效」会让线上
// 仍按 8h 判定却以为改成了 4h，运维看到的现象是「改了没反应」。
func TestConfigureKeepaliveIntervalHours(t *testing.T) {
	defer setKeepaliveIntervalHours(0)

	apply := func(yaml string) {
		raw, _ := json.Marshal(map[string]any{"config_yaml": []byte(yaml)})
		configure(raw)
	}

	// 缺键：回落缺省 8h。
	apply("token_keepalive: true\n")
	if got := keepaliveActiveInterval(); got != defaultKeepaliveActiveInterval {
		t.Fatalf("缺键时 interval = %v, want %v", got, defaultKeepaliveActiveInterval)
	}

	// 合法值：4h 生效。
	apply("keepalive_interval_hours: 4\n")
	if got := keepaliveActiveInterval(); got != 4*time.Hour {
		t.Fatalf("配置 4 时 interval = %v, want 4h", got)
	}

	// 超过上限：夹到 8h 红线。
	apply("keepalive_interval_hours: 24\n")
	if got := keepaliveActiveInterval(); got != maxKeepaliveActiveInterval {
		t.Fatalf("配置 24 时 interval = %v, want clamped %v", got, maxKeepaliveActiveInterval)
	}
	if got := keepaliveRequestedInterval(); got != 24*time.Hour {
		t.Fatalf("requested interval = %v, want 24h（原值必须可见）", got)
	}

	// 非法值不会被当成合法间隔：Atoi 失败后维持 nextKeepaliveIntervalHours
	// 的缺省 0，最终回落缺省 8h（不会被当成 24h 之类的越界值）。
	apply("keepalive_interval_hours: abc\n")
	if got := keepaliveRequestedInterval(); got != defaultKeepaliveActiveInterval {
		t.Fatalf("非法值后 requested interval = %v, want %v", got, defaultKeepaliveActiveInterval)
	}
}

// TestConfigureKeepaliveIntervalHoursZeroFallsBack 锁定 0 的语义：配置里写 0
// 表示使用缺省值，而不是「永不续期」。
func TestConfigureKeepaliveIntervalHoursZeroFallsBack(t *testing.T) {
	defer setKeepaliveIntervalHours(0)
	raw, _ := json.Marshal(map[string]any{"config_yaml": []byte("keepalive_interval_hours: 0\n")})
	configure(raw)
	if got := keepaliveActiveInterval(); got != defaultKeepaliveActiveInterval {
		t.Fatalf("配置 0 时 interval = %v, want %v", got, defaultKeepaliveActiveInterval)
	}
}

// TestPanelExpiresAtField 断言面板 JSON 契约带出 expires_at：国际版此前没有
// 该字段，面板因此看不到授权到期时间（国内版有）。
func TestPanelExpiresAtField(t *testing.T) {
	acct := wbAccount{ExpiresAt: "2026-12-31T00:00:00Z"}
	raw, err := json.Marshal(acct)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"expires_at":"2026-12-31T00:00:00Z"`) {
		t.Fatalf("面板 JSON 缺 expires_at: %s", raw)
	}
	// 零值必须被 omitempty 省略，避免旧账号显示成 1970 年。
	empty, _ := json.Marshal(wbAccount{})
	if strings.Contains(string(empty), "expires_at") {
		t.Fatalf("零值不应输出 expires_at: %s", empty)
	}
}

// TestPanelHTMLRendersExpiresAt 断言卡片模板真的渲染「授权到期」行：后端字段
// 有了但前端不渲染等于没补。
func TestPanelHTMLRendersExpiresAt(t *testing.T) {
	raw, err := os.ReadFile("panel.html")
	if err != nil {
		t.Fatalf("read panel.html: %v", err)
	}
	html := string(raw)
	if !strings.Contains(html, "授权到期") {
		t.Fatal("panel.html 缺少「授权到期」展示行")
	}
	if !strings.Contains(html, "a.expires_at") {
		t.Fatal("panel.html 未读取 expires_at 字段")
	}
}
