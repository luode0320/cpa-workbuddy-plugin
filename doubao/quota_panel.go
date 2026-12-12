package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// quotaLookupTimeout 是单账号额度查询的超时上限。
//
// 额度端点本身很快（生产实测单次约 1 秒内返回），但它要过账号闸门排队，
// 闸门等待叠加网络耗时可能明显变长，因此给一个独立上限，
// 避免面板为了等额度把整张卡片列表拖死。
const quotaLookupTimeout = 20 * time.Second

// quotaLookupConcurrency 是额度查询的并发上限。
//
// 取 4 是权衡结果：账号少时几乎瞬时完成，账号多时也不会一次性打开过多
// 上游连接把宿主资源打满。
const quotaLookupConcurrency = 4

// handleQuotaQuery 返回账号的订阅额度视图。
//
// 路由独立于 /accounts 是刻意的：额度查询要打真实上游，耗时可达秒级，
// 并进账号列表会让整个面板的常规刷新都被拖慢。面板因此并行发起两个请求，
// 账号列表先到先渲染，额度随后补齐。
//
// query 参数 auth_index 可选：给了只查该账号，不给则查全部账号。
// 单账号失败不影响其它账号：失败项只带 error 字段，其余字段留空。
// [参数] req: 管理请求。
// [返回] {quotas: [...], count: N}；账号列表读取失败时返回 {error}。
// 最近修改时间：2026-12-13 02:10:00；改动原因：新增，订阅额度查询路由。
func handleQuotaQuery(req pluginapi.ManagementRequest) map[string]any {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return map[string]any{"error": fmt.Sprintf("读取账号失败：%v", errList)}
	}

	// 1. 指定账号时只查这一个：面板的「刷新额度」按钮按账号触发。
	authIndex := ""
	if vals := req.Query["auth_index"]; len(vals) > 0 {
		authIndex = strings.TrimSpace(vals[0])
	}
	targets := accounts
	if authIndex != "" {
		found, errFind := findAccountForTest(authIndex)
		if errFind != nil {
			return map[string]any{"error": errFind.Error()}
		}
		targets = []*StoredAuth{found}
	}

	// 2. 跳过已禁用账号：禁用意味着用户主动停用这个账号，没必要替它查额度。
	active := make([]*StoredAuth, 0, len(targets))
	for _, sa := range targets {
		if sa != nil && !sa.Disabled {
			active = append(active, sa)
		}
	}

	// 3. 并发查询：每个账号独立取闸门许可，互不排队，墙钟时间取决于最慢的一个。
	//
	// 并发数设上限：账号多时一次全开会同时打开几十条上游连接，既可能触发
	// 上游频率风控，也会把宿主进程的文件描述符打满。
	results := make([]*quotaInfo, len(active))
	var waitGroup sync.WaitGroup
	semaphore := make(chan struct{}, quotaLookupConcurrency)
	for idx, sa := range active {
		waitGroup.Add(1)
		go func(index int, account *StoredAuth) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			results[index] = fetchQuotaForPanel(account, quotaLookupTimeout)
		}(idx, sa)
	}
	waitGroup.Wait()

	return map[string]any{
		"quotas": results,
		"count":  len(results),
	}
}

// fetchQuotaForPanel 查询单个账号的额度，失败时降级成带 error 的视图。
//
// 面板要的是「每个账号一行额度」，因此单个账号查不到额度不能让整次查询失败：
// 失败项照样返回，只是额度字段为空并带 error 说明。
// [参数] sa: 账号；timeout: 请求超时。
// [返回] 额度视图；失败时 error 字段非空。
// 最近修改时间：2026-12-13 02:10:00；改动原因：新增，单账号失败降级。
func fetchQuotaForPanel(sa *StoredAuth, timeout time.Duration) *quotaInfo {
	if sa == nil {
		return &quotaInfo{Error: "账号为空"}
	}

	info, errFetch := fetchQuota(sa, timeout)
	if errFetch != nil {
		// 登录态失效要单独标出来：它对应的处置是重新授权，与「额度暂时查不到」不同。
		authInvalid := false
		var upErr *upstreamError
		if errors.As(errFetch, &upErr) {
			authInvalid = upErr.isAuthFailure()
		}
		return &quotaInfo{
			AuthID:      sa.AuthID,
			Label:       sa.Label,
			AuthInvalid: authInvalid,
			Error:       errFetch.Error(),
		}
	}
	return info
}
