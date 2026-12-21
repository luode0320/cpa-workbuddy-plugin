package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	// loomyVersion 是网关要求的客户端版本头，取自 Loomy 桌面客户端。
	loomyVersion = "2.0.0"
	// clientUA 是出站 UA。网关会拒绝 "Go-http-client/1.1" 这类形态（403），
	// 因此固定成官方桌面客户端的形态。
	clientUA = "Loomy|Desktop|Electron|macOS"
	// chatPath 是对话补全路径，拼在网关基址之后。
	chatPath = "/chat/completions"
	// modelsPath 是模型清单路径，拼在网关基址之后。
	modelsPath = "/models"
	// modelsTimeout 是拉取模型清单的超时，必须短于宿主等待注册的耐心。
	modelsTimeout = 20 * time.Second
	// maxModelsBody 是模型清单响应的最大读取字节数。
	maxModelsBody = 1 << 20
)

// gatewayModel 是网关返回的一条模型描述。
type gatewayModel struct {
	ID               string
	Name             string
	ContextLength    int64
	MaxOutput        int64
	Type             string
	ReasoningEfforts []string
	Capabilities     struct {
		Vision          bool
		FunctionCalling bool
	}
}

// gatewayURL 把路径拼到网关基址上。
//
// [参数] path 以 / 开头的路径。
// [返回] string 完整 URL。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 网关地址拼接。
func gatewayURL(path string) string {
	return currentConfig().upstreamBase() + path
}

// setAuthHeaders 给网关请求带上凭据与客户端标识。
//
// [参数] req 待发出的请求；session 是换票得到的 model-session。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 网关鉴权头。
func setAuthHeaders(req *http.Request, session string) {
	req.Header.Set("Authorization", "Bearer "+session)
	req.Header.Set("token", session)
	req.Header.Set("traceparent", traceparent())
	req.Header.Set("loomy-version", loomyVersion)
	req.Header.Set("User-Agent", clientUA)
}

// gatewayGet 以 GET 方式访问网关并返回原始响应。
//
// [参数] path 路径；session 凭据；timeout 超时；limit 最大读取字节数。
// [返回] []byte 响应体；int 状态码；error 传输错误。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 网关 GET 封装。
func gatewayGet(path, session string, timeout time.Duration, limit int64) ([]byte, int, error) {
	req, err := http.NewRequest(http.MethodGet, gatewayURL(path), nil)
	if err != nil {
		return nil, 0, err
	}
	setAuthHeaders(req, session)
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return raw, resp.StatusCode, err
}

// appErr 识别网关「HTTP 200 + 业务错误码」的响应。
//
// 同时识别顶层 error 字段：部分上游在 HTTP 200 下用 OpenAI 惯例的
// {"error":...} 错误帧或错误体拒绝请求，只认顶层 code 会把它当正常响应放行。
// code 优先；code 缺失或为成功码时再看 error 字段。
//
// [参数] raw 响应体。
// [返回] string 业务错误码，空串表示无业务错误；string 错误描述。
// 最近修改时间：2026-12-21 06:00:00；改动原因：补充顶层 error 字段识别。
func appErr(raw []byte) (string, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", ""
	}
	var probe struct {
		Code  json.RawMessage `json:"code"`
		Desc  string          `json:"desc"`
		Msg   string          `json:"message"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return "", ""
	}
	if len(probe.Code) > 0 {
		code := strings.Trim(string(probe.Code), `"`)
		switch code {
		case "", "0", "000000", "200", "null":
		default:
			desc := probe.Desc
			if desc == "" {
				desc = probe.Msg
			}
			return code, desc
		}
	}
	if len(probe.Error) > 0 {
		if code, desc := errorFieldErr(probe.Error); code != "" {
			return code, desc
		}
	}
	return "", ""
}

// errorFieldErr 解析顶层 error 字段（字符串或 {code,type,message} 对象）。
//
// [参数] raw error 字段原始 JSON。
// [返回] string 业务错误码，空串表示不是错误；string 错误描述。
// 最近修改时间：2026-12-21 06:00:00；改动原因：新增顶层 error 字段解析。
func errorFieldErr(raw json.RawMessage) (string, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "false" {
		return "", ""
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil || strings.TrimSpace(text) == "" {
			return "", ""
		}
		return "upstream_error", text
	}
	if trimmed[0] != '{' {
		return "", ""
	}
	var obj struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return "", ""
	}
	code := strings.TrimSpace(obj.Code)
	if code == "" {
		code = strings.TrimSpace(obj.Type)
	}
	if code == "" {
		code = "upstream_error"
	}
	desc := strings.TrimSpace(obj.Message)
	if desc == "" && code == "upstream_error" && strings.TrimSpace(obj.Type) == "" {
		return "", ""
	}
	return code, desc
}

// isAuthCode 判定业务码是否表示「会话已失效」。
//
// [参数] code 业务错误码。
// [返回] bool 是否属于鉴权失效码。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 鉴权错误码判定。
func isAuthCode(code string) bool {
	switch code {
	case "100001", "100002", "100003", "401":
		return true
	}
	return false
}

// numField 读取网关可能以数字或字符串形式给出的正数。
//
// [参数] v 原始字段值。
// [返回] int64 正数值；无法解析或非正时为 0。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增模型字段容错解析。
func numField(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n > 0 && n < 1e15 {
			return int64(n)
		}
	case json.Number:
		if f, err := n.Float64(); err == nil && f > 0 && f < 1e15 {
			return int64(f)
		}
	case string:
		var f float64
		if _, err := fmt.Sscan(strings.TrimSpace(n), &f); err == nil && f > 0 && f < 1e15 {
			return int64(f)
		}
	}
	return 0
}

// boolField 读取网关可能以布尔或字符串形式给出的布尔值。
//
// [参数] v 原始字段值。
// [返回] bool 布尔结果。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增模型字段容错解析。
func boolField(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		t := strings.TrimSpace(b)
		return strings.EqualFold(t, "true") || t == "1"
	case float64:
		return b != 0
	}
	return false
}

// strField 读取网关的字符串字段。
//
// [参数] v 原始字段值。
// [返回] string 去掉首尾空白的字符串。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增模型字段容错解析。
func strField(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	}
	return ""
}

// hasModality 判断输入模态列表里是否包含目标模态。
//
// [参数] v 模态列表原始值；want 目标模态。
// [返回] bool 是否包含。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增模型视觉能力判定。
func hasModality(v any, want string) bool {
	list, _ := v.([]any)
	for _, x := range list {
		if s, ok := x.(string); ok && strings.EqualFold(strings.TrimSpace(s), want) {
			return true
		}
	}
	return false
}

// parseGatewayModels 解析网关模型清单。
//
// 容忍三种形态：{"data":[...]}、裸数组、以及 data 下再套一层 list/items。
// 单条记录解析失败只跳过该条，不整体失败。
//
// [参数] raw 响应体。
// [返回] []gatewayModel 模型清单；int 跳过条数；error 解析失败原因。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型清单解析。
func parseGatewayModels(raw []byte) ([]gatewayModel, int, error) {
	var rows []json.RawMessage
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, 0, fmt.Errorf("models: bad json array: %v", err)
		}
	} else {
		var payload struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &payload); err != nil {
			return nil, 0, fmt.Errorf("models: bad json: %v", err)
		}
		d := bytes.TrimSpace(payload.Data)
		if len(d) > 0 && d[0] == '{' {
			var inner map[string]json.RawMessage
			if json.Unmarshal(d, &inner) == nil {
				for _, k := range []string{"data", "list", "models", "items"} {
					if v := bytes.TrimSpace(inner[k]); len(v) > 0 && v[0] == '[' {
						d = v
						break
					}
				}
			}
		}
		if len(d) == 0 || d[0] != '[' {
			return nil, 0, fmt.Errorf("models: no data array")
		}
		if err := json.Unmarshal(d, &rows); err != nil {
			return nil, 0, fmt.Errorf("models: bad data array: %v", err)
		}
	}
	out := make([]gatewayModel, 0, len(rows))
	skipped := 0
	for _, r := range rows {
		var row map[string]any
		if err := json.Unmarshal(r, &row); err != nil || row == nil {
			skipped++
			continue
		}
		m := gatewayModel{ID: strField(row["id"]), Type: strField(row["type"])}
		if m.ID == "" {
			skipped++
			continue
		}
		// 首版只做文本对话：非 chat 家族与非 chat 类型一律不公布。
		if m.Type != "" && !strings.EqualFold(m.Type, "chat") {
			continue
		}
		if m.ID == "auto" {
			skipped++
			continue
		}
		m.Name = strField(row["name"])
		if m.Name == "" {
			m.Name = m.ID
		}
		for _, k := range []string{"context_length", "context_window", "max_input_tokens"} {
			if m.ContextLength = numField(row[k]); m.ContextLength > 0 {
				break
			}
		}
		for _, k := range []string{"max_output_tokens", "max_completion_tokens"} {
			if m.MaxOutput = numField(row[k]); m.MaxOutput > 0 {
				break
			}
		}
		if list, ok := row["reasoning_efforts"].([]any); ok {
			for _, e := range list {
				if s, isStr := e.(string); isStr && strings.TrimSpace(s) != "" {
					m.ReasoningEfforts = append(m.ReasoningEfforts, s)
				}
			}
		}
		caps, _ := row["capabilities"].(map[string]any)
		m.Capabilities.Vision = boolField(caps["vision"]) || hasModality(caps["input_modalities"], "image")
		m.Capabilities.FunctionCalling = true
		if v, ok := caps["function_calling"]; ok && !boolField(v) {
			m.Capabilities.FunctionCalling = false
		}
		out = append(out, m)
	}
	return out, skipped, nil
}

// mergeGatewayModels 合并多份模型清单，按 id 去重并稳定排序。
//
// [参数] catalogs 多份模型清单。
// [返回] []gatewayModel 去重排序后的清单。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型清单合并。
func mergeGatewayModels(catalogs ...[]gatewayModel) []gatewayModel {
	byID := map[string]gatewayModel{}
	for _, list := range catalogs {
		for _, m := range list {
			if _, exists := byID[m.ID]; !exists {
				byID[m.ID] = m
			}
		}
	}
	out := make([]gatewayModel, 0, len(byID))
	for _, m := range byID {
		out = append(out, m)
	}
	sortModels(out)
	return out
}

// sortModels 按 id 升序排序模型清单。
//
// [参数] list 待排序清单。
// [返回] 无。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 模型稳定排序。
func sortModels(list []gatewayModel) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].ID < list[j-1].ID; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// traceparent 生成一个 W3C 追踪头值。
//
// [参数] 无。
// [返回] string 形如 00-<32hex>-<16hex>-01 的追踪头。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 网关追踪头。
func traceparent() string {
	return "00-" + randomHex(16) + "-" + randomHex(8) + "-01"
}

// randomHex 生成 n 字节的十六进制字符串。
//
// [参数] n 字节数。
// [返回] string 2n 个十六进制字符。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 网关追踪头。
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	const digits = "0123456789abcdef"
	out := make([]byte, 0, n*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0x0f])
	}
	return string(out)
}

// truncate 截断过长文本用于日志与错误文案。
//
// [参数] s 原文；n 最大字符数。
// [返回] string 截断后的文本。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 日志截断工具。
func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// httpClient 构造带超时的 HTTP 客户端。
//
// [参数] timeout 总超时，0 表示不设总超时。
// [返回] *http.Client 客户端。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 上游客户端。
func httpClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: time.Duration(currentConfig().responseHeaderTimeoutSeconds()) * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

// contextWithRequestTimeout 返回带请求超时的上下文。
//
// [参数] parent 父上下文。
// [返回] context.Context 带超时的上下文；context.CancelFunc 取消函数。
// 最近修改时间：2026-12-20 22:10:00；改动原因：新增 Loomy 请求超时封装。
func contextWithRequestTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, time.Duration(currentConfig().requestTimeoutSeconds())*time.Second)
}
