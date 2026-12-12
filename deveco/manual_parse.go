package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// parseManualCallback 从用户粘贴内容中解析回调参数。
//
// [参数] raw 回调地址、query 串、表单体、temptoken XHR 的 JSON 响应或裸 tempToken。
// [返回] url.Values 参数表；error 解析失败原因。
// 最近修改时间：2026-12-13 08:40:00；改动原因：支持 temptoken XHR 的 JSON 响应。
func parseManualCallback(raw string) (url.Values, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("提交内容为空")
	}
	if strings.HasPrefix(raw, "{") {
		return parseManualJSON(raw)
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("回调地址无法解析: %w", err)
		}
		return parsed.Query(), nil
	}
	values, err := url.ParseQuery(strings.TrimPrefix(raw, "?"))
	if err != nil {
		return nil, fmt.Errorf("回调参数无法解析: %w", err)
	}
	if !strings.Contains(raw, "=") && len(values) == 1 {
		if _, hasEmpty := values[raw]; hasEmpty {
			return url.Values{"tempToken": []string{raw}}, nil
		}
	}
	return values, nil
}

// parseManualJSON 解析 temptoken 接口直接返回的 JSON。
//
// [参数] raw JSON 文本。
// [返回] url.Values 参数表；error 解析失败原因。
// 最近修改时间：2026-12-13 08:40:00；改动原因：新增 JSON 响应解析。
func parseManualJSON(raw string) (url.Values, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	values := url.Values{}
	for _, key := range []string{"tempToken", "temptoken", "siteId", "site"} {
		field, ok := body[key]
		if !ok {
			continue
		}
		var text string
		if err := json.Unmarshal(field, &text); err != nil {
			continue
		}
		values.Set(key, strings.TrimSpace(text))
	}
	return values, nil
}

// tempTokenFromValues 只从 tempToken 字段取值。
//
// [参数] values 回调参数表。
// [返回] string tempToken，未找到时为空。
// 最近修改时间：2026-12-13 08:15:00；改动原因：明确 code 不是 tempToken，禁止兜底。
//
// code 是本次登录的 clientSecret，绝不能当 tempToken 使用；
// 华为服务端拼上的 "&xxx" 后缀在换票时由 exchangeTempToken 处理。
func tempTokenFromValues(values url.Values) string {
	return strings.TrimSpace(firstNonEmpty(values.Get("tempToken"), values.Get("temptoken")))
}

// checkManualCallback 校验票据归属与区域。
//
// [参数] secret 本次会话的 code；values 回调参数。
// [返回] error 校验失败原因。
// 最近修改时间：2026-12-13 08:40:00；改动原因：收紧为 2 参数，保留 siteId 防御。
//
// 出现 siteId 时必须为 1；缺失时放行，因为 temptoken XHR 的 JSON 响应没有该字段，
// 且网关基址与换票 site=CN 已把流程锁定在 CN 区。code 出现时必须等于本次 secret。
func checkManualCallback(secret string, values url.Values) error {
	if tempTokenFromValues(values) == "" {
		return fmt.Errorf("未找到 tempToken，请在华为页面复制完整回调参数或 JSON 响应")
	}
	if site := strings.TrimSpace(values.Get("siteId")); site != "" && site != "1" {
		return fmt.Errorf("不支持的华为区域 siteId=%s，当前仅支持 CN", site)
	}
	if code := strings.TrimSpace(values.Get("code")); code != "" && code != secret {
		return fmt.Errorf("回调不属于本次登录，请重新发起授权")
	}
	return nil
}
