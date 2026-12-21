package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestNextCheckinTimeSlots 验证槽位排期纯函数按 00/04/08/12/16/20 计算。
//
// 判据：整点前返回该整点；整点后顺延到下一槽位；跨天正确。
// 最近修改时间：2026-12-21 14:25:00；改动原因：新增 loomy 定时槽位回归。
func TestNextCheckinTimeSlots(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"before-midnight-slot", time.Date(2026, 12, 21, 0, 0, 0, 0, loc).Add(-time.Second), time.Date(2026, 12, 21, 0, 0, 0, 0, loc)},
		{"after-midnight-slot", time.Date(2026, 12, 21, 0, 0, 1, 0, loc), time.Date(2026, 12, 21, 4, 0, 0, 0, loc)},
		{"mid-afternoon", time.Date(2026, 12, 21, 13, 30, 0, 0, loc), time.Date(2026, 12, 21, 16, 0, 0, 0, loc)},
		{"after-last-slot", time.Date(2026, 12, 21, 20, 0, 1, 0, loc), time.Date(2026, 12, 22, 0, 0, 0, 0, loc)},
	}
	for _, tc := range cases {
		if got := nextCheckinTime(tc.now); !got.Equal(tc.want) {
			t.Fatalf("%s: nextCheckinTime = %v; want %v", tc.name, got, tc.want)
		}
	}
}

// TestNextCheckinFireTimeJitterRange 验证抖动落在 [0, 5m) 且不早于 now+1s。
//
// 判据：注入 0 与上限边界抖动后，唤醒时刻严格晚于 now 且不超过槽位+5m。
// 最近修改时间：2026-12-21 14:25:00；改动原因：新增 loomy 抖动区间回归。
func TestNextCheckinFireTimeJitterRange(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 21, 13, 30, 0, 0, loc)
	prev := schedulerJitterFn
	defer func() { schedulerJitterFn = prev }()

	schedulerJitterFn = func() time.Duration { return 0 }
	if got := nextCheckinFireTime(now); !got.Equal(time.Date(2026, 12, 21, 16, 0, 0, 0, loc)) {
		t.Fatalf("zero jitter = %v; want 16:00", got)
	}
	schedulerJitterFn = func() time.Duration { return schedulerJitterMax - time.Nanosecond }
	got := nextCheckinFireTime(now)
	if !got.After(now) {
		t.Fatalf("fire time %v not after now %v", got, now)
	}
	if max := time.Date(2026, 12, 21, 16, 0, 0, 0, loc).Add(schedulerJitterMax); got.After(max) {
		t.Fatalf("fire time %v beyond slot+max %v", got, max)
	}
	// 槽位已过且抖动接近 0 时，仍应严格晚于 now。
	schedulerJitterFn = func() time.Duration { return 0 }
	near := time.Date(2026, 12, 21, 16, 0, 0, 0, loc)
	if fire := nextCheckinFireTime(near); !fire.After(near) {
		t.Fatalf("fire time at slot %v; want strictly after %v", fire, near)
	}
}

// TestEnsureSchedulerIdempotent 验证 ensureScheduler 重复调用不重复启动循环。
//
// 判据：连续调用后 schedulerStop 保持同一个通道实例。
// 最近修改时间：2026-12-21 14:25:00；改动原因：新增 loomy 调度幂等回归。
func TestEnsureSchedulerIdempotent(t *testing.T) {
	schedulerStopMu.Lock()
	prev := schedulerStop
	schedulerStop = nil
	schedulerStopMu.Unlock()
	defer func() {
		schedulerStopMu.Lock()
		if schedulerStop != nil {
			close(schedulerStop)
		}
		schedulerStop = prev
		schedulerStopMu.Unlock()
	}()

	ensureScheduler()
	first := schedulerStop
	if first == nil {
		t.Fatal("schedulerStop = nil after ensureScheduler; want channel")
	}
	ensureScheduler()
	if schedulerStop != first {
		t.Fatal("second ensureScheduler replaced stop channel; want idempotent")
	}
}

// TestRunScheduledCheckinIsIdempotentPerAccount 验证定时 tick 每账号只领取一次任务。
//
// 判据：假上游首轮 tasks_done 为空时领取全部任务；第二轮 tasks_done 标记已完成
// 后不再调用 onboardingCompletePath；失败的任务不入 Done 并会在下一轮重试。
// 最近修改时间：2026-12-21 14:25:00；改动原因：新增 loomy 定时 tick 幂等回归。
func TestRunScheduledCheckinIsIdempotentPerAccount(t *testing.T) {
	done := map[string]bool{}
	var completeCalls atomic.Int32
	var checkinCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case checkinPath:
			checkinCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"daily_quota":100,"daily_balance":100}}`))
		case onboardingTasksPath:
			raw, _ := json.Marshal(map[string]any{"tasks": done})
			_, _ = w.Write([]byte(`{"code":0,"data":` + string(raw) + `}`))
		case onboardingCompletePath:
			completeCalls.Add(1)
			var body struct {
				Key string `json:"key"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Key == "share_soul" {
				// 模拟首个任务失败：失败不入 Done，下一轮重试。
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":500,"message":"upstream busy"}`))
				return
			}
			done[body.Key] = true
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case inviteCodesPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"codes":[]}}`))
		case activationPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"activated":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	restore := swapUpstreamBase(t, srv.URL)
	defer restore()

	prevPool := pool.snapshot()
	defer pool.replace(prevPool)
	defer resetPoolRefreshThrottle()
	pool.replace([]accountRecord{{Name: "loomy-tick.json", Auth: &StoredAuth{Session: "session-tick-0000000000", UserID: "30001"}}})

	runScheduledCheckin()
	firstCalls := completeCalls.Load()
	if firstCalls == 0 {
		t.Fatal("first tick made no onboarding complete calls; want task claims")
	}
	if checkinCalls.Load() == 0 {
		t.Fatal("first tick made no checkin call; want checkin")
	}
	if done["share_soul"] {
		t.Fatal("failed task marked done; want failure not recorded in tasks_done")
	}

	runScheduledCheckin()
	if completeCalls.Load() != firstCalls+1 {
		t.Fatalf("second tick complete calls = %d; want %d (only failed task retried)", completeCalls.Load(), firstCalls+1)
	}
}

// TestScheduledCheckinNoPanicWithoutHost 验证无宿主（空池）时 tick 不 panic。
//
// 判据：池为空时 runScheduledCheckin 直接返回，不触碰 host RPC。
// 最近修改时间：2026-12-21 14:25:00；改动原因：新增 loomy 无宿主 tick 回归。
func TestScheduledCheckinNoPanicWithoutHost(t *testing.T) {
	prevPool := pool.snapshot()
	defer pool.replace(prevPool)
	pool.replace(nil)
	resetPoolRefreshThrottle()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runScheduledCheckin()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("runScheduledCheckin blocked without host")
	}
}
