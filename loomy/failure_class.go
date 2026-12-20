package main

import (
	"errors"
	"net/http"
	"strings"
)

// failureScope 是失败记账的维度。
type failureScope int

const (
	// failureScopeAuth 表示账号级失败，冷却整个账号。
	failureScopeAuth failureScope = iota
	// failureScopeAuthModel 表示账号乘模型级失败，只冷却该模型。
	failureScopeAuthModel
	// failureScopeRequest 表示请求本身的错误，不冷却任何东西。
	failureScopeRequest
)

// recordsCooldown 返回该维度是否应当写入冷却。
//
// [参数] 无。
// [返回] bool 是否写入冷却。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 失败维度判定。
func (s failureScope) recordsCooldown() bool {
	return s == failureScopeAuth || s == failureScopeAuthModel
}

// classifyUpstreamFailure 判定一次上游失败应记到哪个维度。
//
// 判据：传输错误（status 0）、5xx 与 429 记账号级；401/403/404/405 这类
// 账号级 4xx 记账号级；业务 400 属于请求本身，不记账。
//
// [参数] status HTTP 状态码；body 响应正文。
// [返回] failureScope 记账维度。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 失败分类。
func classifyUpstreamFailure(status int, body string) failureScope {
	if status == 0 || status >= 500 {
		return failureScopeAuth
	}
	if status == http.StatusTooManyRequests {
		return failureScopeAuth
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden ||
		status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return failureScopeAuth
	}
	if isSoftRateLimit(status, body) {
		return failureScopeAuth
	}
	if status >= 400 && status < 500 {
		return failureScopeRequest
	}
	return failureScopeAuth
}

// rateLimitMarkers 是限流类失败正文里可能出现的关键词（小写比较）。
var rateLimitMarkers = []string{"rate limit", "too many", "频繁", "限流", "请稍后再试"}

// quotaMarkers 是额度或积分耗尽类失败正文里可能出现的关键词（小写比较）。
var quotaMarkers = []string{"quota", "余额", "积分"}

// isSoftRateLimit 识别限流类失败。
//
// [参数] status HTTP 状态码；body 响应正文。
// [返回] bool 是否属于限流。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 限流判定。
func isSoftRateLimit(status int, body string) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	lower := strings.ToLower(body)
	for _, marker := range rateLimitMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isQuotaError 识别额度或积分耗尽类失败。
//
// [参数] body 响应正文。
// [返回] bool 是否属于额度类失败。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 额度失败判定。
func isQuotaError(body string) bool {
	lower := strings.ToLower(body)
	for _, marker := range quotaMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// shouldRotateOnStatus 判定该状态码是否值得在同请求内换号重试。
//
// 400 不换号：它是请求本身的问题，换号只会把同一个错误再撞一次。
// [参数] status HTTP 状态码。
// [返回] bool 是否换号。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 换号判定。
func shouldRotateOnStatus(status int) bool {
	if status == 0 || status >= 500 {
		return true
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	}
	return false
}

// failureScopeFor 返回一次失败对应的记账维度，供执行器统一调用。
//
// [参数] err 失败原因。
// [返回] failureScope 维度。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 失败维度统一入口。
func failureScopeFor(err error) failureScope {
	if err == nil {
		return failureScopeRequest
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return classifyUpstreamFailure(httpErr.status, string(httpErr.body))
	}
	var biz *streamBusinessError
	if errors.As(err, &biz) {
		return classifyUpstreamFailure(businessStatus(biz.code, biz.desc), biz.code+" "+biz.desc)
	}
	var upstream *catalogRequestError
	if errors.As(err, &upstream) {
		return classifyUpstreamFailure(upstream.status, upstream.message)
	}
	return failureScopeAuth
}
