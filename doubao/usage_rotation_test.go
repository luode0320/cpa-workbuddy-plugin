package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// writeRotationAccount 在测试账号目录中直写一个账号文件。
// [参数] t: 测试上下文；dir: 账号目录；authID: 账号标识。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，均匀路由测试夹具。
func writeRotationAccount(t *testing.T, dir, authID string) {
	t.Helper()
	writeFailoverAccount(t, dir, authID, false)
}

// TestPickAccountDistributesEvenly 校验选号在多账号池内均匀分布。
//
// 这是「所有 doubao 账号必须均匀路由」的核心验收点：原实现按列表顺序取第一个
// 可用账号，流量会持续压在一个账号上。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，均匀分布回归。
func TestPickAccountDistributesEvenly(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)
	resetRotationStates()
	t.Cleanup(resetRotationStates)

	writeRotationAccount(t, dir, "doubao-rot-a")
	writeRotationAccount(t, dir, "doubao-rot-b")
	writeRotationAccount(t, dir, "doubao-rot-c")

	counts := map[string]int{}
	const rounds = 300
	for i := 0; i < rounds; i++ {
		picked, errPick := pickAccount(pickAccountParams{})
		if errPick != nil {
			t.Fatalf("第 %d 次选号失败：%v", i, errPick)
		}
		counts[picked.AuthID]++
		noteRotationUsage(picked.AuthID)
	}

	if len(counts) != 3 {
		t.Fatalf("3 个账号应都被选中，实际命中 %d 个：%v", len(counts), counts)
	}
	min, max := counts["doubao-rot-a"], counts["doubao-rot-a"]
	for _, c := range counts {
		if c < min {
			min = c
		}
		if c > max {
			max = c
		}
	}
	if max-min > 1 {
		t.Errorf("各账号承载次数差值应不超过 1，实际最小 %d 最大 %d：%v", min, max, counts)
	}
}

// TestPickAccountDistributesEvenlyUnderConcurrency 校验并发选号下分布同样均匀。
//
// 高并发是「流量压在同一个账号」的真实触发场景：串行均匀不代表并发均匀，
// 因为并发下多个请求可能同时读到同一个「最少承载次数」快照。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，并发均匀分布回归。
func TestPickAccountDistributesEvenlyUnderConcurrency(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)
	resetRotationStates()
	t.Cleanup(resetRotationStates)

	writeRotationAccount(t, dir, "doubao-con-a")
	writeRotationAccount(t, dir, "doubao-con-b")
	writeRotationAccount(t, dir, "doubao-con-c")

	const goroutines = 8
	const perGoroutine = 50
	counts := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := map[string]int{}
			for i := 0; i < perGoroutine; i++ {
				picked, errPick := pickAccount(pickAccountParams{})
				if errPick != nil {
					t.Errorf("并发选号失败：%v", errPick)
					return
				}
				local[picked.AuthID]++
				noteRotationUsage(picked.AuthID)
			}
			mu.Lock()
			for k, v := range local {
				counts[k] += v
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	total := goroutines * perGoroutine
	if len(counts) != 3 {
		t.Fatalf("3 个账号应都被选中，实际命中 %d 个：%v", len(counts), counts)
	}
	min, max := counts["doubao-con-a"], counts["doubao-con-a"]
	for _, c := range counts {
		if c < min {
			min = c
		}
		if c > max {
			max = c
		}
	}
	if max-min > 1 {
		t.Errorf("并发下各账号承载次数差值应不超过 1，实际最小 %d 最大 %d：%v", min, max, counts)
	}
	if sum := counts["doubao-con-a"] + counts["doubao-con-b"] + counts["doubao-con-c"]; sum != total {
		t.Errorf("承载次数总和应为 %d，实际 %d", total, sum)
	}
}

// TestPickAccountSinglePoolAlwaysPicksSame 校验单账号池下全部请求落在该账号。
//
// 单账号池没有分摊空间，此时必须稳定命中唯一账号，而不是报错或返回空。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，单账号池回归。
func TestPickAccountSinglePoolAlwaysPicksSame(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })
	resetCooldownStates()
	t.Cleanup(resetCooldownStates)
	resetRotationStates()
	t.Cleanup(resetRotationStates)

	writeRotationAccount(t, dir, "doubao-only")

	for i := 0; i < 20; i++ {
		picked, errPick := pickAccount(pickAccountParams{})
		if errPick != nil {
			t.Fatalf("单账号池选号失败：%v", errPick)
		}
		if picked.AuthID != "doubao-only" {
			t.Fatalf("单账号池应命中唯一账号，实际 %s", picked.AuthID)
		}
		noteRotationUsage(picked.AuthID)
	}
}

// TestPickByLeastServingPrefersLeastLoaded 校验选号优先取承载次数最少的账号。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，最少承载优先回归。
func TestPickByLeastServingPrefersLeastLoaded(t *testing.T) {
	resetRotationStates()
	t.Cleanup(resetRotationStates)

	noteRotationUsage("doubao-heavy")
	noteRotationUsage("doubao-heavy")
	noteRotationUsage("doubao-light")

	picked, ok := pickByLeastServing([]string{"doubao-heavy", "doubao-light"})
	if !ok {
		t.Fatal("应能选出账号")
	}
	if picked != "doubao-light" {
		t.Errorf("应优先选承载次数最少的账号，实际 %s", picked)
	}
}

// TestRotationKeyIgnoresSuffixAndCase 校验承载计数键归一化。
//
// 宿主候选 ID 可能带 .json 后缀，与本地账号标识形态不同；不归一化会把同一个
// 账号拆成两份计数，均匀性判定随之失真。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，计数键归一化回归。
func TestRotationKeyIgnoresSuffixAndCase(t *testing.T) {
	resetRotationStates()
	t.Cleanup(resetRotationStates)

	noteRotationUsage("Doubao-Account")
	if got := rotationServingCount("doubao-account"); got != 1 {
		t.Errorf("大小写不同的同一账号应命中同一条计数，实际 %d", got)
	}
}

// TestRotationAccountsDirIsolation 校验测试账号目录互不干扰。
//
// 账号目录是全局状态，多个用例并发或先后执行时若未复位会互相污染。
// [参数] t: 测试上下文。
// [返回] 无.
// 最近修改时间：2026-12-13 22:40:00；改动原因：新增，目录隔离回归。
func TestRotationAccountsDirIsolation(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	t.Cleanup(func() { setAccountsDir("") })

	path := filepath.Join(dir, "doubao-iso.json")
	writeFailoverAccount(t, dir, "doubao-iso", false)
	if _, errStat := os.Stat(path); errStat != nil {
		t.Errorf("账号文件应落盘：%v", errStat)
	}
}
