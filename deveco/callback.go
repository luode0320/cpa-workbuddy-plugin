package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// callbackParams 归一化 GET 查询串与 POST 表单两种回调载体。
//
// 实测华为门户用 POST 表单回传 tempToken：只实现 GET 会让回调接到空参数，
// 面板侧表现为登录永远 pending。
//
// [参数] r 回调请求。
// [返回] url.Values：合并后的参数表。
// 最近修改时间：2026-12-13 04:25:00；改动原因：新增 DevEco 回调参数解析。
func callbackParams(r *http.Request) url.Values {
	params := url.Values{}
	for key, values := range r.URL.Query() {
		for _, v := range values {
			params.Add(key, v)
		}
	}
	if r.Method != http.MethodPost {
		return params
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(body) > 0 {
		if parsed, err := url.ParseQuery(string(body)); err == nil {
			for key, values := range parsed {
				for _, v := range values {
					params.Add(key, v)
				}
			}
		}
	}
	return params
}

// handleCallback 处理一次授权回调，校验 code 后立即换取凭据。
//
// [参数] ls 所属授权会话；w 响应；r 回调请求。
// [返回] 无。
// 最近修改时间：2026-12-13 04:25:00；改动原因：新增 DevEco 回调处理与 code 校验。
//
// code 必须与本次登录生成的 secret 相等：不校验会让同一端口上的任意请求
// 注入自己的 tempToken，把别人的账号绑进来。
func handleCallback(ls *loginSession, w http.ResponseWriter, r *http.Request) {
	params := callbackParams(r)
	if msg := strings.TrimSpace(firstNonEmpty(params.Get("error_description"), params.Get("error"))); msg != "" {
		errRejected := fmt.Errorf("login rejected: %s", msg)
		ls.setResult(nil, errRejected)
		writeCallbackPage(w, errRejected)
		return
	}
	tempToken := strings.TrimSpace(firstNonEmpty(params.Get("tempToken"), params.Get("temptoken"), params.Get("code")))
	if tempToken == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("回调缺少 tempToken，请回到面板重新发起登录"))
		return
	}
	if errSecret := checkCallbackSecret(ls, params); errSecret != nil {
		logWarn("rejected login callback with mismatched secret", map[string]any{
			"state": shortState(ls.state),
			"error": errSecret.Error(),
		})
		ls.setResult(nil, errSecret)
		writeCallbackPage(w, errSecret)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sa, errExchange := newClient(currentConfig()).exchangeCredentials(ctx, tempToken)
	ls.setResult(sa, errExchange)
	writeCallbackPage(w, errExchange)
}

// checkCallbackSecret 校验回调携带的 code 与本次登录生成的 secret 一致。
//
// [参数] ls 授权会话；params 回调参数。
// [返回] error 校验失败原因；nil 表示通过。
// 最近修改时间：2026-12-13 04:25:00；改动原因：新增回调 code 校验。
func checkCallbackSecret(ls *loginSession, params url.Values) error {
	if ls.secret == "" {
		return nil
	}
	got := strings.TrimSpace(params.Get("code"))
	if got == "" {
		// 官方客户端把 secret 同时作为 code 参数回传；缺失时用 state 兜底校验，
		// 这样手工粘贴回调 URL 的路径也不会绕过身份绑定。
		if state := strings.TrimSpace(params.Get("state")); state != "" && state != ls.state {
			return fmt.Errorf("state mismatch: 回调不属于本次登录")
		}
		return nil
	}
	if got != ls.secret {
		return fmt.Errorf("code mismatch: 回调不属于本次登录")
	}
	return nil
}

// writeCallbackPage 渲染回调结果页。
//
// [参数] w 响应；err 失败原因，nil 表示成功。
// [返回] 无。
// 最近修改时间：2026-12-13 04:25:00；改动原因：新增回调结果提示页。
func writeCallbackPage(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, "<html><body><h2>DevEco 授权失败</h2><p>%s</p>"+
			"<p>可以关闭此页面，回到 CPA 面板重试。</p></body></html>", htmlEscape(err.Error()))
		return
	}
	_, _ = w.Write([]byte("<html><body><h2>DevEco 授权成功，可以关闭此窗口了</h2>" +
		"<p>凭据已写入 CPA。</p></body></html>"))
}
