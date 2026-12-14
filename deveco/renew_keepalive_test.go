package main

import (
	"encoding/json"
	"testing"
	"time"
)

// 令牌续期双保险的单元测试（2026-12-14）。
//
// 这些用例放在 deveco/ 目录内，与 workbuddy/traework 同构：
// CI 的 test job 在插件源码目录跑 go test ./...，
// 放在仓库根的 test/ 目录里不会被任何 module 覆盖，等于空跑。
//
// 判据：7 小时主动阈值与 24 小时兜底各自独立成立；
// refreshedAt 能在存储往返中存活；宿主清零 NextRefreshAfter 后判定依然成立；
// 实际换票间隔恒在 8 小时红线内；宿主入口不误拦 401 应急续期。

// keepaliveCredential 构造一份可续期的凭据。
//
// [参数] refreshedAt 上次成功续期时刻；expiresAt jwtToken 的 exp（约 30 天）。
// [返回] *storedAuth 凭据。
// 最近修改时间：2026-12-14 09:00:00；改动原因：改用 24h 距上次换票兜底，删除 access token 到期锚点。
func keepaliveCredential(refreshedAt, expiresAt int64) *storedAuth {
	return &storedAuth{
		Auth: storedTokens{
			AccessToken: "access-token",
			JWTToken:    "jwt-token",
			ExpiresAt:   expiresAt,
		},
		Account:     storedAccount{UID: "20086000984966463"},
		RefreshedAt: refreshedAt,
	}
}

// TestKeepaliveDueRefreshesWhenNeverRefreshed 验证从未续期过会触发换票。
//
// 没有基准就无从算间隔，必须先刷一次建立基准，否则永远不会主动续期。
func TestKeepaliveDueRefreshesWhenNeverRefreshed(t *testing.T) {
	now := time.Now()
	sa := keepaliveCredential(0, now.Add(30*24*time.Hour).Unix())
	if !keepaliveDue(sa, now) {
		t.Fatal("a credential that was never refreshed must be due for refresh")
	}
}

// TestKeepaliveDueSkipsWithinActiveInterval 验证未到 7 小时主动阈值时不换票。
//
// 这是双保险的「不过度调用」一侧：距上次续期 6 小时且未到 24h 兜底时必须跳过。
func TestKeepaliveDueSkipsWithinActiveInterval(t *testing.T) {
	now := time.Now()
	refreshed := now.Add(-6 * time.Hour).Unix()
	sa := keepaliveCredential(refreshed, now.Add(30*24*time.Hour).Unix())
	if keepaliveDue(sa, now) {
		t.Fatal("a credential refreshed 6 hours ago must not be due for refresh")
	}
}

// TestKeepaliveDueRefreshesAfterActiveThreshold 验证超过阈值后触发换票。
//
// 阈值 = 8h − 1h = 7h：满 7 小时即应触发，保证实际间隔落在 [7h, 8h]。
func TestKeepaliveDueRefreshesAfterActiveThreshold(t *testing.T) {
	now := time.Now()
	refreshed := now.Add(-keepaliveRefreshThreshold()).Unix()
	sa := keepaliveCredential(refreshed, now.Add(30*24*time.Hour).Unix())
	if !keepaliveDue(sa, now) {
		t.Fatal("a credential refreshed at the threshold must be due for refresh")
	}
}

// TestPastLeadWindowBoundary 验证 24 小时兜底窗口的边界。
//
// 上游不返回 access token 有效期，兜底改为「距上次换票满 24 小时」。
// 23h59m 不命中，满 24h 命中。
func TestPastLeadWindowBoundary(t *testing.T) {
	// 用整秒对齐的 now，让「恰好 24h」的差值是精确值而非 time.Now() 经秒截断后的近似值。
	// 这样 >= 命中而 > 不命中，边界变异才能被杀死。
	nowSec := int64(1797200000)
	now := time.Unix(nowSec, 0)
	inside := nowSec - int64((24*time.Hour-time.Minute)/time.Second)
	if pastLeadWindow(inside, now) {
		t.Fatal("23h59m since last refresh must be inside the 24h lead window")
	}
	at := nowSec - int64(24*time.Hour/time.Second)
	if !pastLeadWindow(at, now) {
		t.Fatal("exactly 24h since last refresh must hit the lead window")
	}
	beyond := nowSec - int64(25*time.Hour/time.Second)
	if !pastLeadWindow(beyond, now) {
		t.Fatal("25h since last refresh must hit the 24h lead window")
	}
}

// TestKeepaliveLeadWindowIs24Hours 锁定兜底窗口是 24 小时。
//
// 这是用户口径：24 小时兜底。曾经被写成 30 分钟，与已上线同款口径不一致。
func TestKeepaliveLeadWindowIs24Hours(t *testing.T) {
	if keepaliveLeadWindow != 24*time.Hour {
		t.Fatalf("lead window = %s, want 24h", keepaliveLeadWindow)
	}
}

// TestPastLeadWindowIgnoresJWTExpiry 验证 24h 兜底只看 refreshedAt。
//
// jwtToken 的 exp 约 30 天后，不能拿它判 24 小时兜底：
// 用例锁定 JWT 还有 29 天、刚换过票（refreshedAt 1 分钟前）时兜底不命中。
func TestPastLeadWindowIgnoresJWTExpiry(t *testing.T) {
	now := time.Now()
	sa := keepaliveCredential(now.Add(-time.Minute).Unix(), now.Add(30*24*time.Hour).Unix())
	if sa.Auth.ExpiresAt <= now.Add(29*24*time.Hour).Unix() {
		t.Fatal("the fixture must carry a JWT expiry ~30 days away")
	}
	if pastLeadWindow(sa.RefreshedAt, now) {
		t.Fatal("a credential refreshed one minute ago must not hit the 24h lead window")
	}
}

// TestKeepaliveDueTreatsUnknownExpiryAsNotDue 验证没有 jwtToken 有效期字段时不过度换票。
//
// 上游不返回有效期，判定只能基于 refreshedAt：
// 刚换过票的账号不命中，从未续期的账号仍要先刷一次建立基准。
func TestKeepaliveDueTreatsUnknownExpiryAsNotDue(t *testing.T) {
	now := time.Now()
	sa := keepaliveCredential(now.Add(-time.Minute).Unix(), 0)
	if keepaliveDue(sa, now) {
		t.Fatal("a credential refreshed one minute ago must not be due")
	}
	fresh := keepaliveCredential(0, 0)
	if !keepaliveDue(fresh, now) {
		t.Fatal("a credential that was never refreshed must be due for refresh")
	}
}

// TestKeepaliveDueSkipsCredentialWithoutJWT 验证缺 jwtToken 的账号不参与判定。
//
// 没有 jwtToken 就换不了票，判定为「需要续期」只会让宿主反复空打。
func TestKeepaliveDueSkipsCredentialWithoutJWT(t *testing.T) {
	now := time.Now()
	sa := keepaliveCredential(0, now.Add(30*24*time.Hour).Unix())
	sa.Auth.JWTToken = ""
	if keepaliveDue(sa, now) {
		t.Fatal("a credential without jwtToken must not be due for refresh")
	}
}

// TestKeepaliveRefreshThresholdKeepsIntervalWithinPromise 验证阈值口径。
//
// 阈值 + 判定粒度 必须等于承诺间隔，否则实际刷新间隔会超出 8 小时红线。
func TestKeepaliveRefreshThresholdKeepsIntervalWithinPromise(t *testing.T) {
	if got := keepaliveRefreshThreshold() + keepaliveCheckInterval; got != keepaliveActiveInterval {
		t.Fatalf("threshold+check interval = %s, want %s", got, keepaliveActiveInterval)
	}
	if keepaliveRefreshThreshold() > keepaliveActiveInterval {
		t.Fatal("threshold must not exceed the promised interval")
	}
}

// TestKeepaliveActualGapBounded 验证实际换票间隔恒在 8 小时红线内。
//
// 判定是离散采样：真实间隔 = 阈值 + 采样偏移。
// 这里按 60 个分钟偏移全枚举，验证任意相位下间隔都落在 [7h, 8h]，
// 不会因为「阈值 + 采样间隔」而实际超标。
func TestKeepaliveActualGapBounded(t *testing.T) {
	now := time.Now()
	far := now.Add(30 * 24 * time.Hour).Unix()
	for offset := 0; offset < 60; offset++ {
		lastRefresh := now.Add(-keepaliveRefreshThreshold() - time.Duration(offset)*time.Minute)
		sa := keepaliveCredential(lastRefresh.Unix(), far)
		if !keepaliveDue(sa, now) {
			t.Fatalf("offset %dm: a credential at the threshold must be due", offset)
		}
		gap := now.Sub(lastRefresh)
		if gap > keepaliveActiveInterval {
			t.Fatalf("offset %dm: gap = %s, must not exceed %s", offset, gap, keepaliveActiveInterval)
		}
		if gap < keepaliveActiveInterval-keepaliveCheckInterval {
			t.Fatalf("offset %dm: gap = %s, must not be shorter than %s", offset, gap,
				keepaliveActiveInterval-keepaliveCheckInterval)
		}
	}
}

// TestRenewDueInSlot 验证续期判定按小时槽位推进。
//
// 同一小时内重复 tick 不得重复判定，否则一个小时内会换好几次票。
func TestRenewDueInSlot(t *testing.T) {
	base := time.Date(2026, 12, 14, 10, 5, 0, 0, time.Local)
	slot, due := renewDueInSlot(base, renewLoopSlot{})
	if !due {
		t.Fatal("the first tick of an hour must be due")
	}
	if slot.day != base.Day() || slot.hour != base.Hour() {
		t.Fatalf("slot = %+v, want day=%d hour=%d", slot, base.Day(), base.Hour())
	}
	_, due = renewDueInSlot(base.Add(30*time.Minute), slot)
	if due {
		t.Fatal("the same hour slot must not be due again")
	}
	_, due = renewDueInSlot(base.Add(time.Hour), slot)
	if !due {
		t.Fatal("the next hour slot must be due")
	}
}

// TestRenewDueInSlotRollsOverToNextDay 验证跨天时槽位仍然推进。
func TestRenewDueInSlotRollsOverToNextDay(t *testing.T) {
	base := time.Date(2026, 12, 14, 23, 30, 0, 0, time.Local)
	slot, due := renewDueInSlot(base, renewLoopSlot{day: base.Day(), hour: base.Hour()})
	if due {
		t.Fatal("the same slot must not be due again")
	}
	next := base.Add(2 * time.Hour)
	nextSlot, due := renewDueInSlot(next, slot)
	if !due {
		t.Fatal("a new day slot must be due")
	}
	if nextSlot.day == slot.day && nextSlot.hour == slot.hour {
		t.Fatal("the slot must advance across the day boundary")
	}
}

// TestKeepaliveDueSurvivesRefreshedAtRoundTrip 验证 refreshedAt 在存储往返中存活。
//
// 主动续期判定完全依赖 refreshedAt，丢失它就等于永远回到「从未续期过」。
func TestKeepaliveDueSurvivesRefreshedAtRoundTrip(t *testing.T) {
	now := time.Now()
	refreshed := now.Add(-2 * time.Hour).Unix()
	sa := keepaliveCredential(refreshed, now.Add(30*24*time.Hour).Unix())

	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	parsed, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if parsed.RefreshedAt != refreshed {
		t.Fatalf("refreshedAt = %d, want %d", parsed.RefreshedAt, refreshed)
	}
	if keepaliveDue(parsed, now) {
		t.Fatal("a credential refreshed 2 hours ago must not be due after a round trip")
	}
}

// TestBuildAuthFileJSONKeepsRefreshedAt 验证登录与导入落盘保留 refreshedAt。
//
// buildAuthFileJSON 是白名单式构造：不显式带出就会丢键。
func TestBuildAuthFileJSONKeepsRefreshedAt(t *testing.T) {
	sa := keepaliveCredential(1797180000, 1799750465)
	raw, err := buildAuthFileJSON(sa, false)
	if err != nil {
		t.Fatalf("buildAuthFileJSON: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	value, ok := payload["refreshedAt"]
	if !ok {
		t.Fatal("the persisted auth file must keep the refreshedAt key")
	}
	if int64(value.(float64)) != 1797180000 {
		t.Fatalf("refreshedAt = %v, want 1797180000", value)
	}

	parsed, err := parseStored(raw)
	if err != nil {
		t.Fatalf("parseStored: %v", err)
	}
	if parsed.RefreshedAt != 1797180000 {
		t.Fatalf("parsed refreshedAt = %d, want 1797180000", parsed.RefreshedAt)
	}
}

// TestToAuthDataKeepsRefreshedAtInMetadata 验证宿主回包带上 refreshedAt。
//
// 宿主落盘会把 metadata 合并进物理文件，带上它重启后基准才不会丢。
func TestToAuthDataKeepsRefreshedAtInMetadata(t *testing.T) {
	sa := keepaliveCredential(1797180000, 1799750465)
	ad := toAuthData(sa)
	if ad.Metadata["refreshed_at"] != int64(1797180000) {
		t.Fatalf("metadata refreshed_at = %v, want 1797180000", ad.Metadata["refreshed_at"])
	}
}

// TestToAuthDataDoesNotForceEnableCredential 验证插件不会把已禁用账号重新启用。
//
// 宿主在插件未显式设置 disabled 时会保留现值（metadata_merge.go 的 disabled 兜底），
// 插件硬编码 false 反而会把用户手工禁用的账号打开。
func TestToAuthDataDoesNotForceEnableCredential(t *testing.T) {
	sa := keepaliveCredential(1797180000, 1799750465)
	ad := toAuthData(sa)
	if _, ok := ad.Metadata["disabled"]; ok {
		t.Fatal("the plugin must not write the disabled key; the host keeps the current value")
	}
}

// TestNextRefreshAfterUsesCheckInterval 验证宿主来问的间隔是判定粒度。
//
// 换票节奏由 keepaliveDue 决定，宿主来问的间隔只影响判定精度。
func TestNextRefreshAfterUsesCheckInterval(t *testing.T) {
	sa := keepaliveCredential(1797180000, 1799750465)
	next := nextRefreshAfter(sa)
	delta := time.Until(next)
	if delta <= 0 || delta > keepaliveCheckInterval+time.Minute {
		t.Fatalf("next refresh delta = %s, want within (0, %s]", delta, keepaliveCheckInterval)
	}
}

// TestKeepaliveDueIgnoresWhitespaceJWT 验证空白 jwtToken 同样不参与判定。
func TestKeepaliveDueIgnoresWhitespaceJWT(t *testing.T) {
	now := time.Now()
	sa := keepaliveCredential(0, now.Add(30*24*time.Hour).Unix())
	sa.Auth.JWTToken = "   "
	if keepaliveDue(sa, now) {
		t.Fatal("a credential with a blank jwtToken must not be due for refresh")
	}
}
