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

// classifyFailure 把一次上游失败归到账号级、模型级或上游瞬时故障。
//
// 判据顺序：先看 HTTP 状态码，再看响应体关键词，最后看连接层错误。
// 两者都无法判定时返回 failureClassNone：不进入冷却表，
// 避免把一次偶发网络抖动固化成模型级禁用。
//
// [参数] err 上游返回的错误。
// [返回] string：判定结果，取值为 failureClass* 之一。
// 最近修改时间：2026-12-14 02:20:00；改动原因：新增上游瞬时故障分类。
func classifyFailure(err error) string {
	if err == nil {
		return failureClassNone
	}
	var statusErr *upstreamStatusError
	if errors.As(err, &statusErr) {
		// 请求体错误直接判 none：重试与换号都没有意义，
		// 落进冷却只会把好账号冻掉。
		//
		// 这条必须早于正文关键词判定：上游的 400 正文常带
		// "invalid request"、"parameter"、"model" 等词，
		// 按关键词判会把它误认成模型级故障。
		if isRequestFaultStatus(statusErr.Status) {
			return failureClassNone
		}
		if class := classifyStatusCode(statusErr.Status); class != failureClassNone {
			return class
		}
		if class := classifyMessage(statusErr.Body); class != failureClassNone {
			return class
		}
		// 状态码与正文都判不出归属时保持 none：4xx 多是请求本身的问题，
		// 重试无用，判成瞬时故障只会把好账号冻住。
		return failureClassNone
	}
	if class := classifyMessage(err.Error()); class != failureClassNone {
		return class
	}
	if isTransientNetworkError(err) {
		return failureClassTransient
	}
	return failureClassNone
}

// isRequestFaultStatus 判断状态码是否属于请求体错误。
//
// 这类错误由客户端请求内容本身造成：换号重试与冷却都无济于事，
// 判成任何账号级或模型级故障都会误伤健康凭据。
// 口径与宿主的 clienterror.IsRequestFault 对齐。
//
// [参数] status HTTP 状态码。
// [返回] bool：是否属于请求体错误。
// 最近修改时间：2026-12-14 03:40:00；改动原因：新增，400 类失败不再冻住账号。
func isRequestFaultStatus(status int) bool {
	switch status {
	case 400, 409, 413, 422:
		return true
	default:
		return false
	}
}

// classifyStatusCode 按 HTTP 状态码判定失败归属。
//
// 401 与 403 指向凭据本身，404 与 405 指向请求目标。
// 429 是限流：既可能是账号级封禁也可能是模型级热区，
// 判不准时只按响应体继续判定。
// 5xx 判为上游瞬时故障：上游网关扛不住时的真实反馈。
//
// [参数] status HTTP 状态码。
// [返回] string：判定结果，取值为 failureClass* 之一。
// 最近修改时间：2026-12-14 02:20:00；改动原因：5xx 归入上游瞬时故障。
func classifyStatusCode(status int) string {
	switch status {
	case 401, 403:
		return failureClassAccount
	case 404, 405:
		return failureClassModel
	default:
		if isTransientStatusCode(status) {
			return failureClassTransient
		}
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
