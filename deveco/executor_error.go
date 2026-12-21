package main

import (
	"context"
	"errors"
)

// executorStatusError 是带 HTTP 状态码的插件执行错误。
//
// 插件错误回包若不带状态码，宿主只能按 500 处理：它无法区分
// 「请求体写错了」（重试无用）和「上游网关当时扛不住」（值得换号重试），
// 于是所有失败都会被轮换一遍账号。生产实测一次客户端请求最多换 6 个账号，
// 每个账号各等满一轮超时，失败被放大成数分钟。
type executorStatusError struct {
	// Status 是要透传给宿主的状态码。
	Status int
	// Message 是给宿主看的错误正文，不含凭据。
	Message string
	// cause 是原始错误，仅用于保留错误链。
	cause error
}

// Error 返回错误正文。
//
// [参数] 无。
// [返回] string：错误正文。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增执行错误封装。
func (e *executorStatusError) Error() string {
	return e.Message
}

// StatusCode 返回要透传给宿主的状态码。
//
// [参数] 无。
// [返回] int：HTTP 状态码。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增执行错误封装。
func (e *executorStatusError) StatusCode() int {
	return e.Status
}

// Unwrap 返回原始错误。
//
// [参数] 无。
// [返回] error：原始错误。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增执行错误封装。
func (e *executorStatusError) Unwrap() error {
	return e.cause
}

// executorErrorEnvelope 把上游失败包装成带真实状态码的错误。
//
// 状态码口径与宿主一致：
//
//   - 上游返回了状态码：原样带出（如 400 不重试）。
//   - 连接层超时没有状态码：按 504 报，宿主按上游超时处理。
//   - 其余未知错误：按 500 报，与宿主默认口径一致。
//
// 正文不再原样搬运上游响应：502 的正文是 nginx 生成的一整段 HTML 错误页，
// 客户端（New-API、各类 SDK）拿到后无法解析，用户侧只能看到一串尖括号标签。
// 网关级 5xx 统一换成一句可读文案，原始正文只留在插件日志里。
//
// [参数] err 上游返回的错误。
// [返回] error：带 http_status 的错误。
// 最近修改时间：2026-12-14 03:10:00；改动原因：让宿主按真实状态码决定是否轮换凭据。
// 2026-12-21 21:20:00；改动原因：5xx 不再把 HTML 错误页透传给客户端。
func executorErrorEnvelope(err error) error {
	if err == nil {
		return nil
	}
	status := upstreamStatusFromError(err)
	if status <= 0 {
		status = 500
	}
	message := err.Error()
	if status >= 500 && status <= 599 {
		message = msgUpstreamTransient
	}
	return &executorStatusError{
		Status:  status,
		Message: message,
		cause:   err,
	}
}

// executorStatusCode 取错误要透传给宿主的状态码。
//
// [参数] err 错误。
// [返回] int：状态码；取不到时为 0。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增执行错误封装。
func executorStatusCode(err error) int {
	if err == nil {
		return 0
	}
	var statusCoder interface{ StatusCode() int }
	if errors.As(err, &statusCoder) {
		return statusCoder.StatusCode()
	}
	return 0
}

// upstreamStatusFromError 从错误里取上游真实状态码。
//
// [参数] err 上游返回的错误。
// [返回] int：状态码；取不到时为 0。
// 最近修改时间：2026-12-14 03:10:00；改动原因：新增执行错误封装。
func upstreamStatusFromError(err error) int {
	if err == nil {
		return 0
	}
	var statusErr *upstreamStatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		return statusErr.Status
	}
	if code := executorStatusCode(err); code > 0 {
		return code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 504
	}
	return 0
}
