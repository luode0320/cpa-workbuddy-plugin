package main

import (
	"errors"
	"strings"
)

// 失败分类的判定结果。
const (
	// failureClassNone 表示没有可判定的失败信息。
	failureClassNone = "none"
	// failureClassAccount 表示账号级失败：令牌失效、余额耗尽等。
	//
	// 账号级失败不进入模型级冷却：把同一个号的所有模型一起冻住
	// 会误伤那些其实可用的模型，正确处置是走余额守卫与续期机制。
	failureClassAccount = "account"
	// failureClassModel 表示模型级失败：某模型不存在、参数不兼容、
	// 上游明确拒绝该模型。
	failureClassModel = "model"
)

// 上游业务错误里代表账号级问题的关键词。
//
// 实测未观测到「配额耗尽」的真实错误码，因此这里只认明确指向
// 凭据本身的信号：令牌无效、登录过期、额度用尽、限流封禁。
var accountFailureKeywords = []string{
	"token",
	"unauthorized",
	"forbidden",
	"login",
	"session expired",
	"expired",
	"quota",
	"insufficient",
	"exhausted",
	"credential",
	"permission",
}

// 上游业务错误里代表模型级问题的关键词。
var modelFailureKeywords = []string{
	"model",
	"parameter",
	"unsupported",
	"not found",
	"invalid request",
	"incompatible",
}

// classifyFailure 把一次上游失败归到账号级或模型级。
//
// 判据顺序：先看 HTTP 状态码，再看响应体关键词。
// 两者都无法判定时返回 failureClassNone：不进入冷却表，
// 避免把一次偶发网络抖动固化成模型级禁用。
//
// [参数] err 上游返回的错误。
// [返回] string：判定结果，取值为 failureClass* 之一。
// 最近修改时间：2026-12-13 22:00:00；改动原因：新增失败分类。
func classifyFailure(err error) string {
	if err == nil {
		return failureClassNone
	}
	var statusErr *upstreamStatusError
	if errors.As(err, &statusErr) {
		if class := classifyStatusCode(statusErr.Status); class != failureClassNone {
			return class
		}
		return classifyMessage(statusErr.Body)
	}
	return classifyMessage(err.Error())
}

// classifyStatusCode 按 HTTP 状态码判定失败归属。
//
// 401 与 403 指向凭据本身，404 与 405 指向请求目标。
// 429 是限流：既可能是账号级封禁也可能是模型级热区，
// 判不准时只按响应体继续判定。
//
// [参数] status HTTP 状态码。
// [返回] string：判定结果，取值为 failureClass* 之一。
// 最近修改时间：2026-12-13 22:00:00；改动原因：新增失败分类。
func classifyStatusCode(status int) string {
	switch status {
	case 401, 403:
		return failureClassAccount
	case 404, 405:
		return failureClassModel
	default:
		return failureClassNone
	}
}

// classifyMessage 按响应体关键词判定失败归属。
//
// [参数] message 响应体或错误文本。
// [返回] string：判定结果，取值为 failureClass* 之一。
// 最近修改时间：2026-12-13 22:00:00；改动原因：新增失败分类。
func classifyMessage(message string) string {
	lowered := strings.ToLower(strings.TrimSpace(message))
	if lowered == "" {
		return failureClassNone
	}
	if containsAny(lowered, modelFailureKeywords) {
		return failureClassModel
	}
	if containsAny(lowered, accountFailureKeywords) {
		return failureClassAccount
	}
	return failureClassNone
}

// containsAny 判断文本是否命中任一关键词。
//
// [参数] text 已转小写的文本；keywords 关键词列表。
// [返回] bool：是否命中。
// 最近修改时间：2026-12-13 22:00:00；改动原因：新增失败分类。
func containsAny(text string, keywords []string) bool {
	for _, keyword := range keywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}
