package main

import (
	"strings"
	"sync"
)

// 本文件实现账号均匀路由：让流量在账号池内均匀分摊，而不是长期压在一个账号上。
//
// 为什么需要：原选号逻辑按账号列表顺序取第一个可用账号，宿主侧候选集一旦稳定，
// 高并发流量就会持续打在同一个账号上——单个账号很快触达上游频率限制，整池的
// 额度与配额也没被利用起来。
//
// 为什么不用「用满 N 分钟才让位」那套：那是 workbuddy 的语义，目标是让长期承流的
// 单号主动让位。doubao 的诉求是「所有账号均匀路由」，即同等流量下每个账号的
// 承载次数尽量一致。两种机制目标不同，按承载次数分摊更直接地命中诉求。
//
// 判定口径：以「本进程观测到的承载请求次数」为准，取次数最少的一批账号作为候选。
// 次数相同时按账号标识排序取稳定序，避免同一时刻的并发请求把游标推得忽前忽后。
//
// 状态只存内存：不写账号文件、不写 DB，进程重启即清空。与失败冷却一致。

var (
	// rotationMu 保护 rotationCounts 与 rotationCursor。
	rotationMu sync.Mutex
	// rotationCounts 记录每个账号已被承载的请求次数。
	rotationCounts = make(map[string]int)
	// rotationCursor 是同次数账号之间的轮转游标。
	rotationCursor int
)

// rotationKey 归一化账号标识，作为承载次数的键。
//
// 大小写与首尾空白不敏感：宿主下发的候选 ID 可能带 .json 后缀，与本地账号文件
// 的标识形态不同，不归一化会把同一个账号拆成两份计数，均匀性判定随之失真。
// [参数] authID: 账号标识。
// [返回] 归一化后的键；输入为空时返回空串。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，承载次数键归一化。
func rotationKey(authID string) string {
	return strings.ToLower(strings.TrimSpace(authID))
}

// noteRotationUsage 记录一次请求由该账号承载。
//
// 只在请求确实由该账号服务成功后调用：失败换号不算该账号承载过，否则重试会把
// 承载次数灌到没真正干活的账号上。
// [参数] authID: 实际承载请求的账号标识。
// [返回] 该账号累计承载次数。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，承载次数记账入口。
func noteRotationUsage(authID string) int {
	key := rotationKey(authID)
	if key == "" {
		return 0
	}
	rotationMu.Lock()
	defer rotationMu.Unlock()
	rotationCounts[key]++
	return rotationCounts[key]
}

// rotationServingCount 返回账号已被承载的请求次数。
// [参数] authID: 账号标识。
// [返回] 承载次数；无记录时返回 0。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，承载次数查询。
func rotationServingCount(authID string) int {
	key := rotationKey(authID)
	if key == "" {
		return 0
	}
	rotationMu.Lock()
	defer rotationMu.Unlock()
	return rotationCounts[key]
}

// pickByLeastServing 在候选账号中选出承载次数最少的一个。
//
// 候选里可能混有「从未承载过」的账号与承载过若干次的账号，取最少者能让流量自然
// 摊平。次数相同的多个账号按标识排序后从游标位置取，保证同一批请求落到不同账号，
// 而不是每次都挑同一个。
//
// 全池只有一条候选时直接返回它：此时没有分摊空间，返回错误会让整个请求失败。
// [参数] candidates: 候选账号标识列表。
// [返回] 选中的账号标识与是否成功。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，最少承载次数选号。
func pickByLeastServing(candidates []string) (string, bool) {
	if len(candidates) == 0 {
		return "", false
	}

	rotationMu.Lock()
	defer rotationMu.Unlock()

	// 1. 取承载次数最少的一批候选。
	best := -1
	least := 0
	var pool []string
	for _, id := range candidates {
		key := rotationKey(id)
		if key == "" {
			continue
		}
		count := rotationCounts[key]
		if best < 0 || count < least {
			best = count
			least = count
			pool = pool[:0]
			pool = append(pool, id)
			continue
		}
		if count == least {
			pool = append(pool, id)
		}
	}
	if len(pool) == 0 {
		return "", false
	}
	if len(pool) == 1 {
		return pool[0], true
	}

	// 2. 同次数候选按标识排序，游标在其上轮转。
	sortStrings(pool)
	idx := rotationCursor % len(pool)
	rotationCursor++
	return pool[idx], true
}

// sortStrings 对字符串切片做就地升序排序。
//
// 单独抽出来是因为排序在均匀选号里是判定的一部分（保证同次数候选的顺序稳定），
// 不该让选号函数同时承担「排序 + 选号」两件事。
// [参数] items: 待排序切片。
// [返回] 无.
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，稳定序排序。
func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

// resetRotationStates 清空全部承载计数（仅测试使用）。
// [参数] 无.
// [返回] 无.
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，避免测试间状态串扰。
func resetRotationStates() {
	rotationMu.Lock()
	defer rotationMu.Unlock()
	rotationCounts = make(map[string]int)
	rotationCursor = 0
}
