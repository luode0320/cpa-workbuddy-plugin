package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// failoverMaxAttempts 是单次请求内最多尝试的账号数。
const failoverMaxAttempts = 4

// failoverAttempt 描述一次上游尝试的结果。
type failoverAttempt struct {
	// AuthID 本次尝试使用的账号标识。
	AuthID string
	// Session 本次尝试使用的凭据 session。
	Session string
	// Status 上游 HTTP 状态码，0 表示传输层失败。
	Status int
	// Body 上游错误体。
	Body []byte
	// Err 传输层错误。
	Err error
}

// failoverOutcome 是一次换号重试的最终结果。
type failoverOutcome struct {
	// Response 成功时的上游响应，调用方负责关闭 Body。
	Response *http.Response
	// UsedAuthID 最终使用的账号标识。
	UsedAuthID string
	// LastErr 最后一次失败原因。
	LastErr error
	// Attempts 实际尝试次数。
	Attempts int
}

// failoverCandidates 返回本次请求可用的账号候选，按当前池顺序。
//
// 排除处于冷却中的账号：账号级冷却在任何模型上让位，账号乘模型冷却只让位给
// 同一个模型。首个候选始终是宿主指定的账号，保证「首选账号」语义不丢。
//
// [参数] preferredAuthID 宿主指定的账号；model 上游模型名。
// [返回] []accountRecord 候选账号列表。
// 最近修改时间：2026-12-21 06:10:00；改动原因：换号候选读取前按需刷新账号池。
func failoverCandidates(preferredAuthID, model string) []accountRecord {
	ensurePool()
	records := pool.snapshot()
	out := make([]accountRecord, 0, len(records))
	seen := map[string]bool{}
	if preferred := pool.find(preferredAuthID); preferred != nil && preferred.Auth != nil && preferred.Auth.Session != "" {
		out = append(out, *preferred)
		seen[preferred.Name] = true
	}
	for _, rec := range records {
		if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
			continue
		}
		if seen[rec.Name] {
			continue
		}
		if isModelCoolingDown(rec.Name, model) {
			continue
		}
		seen[rec.Name] = true
		out = append(out, rec)
	}
	return out
}

// doWithFailover 按候选账号依次尝试上游请求，失败时换号重试。
//
// 换号判据：传输错误、5xx、429 与账号级 4xx 值得换号；400 属于请求本身，
// 立刻返回不换号。每次失败按分类写入冷却（账号级或账号乘模型级），
// 任意一次成功都会清零该账号的失败计数。
//
// [参数] ctx 上下文；model 上游模型名；preferredAuthID 宿主指定账号；
// send 发送一次请求的回调，返回上游响应或错误。
// [返回] failoverOutcome 结果。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 阶梯换号执行。
func doWithFailover(ctx context.Context, model, preferredAuthID string, send func(session string) (*http.Response, error)) failoverOutcome {
	candidates := failoverCandidates(preferredAuthID, model)
	outcome := failoverOutcome{}
	if len(candidates) == 0 {
		outcome.LastErr = errors.New("no available account")
		return outcome
	}
	if len(candidates) > failoverMaxAttempts {
		candidates = candidates[:failoverMaxAttempts]
	}
	for _, rec := range candidates {
		if err := ctx.Err(); err != nil {
			outcome.LastErr = err
			return outcome
		}
		outcome.Attempts++
		outcome.UsedAuthID = rec.Name
		resp, err := send(rec.Auth.Session)
		if err != nil {
			outcome.LastErr = err
			recordFailureScoped(rec.Name, model, failureScopeAuth)
			continue
		}
		if resp.StatusCode < 400 {
			recordSuccessScoped(rec.Name, model)
			outcome.Response = resp
			outcome.LastErr = nil
			return outcome
		}
		body, _ := readLimited(resp.Body, 64<<10)
		resp.Body.Close()
		outcome.LastErr = &httpStatusError{status: resp.StatusCode, body: body}
		scope := classifyUpstreamFailure(resp.StatusCode, string(body))
		recordFailureScoped(rec.Name, model, scope)
		if !shouldRotateOnStatus(resp.StatusCode) {
			return outcome
		}
	}
	return outcome
}

// readLimited 读取至多 limit 字节。
//
// [参数] r 读取器；limit 字节上限。
// [返回] []byte 读到的内容；error 读失败原因。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 有界读取工具。
func readLimited(r interface{ Read([]byte) (int, error) }, limit int64) ([]byte, error) {
	buf := make([]byte, 0, 1024)
	chunk := make([]byte, 4096)
	for int64(len(buf)) < limit {
		n, err := r.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			return buf, err
		}
	}
	return buf, nil
}
