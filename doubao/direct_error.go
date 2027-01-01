package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// 本文件把直连上游错误映射为宿主契约错误。
//
// 宿主根据 HTTPStatus、CredentialScoped、RetryAfterSeconds 与 Retryable 决定
// 是否冷却整个账号、只冷当前模型或直接返回客户端。

const (
	// directErrorCodeLoginRequired 是登录失效映射给宿主的错误码。
	directErrorCodeLoginRequired = "login_required"
	// directErrorCodeTimeout 是直连请求超时映射给宿主的错误码。
	directErrorCodeTimeout = "doubao_timeout"
	// directErrorCodeExecution 是直连请求通用失败映射给宿主的错误码。
	directErrorCodeExecution = "doubao_error"
	// directRateLimitDefaultRetryAfterSeconds 是限流未携带重试时长时的默认建议间隔（秒）。
	directRateLimitDefaultRetryAfterSeconds = 5
)

// directMappedError 同时携带宿主契约错误与原错误原因。
type directMappedError struct {
	// abi 是映射后的宿主契约错误。
	abi *pluginabi.Error
	// cause 是映射前的原始错误。
	cause error
}

// Error 返回宿主契约错误的说明文本。
// [参数] 无。
// [返回] 错误文本。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，保留宿主错误消息。
func (e *directMappedError) Error() string {
	if e == nil || e.abi == nil {
		return ""
	}
	return e.abi.Error()
}

// Unwrap 返回宿主错误与原错误，支持 errors.As 与 errors.Is 判断。
// [参数] 无。
// [返回] 可展开的错误列表。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，映射后仍可回溯原始取消与超时错误。
func (e *directMappedError) Unwrap() []error {
	if e == nil {
		return nil
	}
	if e.abi == nil {
		return []error{e.cause}
	}
	return []error{e.abi, e.cause}
}

// mapDirectError 把直连执行错误映射为宿主契约错误，已有契约错误原样保留。
// [参数] err: 直连执行错误。
// [返回] 宿主契约错误与原错误组合；nil 输入返回 nil。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，集中直连错误分类出口。
func mapDirectError(err error) error {
	if err == nil {
		return nil
	}
	var existing *pluginabi.Error
	if errors.As(err, &existing) && existing != nil {
		return err
	}
	abiErr := classifyDirectError(err)
	if abiErr == nil {
		return nil
	}
	return &directMappedError{abi: abiErr, cause: err}
}

// classifyDirectError 按直连错误分类标记生成宿主契约错误。
// [参数] err: 待分类错误。
// [返回] 宿主契约错误。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，覆盖登录失效 401、权限与风控 403、限流 429 与其余 5xx。
func classifyDirectError(err error) *pluginabi.Error {
	if err == nil {
		return nil
	}
	var existing *pluginabi.Error
	if errors.As(err, &existing) && existing != nil {
		return existing
	}
	var apiErr *directAPIError
	if errors.As(err, &apiErr) && apiErr != nil {
		text := apiErr.Error()
		switch {
		case apiErr.LoginRequired:
			abiErr := pluginabi.NewError(directErrorCodeLoginRequired, text, http.StatusUnauthorized)
			abiErr.CredentialScoped = true
			return abiErr
		case apiErr.PermissionDenied:
			return pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, text, http.StatusForbidden)
		case apiErr.RateLimited:
			abiErr := pluginabi.NewError(pluginabi.ErrorCodeTransientRateLimit, text, http.StatusTooManyRequests)
			abiErr.Retryable = true
			abiErr.RetryAfterSeconds = directRetryAfterSeconds(apiErr.RetryAfterMs)
			return abiErr
		case apiErr.RiskControl:
			return pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, text, http.StatusForbidden)
		default:
			status := http.StatusInternalServerError
			if apiErr.Status >= 500 && apiErr.Status < 600 {
				status = apiErr.Status
			}
			return pluginabi.NewError(directErrorCodeExecution, text, status)
		}
	}
	lower := strings.ToLower(err.Error())
	if errors.Is(err, context.DeadlineExceeded) || directIsTimeoutText(lower) {
		abiErr := pluginabi.NewError(directErrorCodeTimeout, err.Error(), http.StatusGatewayTimeout)
		abiErr.Retryable = true
		return abiErr
	}
	return pluginabi.NewError(directErrorCodeExecution, err.Error(), http.StatusInternalServerError)
}

// directRetryAfterSeconds 把毫秒等待时长换算为向上取整的秒数。
// [参数] retryAfterMs: 等待毫秒数。
// [返回] 建议重试秒数。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，宿主契约只接受整数秒。
func directRetryAfterSeconds(retryAfterMs int) int {
	if retryAfterMs <= 0 {
		return directRateLimitDefaultRetryAfterSeconds
	}
	seconds := (retryAfterMs + 999) / 1000
	if seconds <= 0 {
		return directRateLimitDefaultRetryAfterSeconds
	}
	return seconds
}

// directIsTimeoutText 判断错误文本是否属于超时。
// [参数] lower: 小写错误文本。
// [返回] 命中超时特征时返回 true。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，网络超时文本分类。
func directIsTimeoutText(lower string) bool {
	for _, marker := range []string{"deadline exceeded", "timed out", "timeout", "context deadline"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// directTimeoutFromSeconds 把秒数配置转成超时（非法值回落到 fallback）。
// [参数] seconds: 配置秒数；fallback: 缺省秒数。
// [返回] 超时时间。
// 最近修改时间：2027-01-03 10:00:00；改动原因：新增，统一超时配置换算。
func directTimeoutFromSeconds(seconds, fallback int) time.Duration {
	if seconds <= 0 {
		seconds = fallback
	}
	return time.Duration(seconds) * time.Second
}
