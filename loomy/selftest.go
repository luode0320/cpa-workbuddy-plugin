package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// selfTestPrompt 是一键测试发送的探测提示词。
	selfTestPrompt = "这是连通性测试，请只回复：OK"
	// selfTestMaxTokens 是一键测试允许的最大输出 token，越小越省积分。
	selfTestMaxTokens = 1
	// selfTestTimeout 是一键测试的整体超时。
	selfTestTimeout = 60 * time.Second
)

// selfTestResult 是一键测试中单个账号的结果。
type selfTestResult struct {
	AuthID  string `json:"auth_id"`
	Account string `json:"account"`
	Model   string `json:"model"`
	OK      bool   `json:"ok"`
	Status  int    `json:"status"`
	MS      int64  `json:"ms"`
	Reply   string `json:"reply,omitempty"`
	Error   string `json:"error,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
}

// selfTestResponse 是一键测试的汇总回包。
type selfTestResponse struct {
	Model   string           `json:"model"`
	Pass    int              `json:"pass"`
	Fail    int              `json:"fail"`
	Skipped int              `json:"skipped"`
	Items   []selfTestResult `json:"items"`
}

// selfTestRequest 是一个账号的探活入参。
type selfTestRequest struct {
	Session string
	AuthID  string
	Model   string
}

// selfTestProbe 是当前生效的探活执行函数，测试可替换为假实现。
var selfTestProbe pingProbe = probeSessionPing

// selfTestDefaultModel 是未指定模型时使用的默认模型。
const selfTestDefaultModel = "spark-x2.6"

// selectSelfTestTargets 挑选一键测试的目标账号。
//
// [参数] authID 指定账号，空串表示全部；records 账号池快照。
// [返回] []accountRecord 目标列表。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 一键测试目标挑选。
func selectSelfTestTargets(authID string, records []accountRecord) []accountRecord {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return records
	}
	out := make([]accountRecord, 0, 1)
	for _, rec := range records {
		if rec.Name == authID || strings.TrimSuffix(rec.Name, ".json") == strings.TrimSuffix(authID, ".json") {
			out = append(out, rec)
		}
	}
	return out
}

// handleSelfTest 处理面板一键测试请求。
//
// [参数] body 请求正文，可含 auth_id / model。
// [返回] map[string]any 汇总回包。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 一键测试处理器。
func handleSelfTest(body []byte) map[string]any {
	var payload struct {
		AuthID string `json:"auth_id"`
		Model  string `json:"model"`
	}
	_ = json.Unmarshal(body, &payload)
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		model = selfTestDefaultModel
	}
	targets := selectSelfTestTargets(payload.AuthID, pool.snapshot())
	resp := selfTestResponse{Model: modelPrefix + model, Items: make([]selfTestResult, 0, len(targets))}
	if len(targets) == 0 {
		return map[string]any{"error": "account not found", "model": resp.Model, "pass": 0, "fail": 0, "skipped": 0, "items": []selfTestResult{}}
	}
	results := runSelfTest(targets, model)
	for _, item := range results {
		switch {
		case item.Skipped:
			resp.Skipped++
		case item.OK:
			resp.Pass++
		default:
			resp.Fail++
		}
	}
	resp.Items = results
	return map[string]any{
		"model":   resp.Model,
		"pass":    resp.Pass,
		"fail":    resp.Fail,
		"skipped": resp.Skipped,
		"items":   resp.Items,
	}
}

// runSelfTest 并发执行多个账号的探活。
//
// [参数] targets 目标账号；model 上游模型 id。
// [返回] []selfTestResult 与 targets 等长的结果列表。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 一键测试并发执行。
func runSelfTest(targets []accountRecord, model string) []selfTestResult {
	results := make([]selfTestResult, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, selfTestConcurrency)
	for i, rec := range targets {
		results[i] = selfTestResult{AuthID: rec.Name, Account: accountLabel(rec.Auth), Model: model}
		if rec.Disabled {
			results[i].Skipped = true
			results[i].Error = skipDisabledMessage
			continue
		}
		if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
			results[i].Status = http.StatusUnauthorized
			results[i].Error = "没有 session"
			continue
		}
		wg.Add(1)
		i, rec := i, rec
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out := selfTestProbe(context.Background(), rec.Auth.Session, model)
			results[i] = selfTestResult{
				AuthID:  rec.Name,
				Account: accountLabel(rec.Auth),
				Model:   model,
				OK:      out.OK,
				Status:  out.Status,
				MS:      out.MS,
				Reply:   out.Reply,
				Error:   out.Error,
				Skipped: out.Skipped,
			}
		}()
	}
	wg.Wait()
	return results
}

// selfTestConcurrency 是一键测试的并发上限。
const selfTestConcurrency = 4

// selfTestBody 构造探活请求体：流式、只要首个有效输出帧。
//
// [参数] model 上游模型 id。
// [返回] []byte JSON 请求体。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活请求体构造。
func selfTestBody(model string) []byte {
	doc := map[string]any{
		"model":      model,
		"stream":     true,
		"max_tokens": selfTestMaxTokens,
		"messages":   []map[string]string{{"role": "user", "content": selfTestPrompt}},
	}
	raw, _ := json.Marshal(doc)
	return escapeNonASCII(raw)
}

// readFirstOutput 从 SSE 流里读首个有效输出帧。
//
// 遇到 [DONE] 立即返回并停止读取；遇到业务错误帧直接返回错误；
// 只有 reasoning_content 的帧不算有效输出，但文本帧立即算。
//
// [参数] body 上游响应体。
// [返回] string 首帧文本；error 失败原因。
// 最近修改时间：2026-12-21 02:30:00；改动原因：新增 Loomy 探活首帧读取。
func readFirstOutput(body io.Reader) (string, error) {
	br := newSSEReader(body)
	for {
		ev, err := readSSEEvent(br)
		if len(strings.TrimSpace(string(ev))) > 0 {
			data := sseData(ev)
			if code, desc := appErr(data); code != "" {
				return "", &streamBusinessError{code: code, desc: desc}
			}
			if isDoneEvent(ev) {
				return "", nil
			}
			if text := sseOutputText(data); text != "" {
				return text, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", nil
			}
			return "", err
		}
	}
}
