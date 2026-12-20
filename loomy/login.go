package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// loginStateTTL 是一次登录桥接会话的有效期。
//
// 与宿主侧 OAuth session 的 30 分钟对齐但更短：桥接页只承载一次粘贴动作，
// 忘了关的标签页不该在半小时后还能把凭据塞进来。
const loginStateTTL = 15 * time.Minute

// loginSession 是一次桥接会话。
type loginSession struct {
	// startedAt 是会话创建时间，用于判定会话是否过期。
	startedAt time.Time
	// importedAuthID 是桥接页显式导入成功后登记的账号标识。
	//
	// 这是唯一的成功判据：不能靠「账号集合变化」或「UpdatedAt 变新」推断——
	// 插件在正常请求后会把滚动 Cookie 写回账号文件，那也会刷新 UpdatedAt，
	// 会让「用户还没粘贴」的会话被误判成登录完成。
	importedAuthID string
	// lastError 是最近一次授权尝试的失败原因。
	lastError string
}

var (
	loginSessionsMu sync.Mutex
	loginSessions   = make(map[string]*loginSession)
)

// randomUUID 生成 UUID v4 字符串。
//
// [参数] 无。
// [返回] string 标准 UUID v4 文本；随机源失败时返回全零 UUID。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 登录会话标识生成。
func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// loginBridgeURL 构造桥接页的相对 URL。
//
// 必须是相对路径：宿主 UI 从管理域 origin 用 window.open 打开它，相对路径
// 在本地与远程部署下都能解析到正确的服务地址（与 copilot / traework 同约定）。
//
// [参数] state 登录会话标识。
// [返回] string 桥接页相对 URL。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 登录桥接页地址。
func loginBridgeURL(state string) string {
	return "/v0/resource/plugins/" + providerName + "/login?state=" + url.QueryEscape(state)
}

// loginBridgeHTML 返回桥接页 HTML：用户粘贴 workspace cookie 后换票落盘。
//
// 页面不自动判定成功：只有显式提交并收到 success 响应后才显示成功，
// 与宿主轮询的 importedAuthID 判据一致。
//
// [参数] state 登录会话标识。
// [返回] string 桥接页 HTML。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 登录桥接页。
func loginBridgeHTML(state string) string {
	return "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
		"<title>Loomy 登录桥接</title></head><body>" +
		"<h1>Loomy 登录桥接</h1>" +
		"<p>请在浏览器登录 Loomy 后，复制 workspace cookie 粘贴到下方并提交。</p>" +
		"<form id=\"bridge\" data-state=\"" + html.EscapeString(state) + "\">" +
		"<textarea id=\"cookie\" rows=\"4\" cols=\"60\" placeholder=\"粘贴 cookie\"></textarea>" +
		"<button type=\"submit\">提交</button></form>" +
		"<p id=\"status\">等待提交</p>" +
		"<script>(function(){var f=document.getElementById('bridge');" +
		"var s=document.getElementById('status');" +
		"f.addEventListener('submit',function(e){e.preventDefault();" +
		"var v=document.getElementById('cookie').value.trim();" +
		"if(!v){s.textContent='请先粘贴 cookie';return;}" +
		"fetch('/v0/resource/plugins/" + providerName + "/login/submit?state='+encodeURIComponent(f.dataset.state)," +
		"{method:'GET',cache:'no-store',headers:{'" + loginBridgeCookieHeader + "':v}})" +
		".then(function(r){return r.json();})" +
		".then(function(j){s.textContent=j&&j.success?'导入成功':'导入失败：'+(j&&j.message||'未知错误');})" +
		".catch(function(err){s.textContent='提交失败：'+err;});});})();</script>" +
		"</body></html>"
}

// handleStartLogin 响应宿主 auth.login.start。
//
// 不做任何上游请求：直接登记会话并返回桥接页地址。宿主弹窗打开的就是本页，
// 用户在页内完成 cookie 粘贴后，宿主通过 auth.login.poll 拿到结果。
//
// [参数] raw 宿主登录起点请求载荷。
// [返回] []byte 登录起点响应信封；error 处理失败原因。
// 最近修改时间：2026-12-21 01:12:00；改动原因：登录起点元数据补 logo，对齐 doubao 惯例。
func handleStartLogin(raw []byte) ([]byte, error) {
	state := randomUUID()
	loginSessionsMu.Lock()
	pruneExpiredLoginSessionsLocked()
	loginSessions[state] = &loginSession{startedAt: time.Now()}
	loginSessionsMu.Unlock()

	bridgeURL := loginBridgeURL(state)
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       bridgeURL,
		State:     state,
		ExpiresAt: time.Now().Add(loginStateTTL).UTC(),
		Metadata: map[string]any{
			"logo":       pluginLogoURL,
			"bridge_url": bridgeURL,
			"prompt":     "在打开的引导页中粘贴 Loomy workspace cookie 完成登录。",
		},
	})
}

// handlePollLogin 响应宿主 auth.login.poll。
//
// 成功判据是桥接页显式登记了导入结果（见 markLoginImported）。不能用账号集合
// 变化或 UpdatedAt 推断：插件在正常请求后会把滚动 Cookie 写回账号文件，那同样
// 会刷新 UpdatedAt，会让「用户还没粘贴」的会话被误判成登录完成。
//
// [参数] raw 宿主登录轮询请求载荷。
// [返回] []byte 轮询结果信封；error 处理失败原因。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 登录轮询。
func handlePollLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("解析轮询请求失败：%w", err)
		}
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf("缺少登录会话标识")
	}

	loginSessionsMu.Lock()
	session, ok := loginSessions[state]
	if ok && time.Since(session.startedAt) > loginStateTTL {
		delete(loginSessions, state)
		ok = false
	}
	var importedAuthID, lastError string
	if ok {
		importedAuthID = session.importedAuthID
		lastError = session.lastError
	}
	loginSessionsMu.Unlock()

	if !ok {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: "登录会话不存在或已过期，请回到管理页重新发起",
		})
	}
	if importedAuthID == "" {
		pendingMessage := "等待在桥接页粘贴 cookie"
		if lastError != "" {
			pendingMessage = "上次尝试失败：" + lastError
		}
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: pendingMessage,
		})
	}

	// 结果只消费一次：成功后立即删除会话，避免同一 state 被重复领取。
	loginSessionsMu.Lock()
	delete(loginSessions, state)
	loginSessionsMu.Unlock()
	return okEnvelope(pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: "Loomy 登录态导入成功",
		Auth:    authDataForLogin(importedAuthID),
	})
}

// markLoginImported 记录桥接页已成功导入的账号，供宿主轮询领取。
//
// [参数] state 登录会话标识；authID 导入成功的账号标识。
// [返回] bool 会话不存在或已过期时返回 false。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 显式成功信号。
func markLoginImported(state, authID string) bool {
	state = strings.TrimSpace(state)
	authID = strings.TrimSpace(authID)
	if state == "" || authID == "" {
		return false
	}
	loginSessionsMu.Lock()
	defer loginSessionsMu.Unlock()
	session, ok := loginSessions[state]
	if !ok || time.Since(session.startedAt) > loginStateTTL {
		delete(loginSessions, state)
		return false
	}
	session.importedAuthID = authID
	session.lastError = ""
	return true
}

// markLoginFailed 记录一次授权失败的说明，供宿主轮询展示。
//
// [参数] state 登录会话标识；reason 失败原因。
// [返回] bool 会话不存在或已过期时返回 false。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 失败原因回传。
func markLoginFailed(state, reason string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	loginSessionsMu.Lock()
	defer loginSessionsMu.Unlock()
	session, ok := loginSessions[state]
	if !ok || time.Since(session.startedAt) > loginStateTTL {
		delete(loginSessions, state)
		return false
	}
	session.lastError = strings.TrimSpace(reason)
	return true
}

// validLoginState 判断会话是否存在且未过期。
//
// [参数] state 登录会话标识。
// [返回] bool 存在且未过期时返回 true。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 会话校验。
func validLoginState(state string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	loginSessionsMu.Lock()
	defer loginSessionsMu.Unlock()
	session, ok := loginSessions[state]
	if !ok {
		return false
	}
	if time.Since(session.startedAt) > loginStateTTL {
		delete(loginSessions, state)
		return false
	}
	return true
}

// pruneExpiredLoginSessionsLocked 清理过期会话，避免 map 无限增长。
//
// 调用方必须已持有 loginSessionsMu。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 会话回收。
func pruneExpiredLoginSessionsLocked() {
	for state, session := range loginSessions {
		if session == nil || time.Since(session.startedAt) > loginStateTTL {
			delete(loginSessions, state)
		}
	}
}

// authDataForLogin 把账号转成宿主可直接落盘的 AuthData。
//
// ID 必须与宿主文件扫描派生的 ID 同形（相对 auth 目录的文件名，含 .json），
// 否则同一个物理文件会被注册成两条账号记录。
//
// [参数] authID 账号标识（凭据文件名）。
// [返回] pluginapi.AuthData 宿主认证数据。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 登录结果转 AuthData。
func authDataForLogin(authID string) pluginapi.AuthData {
	fileName := strings.TrimSpace(authID)
	if !strings.HasSuffix(fileName, ".json") {
		fileName += ".json"
	}
	record := pool.find(fileName)
	storage := []byte("{}")
	label := "Loomy"
	if record != nil && record.Auth != nil {
		if raw, err := json.Marshal(record.Auth); err == nil {
			storage = raw
		}
		label = authLabel(record.Auth)
	}
	return pluginapi.AuthData{
		Provider:    providerName,
		ID:          fileName,
		FileName:    fileName,
		Label:       label,
		StorageJSON: storage,
		Metadata:    map[string]any{"type": providerName},
	}
}

// loginBridgeSubmitPath 是桥接页提交 cookie 的相对路径。
//
// 宿主把 resource 请求强制改写为 GET 且不转发请求体，因此桥接页用 GET 提交，
// cookie 放进自定义请求头而不是请求体（与 doubao 同约定）。
const loginBridgeSubmitPath = "/login/submit"

// loginBridgeCookieHeader 是桥接页回传 cookie 时使用的自定义请求头。
const loginBridgeCookieHeader = "X-Loomy-Cookie"

// handleLoginBridgePage 响应桥接页 GET 请求，返回粘贴 cookie 的页面。
//
// [参数] req 宿主透传的 resource 请求（state 在 query）。
// [返回] pluginapi.ManagementResponse HTML 回包。
// 最近修改时间：2026-12-21 03:10:00；改动原因：新增 Loomy 登录桥接页路由处理。
func handleLoginBridgePage(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	if !validLoginState(state) {
		return mgmtHTMLResponse([]byte("<h1>登录会话不存在或已过期</h1>"))
	}
	return mgmtHTMLResponse([]byte(loginBridgeHTML(state)))
}

// handleLoginBridgeSubmit 响应桥接页的 cookie 提交。
//
// 宿主把 resource 请求改写成 GET 且不转发请求体，state 与 cookie 分别从 query
// 与自定义请求头读取；换票成功后才登记成功，失败写入 lastError 供宿主轮询提示。
//
// [参数] req 宿主透传的 resource 请求。
// [返回] pluginapi.ManagementResponse JSON 回包。
// 最近修改时间：2026-12-21 03:10:00；改动原因：新增 Loomy 桥接页提交路由处理。
func handleLoginBridgeSubmit(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	cookie := strings.TrimSpace(req.Headers.Get(loginBridgeCookieHeader))
	if state == "" || cookie == "" {
		return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"success": false, "message": "缺少 state 或 cookie"})
	}
	body, err := json.Marshal(map[string]string{"state": state, "cookie": cookie})
	if err != nil {
		return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"success": false, "message": "提交内容编码失败"})
	}
	raw, err := handleLoginSubmit(body)
	if err != nil {
		return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
	}
	var envelope struct {
		OK     bool           `json:"ok"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return mgmtJSONResponse(http.StatusBadRequest, map[string]any{"success": false, "message": "提交结果解析失败"})
	}
	success, _ := envelope.Result["success"].(bool)
	status := http.StatusOK
	if !success {
		status = http.StatusBadRequest
	}
	return mgmtJSONResponse(status, envelope.Result)
}

// handleLoginSubmit 处理桥接页的 cookie 提交：换票、落盘并登记成功。
//
// [参数] body 提交的 JSON（state 与 cookie）。
// [返回] []byte 回包；error 处理失败原因。
// 最近修改时间：2026-12-20 21:50:00；改动原因：新增 Loomy 桥接页提交处理。
func handleLoginSubmit(body []byte) ([]byte, error) {
	var req struct {
		State  string `json:"state"`
		Cookie string `json:"cookie"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	if !validLoginState(req.State) {
		return okEnvelope(map[string]any{"success": false, "message": "登录会话不存在或已过期"})
	}
	auth, err := sessionExchange(currentConfig().accountBase(), req.Cookie, nil)
	if err != nil {
		markLoginFailed(req.State, err.Error())
		return okEnvelope(map[string]any{"success": false, "message": err.Error()})
	}
	raw, err := buildAuthFileJSON(auth, false)
	if err != nil {
		return nil, err
	}
	name := authFileName(auth.UserID)
	if err := hostAuthSaveJSON(name, raw); err != nil {
		return nil, err
	}
	_ = refreshPool()
	if !markLoginImported(req.State, name) {
		return okEnvelope(map[string]any{"success": false, "message": "登录会话已过期"})
	}
	return okEnvelope(map[string]any{"success": true, "auth_id": name})
}
