package main

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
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

// failoverCandidates 返回本次请求可用的账号候选：首选固定置首，其余随机打散。
//
// 排除处于冷却中的账号：账号级冷却在任何模型上让位，账号乘模型冷却只让位给
// 同一个模型。宿主指定的首选账号固定排在第一位，保证「首选账号」语义不丢；
// 其余备选顺序随机打散，避免失败重试流量永远压在同一条固定备选上。
//
// [参数] preferredAuthID 宿主指定的账号；model 上游模型名。
// [返回] []accountRecord 候选账号列表。
// 最近修改时间：2026-12-21 17:55:00；改动原因：备选候选随机打散且保留首选置首语义。
func failoverCandidates(preferredAuthID, model string) []accountRecord {
	ensurePool()
	records := pool.snapshot()
	out := make([]accountRecord, 0, len(records))
	seen := map[string]bool{}
	if preferred := pool.find(preferredAuthID); preferred != nil && preferred.Auth != nil && preferred.Auth.Session != "" && !isModelCoolingDown(preferred.Name, model) {
		out = append(out, *preferred)
		seen[preferred.Name] = true
	}
	rest := make([]accountRecord, 0, len(records))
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
		rest = append(rest, rec)
	}
	if len(rest) > 1 {
		// 洗牌备选：换号起点随机，让重试流量同样摊到各个健康账号。
		schedulerRandMu.Lock()
		schedulerRand.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
		schedulerRandMu.Unlock()
	}
	return append(out, rest...)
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
		outcome.LastErr = allAccountsCoolingDownErr(model)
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

// openStreamWithFailover 按候选账号依次发起流式请求，失败时换号重试。
//
// 与 doWithFailover 的区别：流式请求要保留 200 响应的 Body 供后续泵读取，
// 因此成功时直接返回 *http.Response，失败时按分类写冷却并换下一个账号。
//
// [参数] ctx 上下文；model 上游模型名；preferredAuthID 宿主指定账号；
// client 上游客户端；body 请求体。
// [返回] *http.Response 上游响应（调用方负责关闭 Body）；string 实际使用的账号名；
// error 最终失败原因。
// 最近修改时间：2026-12-21 17:00:00；改动原因：新增 Loomy 流式换号入口。
func openStreamWithFailover(ctx context.Context, model, preferredAuthID string, client *http.Client, body []byte) (*http.Response, string, error) {
	candidates := failoverCandidates(preferredAuthID, model)
	if len(candidates) == 0 {
		return nil, "", allAccountsCoolingDownErr(model)
	}
	if len(candidates) > failoverMaxAttempts {
		candidates = candidates[:failoverMaxAttempts]
	}
	var lastErr error
	for _, rec := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		resp, err := postChat(ctx, client, rec.Auth.Session, body, true)
		if err != nil {
			lastErr = err
			recordFailureScoped(rec.Name, model, failureScopeAuth)
			continue
		}
		if resp.StatusCode < 400 {
			recordSuccessScoped(rec.Name, model)
			return resp, rec.Name, nil
		}
		msg, _ := readLimited(resp.Body, 64<<10)
		resp.Body.Close()
		lastErr = &httpStatusError{status: resp.StatusCode, body: msg}
		scope := classifyUpstreamFailure(resp.StatusCode, string(msg))
		recordFailureScoped(rec.Name, model, scope)
		if !shouldRotateOnStatus(resp.StatusCode) {
			return nil, "", lastErr
		}
	}
	if lastErr == nil {
		lastErr = allAccountsCoolingDownErr(model)
	}
	return nil, "", lastErr
}

// collectStreamWithFailover 按候选账号依次发起流式请求并收成离散分片。
//
// 用于宿主未下发 stream_id 的同步路径：与主路径共用同一套换号与冷却记账。
//
// [参数] ctx 上下文；model 上游模型名；preferredAuthID 宿主指定账号；body 请求体。
// [返回] []pluginapi.ExecutorStreamChunk 分片列表；error 失败原因。
// 最近修改时间：2026-12-21 17:00:00；改动原因：新增 Loomy 同步流换号收集。
func collectStreamWithFailover(ctx context.Context, model, preferredAuthID string, body []byte) ([]pluginapi.ExecutorStreamChunk, error) {
	client := httpClient(0)
	resp, _, err := openStreamWithFailover(ctx, model, preferredAuthID, client, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, errRead := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if errRead != nil {
		return nil, errRead
	}
	if code, desc := appErr(firstJSON(raw)); code != "" {
		return nil, &streamBusinessError{code: code, desc: desc}
	}
	chunks := make([]pluginapi.ExecutorStreamChunk, 0, 16)
	for _, part := range splitSSE(raw) {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: part})
	}
	return chunks, nil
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
