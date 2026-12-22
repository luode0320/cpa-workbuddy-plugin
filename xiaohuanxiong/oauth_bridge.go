// oauth_bridge.go 为宿主管理端「账号登录」OAuth 流程提供桥接引导页与回调文件消费。
//
// 官方授权页在 login_source=desktop 下默认只会把授权码交给客户端深链
// office-raccoon://auth/callback?code=...（浏览器地址栏不会出现可复制的回调地址）；
// 本插件改用官方支持的 desktop_callback=loopback 模式：授权页会把授权码回调到
// http://127.0.0.1:<端口>/auth/callback?code=...&state=...，浏览器地址栏保留完整地址。
// 用户复制该地址粘贴到桥接页后，插件落盘 .oauth-<provider>-<state>.oauth 回调文件，
// 宿主 PollLogin 的 metadata 不带授权码时由插件自取消费，避免一直 pending。
//
// 本文件补齐两件事：
//  1. 插件把宿主登录入口（auth.login.start）的 URL 指向桥接页
//     （资源前缀 /v0/resource/plugins/<id>/login/bridge，无需管理密钥），
//     引导页给出官方授权页链接与回调深链粘贴框；
//  2. 用户在桥接页粘贴回调深链后，页面用一次 GET 把 code 提交回桥接页；
//     桥接页把 code 写成宿主回调文件（.oauth-<provider>-<state>.oauth，
//     与宿主 PostOAuthCallback 落盘格式一致），随后 handleLoginPoll 在
//     轮询时消费该文件换取令牌，宿主轮询自动变为 ok 并落盘凭据。
//
// 同时 handleLoginPoll 也兼容直接粘贴到宿主「回调 URL」输入框的路径：
// 宿主 PostOAuthCallback 同样会把解析出的 code 落成回调文件，插件轮询时
// 一并消费，两条入口共用同一份消费逻辑。
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// loginBridgePath 是桥接页在宿主资源前缀下的子路径。
	loginBridgePath = "/login/bridge"
	// loginBridgeFullPath 是桥接页完整访问路径（宿主资源路由前缀 + 子路径）。
	loginBridgeFullPath = resourceBase + loginBridgePath
	// loginBridgePageTitle 是桥接页标题。
	loginBridgePageTitle = "shangtang 登录引导"
	// oauthCallbackFilePrefix 是宿主回调文件的文件名前缀（.oauth-<provider>-<state>.oauth）。
	oauthCallbackFilePrefix = ".oauth-"
	// oauthCallbackFileSuffix 是宿主回调文件的文件名后缀。
	oauthCallbackFileSuffix = ".oauth"
	// loginBridgePrompt 是引导页顶部提示文案。
	loginBridgePrompt = "请在打开的官方授权页完成登录并点击「确认授权」；页面会跳转到本机回环地址 http://127.0.0.1:<端口>/auth/callback?code=...&state=... 并提示「无法访问此网站」，这是正常现象（本机无需运行任何服务）。请复制浏览器地址栏里的完整地址（包含 code 参数）粘贴到下方输入框并点击「完成登录」。"
	// loginBridgeAuthLinkText 是打开官方授权页按钮文案。
	loginBridgeAuthLinkText = "打开 shangtang 授权页"
	// loginBridgePastePlaceholder 是回调地址输入框占位文案。
	loginBridgePastePlaceholder = "http://127.0.0.1:<端口>/auth/callback?code=...&state=..."
)

// errOAuthCallbackFileMissing 表示宿主回调文件不存在（尚未提交回调）。
var errOAuthCallbackFileMissing = errors.New("oauth callback file missing")

// oauthCallbackFilePayload 与宿主 oauthCallbackFilePayload 同构，用于读取回调文件。
type oauthCallbackFilePayload struct {
	// Code 是授权码。
	Code string `json:"code"`
	// State 是宿主登录会话 state。
	State string `json:"state"`
	// Error 是授权错误信息。
	Error string `json:"error"`
}

// oauthCallbackFilePath 返回指定 state 的宿主回调文件绝对路径。
// [参数] authDir：宿主 auth 目录；state：宿主登录会话 state。
// [返回] string：回调文件路径；目录或 state 为空时返回空串。
// 最近修改时间：2026-12-22；改动原因：新增宿主 OAuth 回调文件消费路径。
func oauthCallbackFilePath(authDir, state string) string {
	dir := strings.TrimSpace(authDir)
	state = strings.TrimSpace(state)
	if dir == "" || state == "" {
		return ""
	}
	return filepath.Join(dir, oauthCallbackFilePrefix+providerName+"-"+state+oauthCallbackFileSuffix)
}

// readOAuthCallbackFile 读取并消费宿主回调文件（读后立即删除，保证一次性）。
// [参数] authDir：宿主 auth 目录；state：宿主登录会话 state。
// [返回] oauthCallbackFilePayload：回调内容；error：文件不存在或解析失败时的错误。
// 最近修改时间：2026-12-22；改动原因：让宿主 OAuth 轮询能消费回调文件里的授权码。
func readOAuthCallbackFile(authDir, state string) (oauthCallbackFilePayload, error) {
	var payload oauthCallbackFilePayload
	path := oauthCallbackFilePath(authDir, state)
	if path == "" {
		return payload, errOAuthCallbackFileMissing
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return payload, errOAuthCallbackFileMissing
		}
		return payload, err
	}
	// 读完即删：回调文件一次性消费，避免重复兑换同一授权码。
	_ = os.Remove(path)
	if err := json.Unmarshal(raw, &payload); err != nil {
		return payload, err
	}
	if strings.TrimSpace(payload.State) != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(payload.State)), []byte(strings.TrimSpace(state))) != 1 {
		return payload, fmt.Errorf("oauth callback state mismatch")
	}
	return payload, nil
}

// writeOAuthCallbackFile 写出宿主格式的回调文件（桥接页提交授权码后调用）。
// [参数] authDir：宿主 auth 目录；state：宿主登录会话 state；code：授权码。
// [返回] error：目录不可用或写入失败时的错误。
// 最近修改时间：2026-12-22；改动原因：让桥接页提交的授权码通过宿主回调文件被轮询消费。
func writeOAuthCallbackFile(authDir, state, code string) error {
	path := oauthCallbackFilePath(authDir, state)
	if path == "" {
		return fmt.Errorf("auth dir or state is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	payload := oauthCallbackFilePayload{Code: strings.TrimSpace(code), State: strings.TrimSpace(state)}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// handleLoginBridge 渲染宿主 OAuth 登录桥接页并处理授权码提交。
// [参数] req：宿主资源请求，Query 可带 state、url（粘贴的回调地址）与 code。
// [返回] pluginapi.ManagementResponse：渲染后的 HTML 页面。
// 最近修改时间：2026-12-22；改动原因：新增无需管理密钥的登录引导页承接宿主 OAuth 流程。
func handleLoginBridge(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	q := req.Query
	state := strings.TrimSpace(q.Get("state"))
	pastedURL := strings.TrimSpace(q.Get("url"))
	code := strings.TrimSpace(q.Get("code"))
	if code == "" && pastedURL != "" {
		code = extractAuthorizationCode(pastedURL)
	}
	if state == "" {
		return loginBridgePage("", "", "", "缺少 state 参数：请从 CLIProxyAPI 管理页的「登录」入口重新发起。", false)
	}
	if _, ok := pendingLoginStore.get(state); !ok {
		return loginBridgePage(state, "", "", "授权会话不存在或已完成（5 分钟有效）。请回到管理页重新点击「登录」。", false)
	}
	if code != "" {
		authDir := currentAuthDir()
		if err := writeOAuthCallbackFile(authDir, state, code); err != nil {
			return loginBridgePage(state, authorizeURL(state), "", "提交授权码失败："+redactErrorMessage(err.Error()), false)
		}
		return loginBridgePage(state, authorizeURL(state), "", "", true)
	}
	if pastedURL != "" {
		return loginBridgePage(state, authorizeURL(state), pastedURL, "未能从粘贴的地址中解析出授权码：请确认复制的是登录后跳转的完整地址（需包含 code 参数）。", false)
	}
	return loginBridgePage(state, authorizeURL(state), "", "", false)
}

// loginBridgePage 渲染桥接页 HTML。
// [参数] state：宿主登录会话 state；authURL：官方授权页地址；pastedURL：上次粘贴的回调地址；detail：错误提示文案；submitted：是否已成功提交授权码。
// [返回] pluginapi.ManagementResponse：HTML 响应（200，no-store）。
// 最近修改时间：2026-12-22；改动原因：新增登录引导页渲染。
func loginBridgePage(state, authURL, pastedURL, detail string, submitted bool) pluginapi.ManagementResponse {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	b.WriteString("<title>" + loginBridgePageTitle + "</title>")
	b.WriteString("<style>")
	b.WriteString("body{font-family:-apple-system,'Segoe UI','Microsoft YaHei',sans-serif;background:#f5f6f8;color:#1f2328;margin:0;padding:40px 16px;display:flex;justify-content:center}")
	b.WriteString(".card{background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(0,0,0,.08);max-width:600px;width:100%;padding:32px}")
	b.WriteString("h1{font-size:20px;margin:0 0 12px}p{line-height:1.7;margin:8px 0;font-size:14px}")
	b.WriteString("ol{padding-left:20px}ol li{margin:6px 0;font-size:14px;line-height:1.6}")
	b.WriteString("textarea{width:100%;box-sizing:border-box;min-height:84px;border:1px solid #d0d7de;border-radius:8px;padding:10px;font-size:13px;font-family:monospace;margin-top:8px}")
	b.WriteString("button{margin-top:10px;background:#2563eb;color:#fff;border:none;border-radius:8px;padding:10px 22px;font-size:14px;cursor:pointer}")
	b.WriteString("button:hover{background:#1d4ed8}a{color:#2563eb}")
	b.WriteString(".ok{background:#f0fdf4;border:1px solid #86efac;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:14px;color:#166534}")
	b.WriteString(".err{background:#fef2f2;border:1px solid #fecaca;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:14px;color:#991b1b}")
	b.WriteString(".note{background:#fff7e6;border:1px solid #ffd591;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:13px;color:#874d00}")
	b.WriteString("</style></head><body><div class=\"card\">")
	b.WriteString("<h1>" + loginBridgePageTitle + "</h1>")
	if submitted {
		b.WriteString("<div class=\"ok\"><p>授权码已提交，正在完成登录。</p>")
		b.WriteString("<p>请回到 CLIProxyAPI 管理页，登录状态会自动变为「认证成功」，账号列表随后刷新即可看到新账号。</p></div>")
	} else {
		if detail != "" {
			b.WriteString("<div class=\"err\"><p>" + htmlEscape(detail) + "</p></div>")
		}
		b.WriteString("<p>" + htmlEscape(loginBridgePrompt) + "</p>")
		if authURL != "" {
			b.WriteString("<p><a href=\"" + htmlEscape(authURL) + "\" target=\"_blank\" rel=\"noopener noreferrer\"><button type=\"button\">" + loginBridgeAuthLinkText + "</button></a></p>")
		}
		b.WriteString("<p><label for=\"cb\"><strong>粘贴回调地址</strong>（登录后跳转的完整地址）：</label></p>")
		b.WriteString("<textarea id=\"cb\" placeholder=\"" + htmlEscape(loginBridgePastePlaceholder) + "\">" + htmlEscape(pastedURL) + "</textarea>")
		b.WriteString("<button type=\"button\" id=\"go\">完成登录</button>")
		b.WriteString("<div class=\"note\">此页面无需管理密钥，授权码只在本页使用一次。若提示会话过期，请回管理页重新发起。</div>")
		bridgeBase := loginBridgeFullPath + "?state=" + url.QueryEscape(state)
		b.WriteString("<script>(function(){")
		b.WriteString("var btn=document.getElementById('go'),ta=document.getElementById('cb');")
		b.WriteString("btn.addEventListener('click',function(){")
		b.WriteString(" var v=String(ta.value||'').trim();")
		b.WriteString(" if(!v){alert('请先粘贴回调地址');return;}")
		b.WriteString(" var u=document.createElement('a');u.href=" + jsQuote(bridgeBase) + ";")
		b.WriteString(" u.search=u.search+'&url='+encodeURIComponent(v);")
		b.WriteString(" location.href=u.href;")
		b.WriteString("});")
		b.WriteString("})();</script>")
	}
	b.WriteString("</div></body></html>")
	h := http.Header{}
	h.Set(headerContentType, "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: []byte(b.String())}
}

// htmlEscape 转义 HTML 属性与文本中的五个关键字符。
// [参数] s：原始字符串。
// [返回] string：转义后的字符串。
// 最近修改时间：2026-12-22；改动原因：桥接页渲染需要输出转义。
func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")
	return r.Replace(s)
}

// jsQuote 把字符串序列化为 JS 双引号字面量。
// [参数] s：原始字符串。
// [返回] string：带引号的 JSON 字符串。
// 最近修改时间：2026-12-22；改动原因：桥接页脚本注入 state 路径需要安全转义。
func jsQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
