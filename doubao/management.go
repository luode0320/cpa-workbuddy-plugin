package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

var (
	managementBasePathMu sync.RWMutex
	managementBasePath   = "/v0/management"
)

// setManagementBasePath 记录宿主下发的管理路由前缀。
// [参数] base: 宿主管理 API 基础路径。
// [返回] 无。
// 最近修改时间：2026-10-17；改动原因：新增，管理前缀热更新入口。
func setManagementBasePath(base string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return
	}
	managementBasePathMu.Lock()
	defer managementBasePathMu.Unlock()
	managementBasePath = base
}

// getManagementBasePath 读取当前管理路由前缀。
// [参数] 无。
// [返回] 管理基础路径。
// 最近修改时间：2026-10-17；改动原因：新增，前缀读取入口。
func getManagementBasePath() string {
	managementBasePathMu.RLock()
	defer managementBasePathMu.RUnlock()
	return managementBasePath
}

type managementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

type resourceRoute struct {
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

// managementRegistration 声明插件对宿主暴露的管理路由与资源页。
// [参数] 无。
// [返回] 路由与资源注册结构。
// 最近修改时间：2026-11-14；改动原因：新增授权回调页资源注册。
func managementRegistration() managementRegistrationResponse {
	base := "/plugins/" + providerName
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodGet, Path: base + "/accounts", Description: "列出豆包账号。"},
			{Method: http.MethodGet, Path: base + "/status", Description: "列出豆包账号状态。"},
			{Method: http.MethodPost, Path: base + "/import", Description: "导入浏览器登录态（body: {cookie, label?} 或 {raw} / {json}）。"},
			{Method: http.MethodGet, Path: base + "/export", Description: "导出全部账号为单个 JSON 汇总文件。"},
			{Method: http.MethodGet, Path: base + "/export/zip", Description: "导出全部账号为 zip（每账号一个 JSON 文件）。"},
			{Method: http.MethodPost, Path: base + "/delete", Description: "删除一个豆包账号。"},
			{Method: http.MethodPost, Path: base + "/enable", Description: "启用一个豆包账号。"},
			{Method: http.MethodPost, Path: base + "/disable", Description: "禁用一个豆包账号。"},
			{Method: http.MethodGet, Path: base + "/models", Description: "列出账号可测试的模型（query: auth_index）。"},
			{Method: http.MethodGet, Path: base + "/credits", Description: "查询账号订阅额度与重置时间（query: auth_index 可选，缺省查全部）。"},
			{Method: http.MethodPost, Path: base + "/test-active", Description: "对单个账号发起一次真实推理测试（body: {auth_index, model?}）。"},
		},
		Resources: []resourceRoute{
			{Path: "/panel", Menu: "Doubao", Description: "豆包 Provider 管理面板：登录态导入、账号管理、状态诊断。"},
			{Path: "/login", Description: "登录引导页：安装一次授权书签，之后在豆包页面点一下书签即可完成授权。"},
			{Path: callbackPath, Description: "授权回调页：接收书签回传的令牌并兑换登录态（免管理密钥）。"},
			{Path: "/login/import", Description: "授权失败时的手工兜底入口：提交浏览器 Cookie（免管理密钥，state 短时凭证）。"},
		},
	}
}

// normalizeMgmtSubPath 归一化管理子路径，兼容宿主三种前缀形态。
// [参数] rawPath: 宿主传入的原始路径。
// [返回] 归一化子路径与从路径解析出的查询参数。
// 最近修改时间：2026-10-17；改动原因：新增，兼容 resource 前缀与 management 前缀两种形态。
func normalizeMgmtSubPath(rawPath string) (string, url.Values) {
	u, err := url.Parse(rawPath)
	path := rawPath
	var query url.Values
	if err == nil {
		path = u.Path
		query = u.Query()
	}
	path = strings.TrimRight(path, "/")

	// 兼容 /v0/resource/plugins/doubao-provider/...
	resPrefix := "/v0/resource/plugins/" + providerName
	if strings.HasPrefix(path, resPrefix) {
		sub := strings.TrimPrefix(path, resPrefix)
		if sub == "" {
			return "/panel", query
		}
		return sub, query
	}

	// 兼容 /v0/management/plugins/doubao-provider/... 与 /plugins/doubao-provider/...
	fullPrefix := getManagementBasePath() + "/plugins/" + providerName
	shortPrefix := "/plugins/" + providerName
	switch {
	case strings.HasPrefix(path, fullPrefix):
		path = strings.TrimPrefix(path, fullPrefix)
	case strings.HasPrefix(path, shortPrefix):
		path = strings.TrimPrefix(path, shortPrefix)
	}
	if path == "" {
		path = "/"
	}
	return path, query
}

// handleManagement 分发插件管理路由。
// [参数] raw: 宿主 management.handle 载荷。
// [返回] 管理响应信封与错误。
// 最近修改时间：2026-11-14；改动原因：新增授权回调分发与公网来源记录。
func handleManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}

	subPath, urlQuery := normalizeMgmtSubPath(req.Path)
	method := strings.ToUpper(req.Method)

	// 插件跑在容器里看不到用户实际访问的域名，只能从请求头把公网来源记下来，
	// 供 handleStartLogin 拼绝对回调地址、供桥接页生成可用的书签。
	rememberPublicOrigin(req.Headers)

	if method == http.MethodGet && (subPath == "/" || subPath == "/panel") {
		return handlePanelPage(), nil
	}

	if method == http.MethodGet && subPath == "/login" {
		state := ""
		if vals := req.Query["state"]; len(vals) > 0 {
			state = strings.TrimSpace(vals[0])
		}
		if state == "" && urlQuery != nil {
			state = strings.TrimSpace(urlQuery.Get("state"))
		}
		return okEnvelope(handleLoginBridge(state, req.Path))
	}

	// 授权脚本的回调入口：与 /login 分开。浏览器带 fragment 打开本路径时服务端
	// 看不到令牌，由页面脚本再发一次同源请求，经自定义请求头回传。
	if method == http.MethodGet && subPath == callbackPath {
		return okEnvelope(handleLoginCallback(req))
	}

	// 桥接页的提交入口：宿主把 resource 请求强制改写为 GET 且不转发请求体，
	// 因此这里必须用 GET 分支；Cookie 由桥接页放进自定义请求头。
	if method == http.MethodGet && subPath == "/login/import" {
		return okEnvelope(handleLoginBridgeImport(req))
	}

	switch {
	case method == http.MethodGet && (subPath == "/accounts" || subPath == "/status"):
		return handleListAccounts()

	case method == http.MethodPost && subPath == "/import":
		return handleImportCredentials(req.Body)
	case method == http.MethodGet && subPath == "/export":
		return handleExportAccounts()

	case method == http.MethodGet && subPath == "/export/zip":
		return handleExportAccountsZip()

	case method == http.MethodPost && subPath == "/delete":
		return handleDeleteAccount(req.Body)

	case method == http.MethodPost && subPath == "/enable":
		return handleSetAccountStatus(req.Body, false)

	case method == http.MethodPost && subPath == "/disable":
		return handleSetAccountStatus(req.Body, true)

	case method == http.MethodGet && subPath == "/models":
		return makeJSONResponse(handleModelsQuery(req))

	case method == http.MethodGet && subPath == "/credits":
		return makeJSONResponse(handleQuotaQuery(req))

	case method == http.MethodPost && subPath == "/test-active":
		return makeJSONResponse(handleTestActive(req))

	default:
		return makeHTTPResponse(http.StatusNotFound, []byte(`{"error":"not_found"}`))
	}
}

// makeHTTPResponse 包装管理 API 的 JSON 响应信封。
// [参数] status: HTTP 状态码；body: 响应体字节。
// [返回] 管理响应信封与错误。
// 最近修改时间：2026-10-17；改动原因：新增，统一管理响应构造。
func makeHTTPResponse(status int, body []byte) ([]byte, error) {
	resp := pluginapi.ManagementResponse{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type": []string{"application/json; charset=utf-8"},
		},
		Body: body,
	}
	return okEnvelope(resp)
}

// makeJSONResponse 把 map 结果编码成 200 管理响应。
//
// 测试类接口统一用「200 + error 字段」表达失败：面板的 api() 只在 401/403 上
// 走密钥重填分支，业务失败必须靠响应体区分，否则会被误判成密钥失效。
// [参数] payload: 结果对象。
// [返回] 管理响应信封与错误。
// 最近修改时间：2026-10-17；改动原因：新增，map 结果统一编码。
func makeJSONResponse(payload map[string]any) ([]byte, error) {
	body, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return makeHTTPResponse(http.StatusInternalServerError, []byte(`{"error":"结果编码失败"}`))
	}
	return makeHTTPResponse(http.StatusOK, body)
}

// accountSummary 是面板账号列表项。
type accountSummary struct {
	AuthID     string `json:"auth_id"`
	AuthIndex  string `json:"auth_index"`
	Label      string `json:"label"`
	ScreenName string `json:"screen_name,omitempty"`
	Mobile     string `json:"mobile,omitempty"`
	SecUserID  string `json:"sec_user_id,omitempty"`
	Disabled   bool   `json:"disabled"`
	// AuthState 是登录态状态：ok（有效）/ expired（待重新授权）。
	// 判定依据是账号文件中会话主 Cookie 是否仍在有效期内（见 cookiejar.go）。
	AuthState string `json:"auth_state"`
	// SignState 是请求签名状态：ok（已采集 msToken）/ missing（待重新授权补齐）。
	// msToken 只能从用户浏览器页面采集，导入前就存在的老账号会缺失，
	// 缺失时 /chat/completion 会被上游按未签名拒绝（见 sign.go）。
	SignState string `json:"sign_state"`
	// LastRenewAt 是会话最近一次成功换发的时间；空表示还没续期过。
	LastRenewAt string `json:"last_renew_at,omitempty"`
	// RenewDueAt 是下一次续期应发生的时间（LastRenewAt + 续期间隔）。
	//
	// 只用于面板观测「续期是否真的在跑」：用户无法从上游看到会话到期时刻，
	// 唯一可验证的信号就是 LastRenewAt 是否在动，因此必须把「下次该动的时间」
	// 一起显示出来，否则看不出是没到期还是续期循环停了。
	RenewDueAt string `json:"renew_due_at,omitempty"`
	// RenewAgeSeconds 是距今距上次成功续期的秒数；-1 表示从未续期。
	RenewAgeSeconds int64 `json:"renew_age_seconds"`
	// RiskCooldownSeconds 是该账号的凭证级风控剩余冷却秒数；0 表示未被风控冷却。
	//
	// 上游风控是账号维度的：某个账号被人机验证拦下时，池内其它账号完全正常。
	// 面板把这个剩余时长显示出来，用户才能分清「账号坏了」与「账号正被上游拦着」。
	RiskCooldownSeconds int64 `json:"risk_cooldown_seconds"`
	// CooldownSeconds 是该账号的失败冷却剩余秒数；0 表示未冷却。
	//
	// 与 RiskCooldownSeconds 分开：风控是上游拦下的凭证级冷却，失败冷却是插件
	// 自己按上游失败判据施加的运行期路由优化（到期自动恢复）。
	CooldownSeconds int64 `json:"cooldown_seconds"`
	// CooldownScope 是失败冷却维度：account（账号级）/ model（账号×模型级）；空表示未冷却。
	CooldownScope string `json:"cooldown_scope,omitempty"`
	// CooldownModel 是模型级冷却涉及的模型；账号级冷却时为空。
	CooldownModel string `json:"cooldown_model,omitempty"`
	// RiskReason 是风控原因标签：verification（人机验证）/ rate_limit（请求过频）。
	RiskReason string `json:"risk_reason,omitempty"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// handleListAccounts 返回全部豆包账号摘要。
// [参数] 无。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：改为读取真实账号列表（合并宿主与本地目录）。
func handleListAccounts() ([]byte, error) {
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return makeHTTPResponse(http.StatusInternalServerError, []byte(fmt.Sprintf(`{"error":%q}`, errList.Error())))
	}

	list := make([]accountSummary, 0, len(accounts))
	for _, acc := range accounts {
		list = append(list, accountSummary{
			AuthID:              acc.AuthID,
			AuthIndex:           acc.AuthID,
			Label:               acc.Label,
			ScreenName:          acc.ScreenName,
			Mobile:              acc.Mobile,
			SecUserID:           maskIdentifier(acc.SecUserID),
			Disabled:            acc.Disabled,
			AuthState:           authStateOf(acc),
			SignState:           signStateOf(acc),
			CreatedAt:           acc.CreatedAt,
			UpdatedAt:           acc.UpdatedAt,
			LastRenewAt:         acc.LastRenewAt,
			RenewDueAt:          renewDueAtOf(acc.LastRenewAt),
			RenewAgeSeconds:     renewAgeSecondsOf(acc.LastRenewAt),
			RiskCooldownSeconds: riskCooldownSecondsOf(acc.AuthID),
			RiskReason:          riskReasonOf(acc.AuthID),
			CooldownSeconds:     cooldownSecondsOf(acc.AuthID),
			CooldownScope:       cooldownScopeOf(acc.AuthID),
			CooldownModel:       cooldownModelOf(acc.AuthID),
		})
	}
	// renew_interval_seconds 一并下发：面板据此判断「上次续期」是否已超期。
	body, _ := json.Marshal(map[string]any{
		"accounts":               list,
		"count":                  len(list),
		"renew_interval_seconds": currentConfig().RenewIntervalSeconds,
	})
	return makeHTTPResponse(http.StatusOK, body)
}

// signStateOf 判定账号是否已采集到请求签名所需的 msToken。
// [参数] sa: 账号结构。
// [返回] "ok"（已采集）或 "missing"（待重新授权补齐）。
// 最近修改时间：2026-11-15 01:30:00；改动原因：新增，签名缺失状态上报。
func signStateOf(sa *StoredAuth) string {
	if strings.TrimSpace(sa.MsToken) != "" {
		return "ok"
	}
	return "missing"
}

// authStateOf 判定账号的登录态状态。
//
// 上游明确判定会话失效（AuthInvalid）时直接返回 expired，让面板提示重新授权；
// 否则依据本地会话主 Cookie 快照判断（无快照时回退用 CookieHeader）。
// [参数] sa: 账号结构。
// [返回] "ok" 或 "expired"。
// 最近修改时间：2026-11-27；改动原因：续期判失效后面板如实反映需重新授权。
func authStateOf(sa *StoredAuth) string {
	if sa.AuthInvalid {
		return "expired"
	}
	jar := newDurableJar()
	if len(sa.Cookies) > 0 {
		jar.restore(sa.Cookies)
	} else {
		jar.seedFromHeader(sa.CookieHeader, doubaoSiteHost+"/")
	}
	if jar.hasLiveSession() {
		return "ok"
	}
	return "expired"
}

// handleImportCredentials 处理登录态导入请求。
//
// 请求体：{cookie, label?}、{raw} 或 {json:{cookie_header:...}} 三种形态。
// cookie 是用户在浏览器中复制的完整 Cookie header；后两种由面板的批量导入与
// 「导出凭证」文件回灌产生，统一交给 importCredentialFromJSON 下钻定位。
//
// 处理链路：载荷定位凭据节点 → 解析 → 字段齐备性校验 → 判据端点确认登录态 →
// 保真合并落盘。落盘走 saveImportedCredentials：它读线上原始 JSON map 做
// map 级合并，因此导出文件里的设备指纹与 ms_token 会被原样保留，宿主写入的
// 未知字段也不会被削掉——这正是旧实现「导出后再导入把账号降级」的修复点。
// [参数] body: 请求体字节。
// [返回] 管理响应。
// 最近修改时间：2026-12-14 01:20:00；改动原因：导入改为保真合并落盘，不再丢失指纹与签名令牌。
func handleImportCredentials(body []byte) ([]byte, error) {
	// 请求体兼容三种形态：{cookie,label}、{raw}、{json:{cookie_header:...}}。
	// 后两种来自面板的批量导入与导出文件回灌，解析交给 importCredentialFromJSON。
	imported := importCredentialFromBody(body)
	cookie, label := extractImportPayload(body)
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"cookie 不能为空"}`))
	}
	// 凭据节点已定位时以节点里的 Cookie 为准：它与指纹、令牌同源，
	// 外层包装里的 Cookie 可能来自别的包装层。
	if imported != nil && strings.TrimSpace(imported.CookieHeader) != "" {
		cookie = strings.TrimSpace(imported.CookieHeader)
	}
	if imported != nil && strings.TrimSpace(imported.Label) != "" {
		label = imported.Label
	}

	timeout := time.Duration(currentConfig().TimeoutSeconds) * time.Second
	sa, errSave := saveImportedCredentials(cookie, strings.TrimSpace(label), imported, timeout)
	if errSave != nil {
		// 校验失败是预期路径（垃圾 Cookie / 缺字段 / 会话过期），返回 400 并给出可操作提示。
		msg, _ := json.Marshal(map[string]any{"error": errSave.Error()})
		return makeHTTPResponse(http.StatusBadRequest, msg)
	}

	// success / nickname / uid 三键与面板批量导入的判据对齐（面板同时接受 ok）。
	respBody, _ := json.Marshal(map[string]any{
		"ok":         true,
		"success":    true,
		"auth_id":    sa.AuthID,
		"auth_index": sa.AuthID,
		"label":      sa.Label,
		"nickname":   sa.ScreenName,
		"uid":        sa.SecUserID,
		"message":    "登录态导入成功",
	})
	return makeHTTPResponse(http.StatusOK, respBody)
}

// handleDeleteAccount 删除指定账号。
// [参数] body: 含 auth_id 的请求体。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，账号删除入口。
func handleDeleteAccount(body []byte) ([]byte, error) {
	authID := extractAuthID(body)
	if authID == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"auth_id 不能为空"}`))
	}
	if errDelete := deleteAuthFileDirect(authID); errDelete != nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(fmt.Sprintf(`{"error":%q}`, errDelete.Error())))
	}
	return makeHTTPResponse(http.StatusOK, []byte(`{"ok":true}`))
}

// handleSetAccountStatus 启用或禁用单个账号。
// [参数] body: 含 auth_id 的请求体；disabled: 目标状态。
// [返回] 管理响应。
// 最近修改时间：2026-10-17；改动原因：新增，账号启停入口。
func handleSetAccountStatus(body []byte, disabled bool) ([]byte, error) {
	authID := extractAuthID(body)
	if authID == "" {
		return makeHTTPResponse(http.StatusBadRequest, []byte(`{"error":"auth_id 不能为空"}`))
	}
	if errSet := setAccountDisabled(authID, disabled); errSet != nil {
		return makeHTTPResponse(http.StatusNotFound, []byte(fmt.Sprintf(`{"error":%q}`, errSet.Error())))
	}
	return makeHTTPResponse(http.StatusOK, []byte(`{"ok":true}`))
}

// extractAuthID 从请求体中提取 auth_id / auth_index / authID / id。
// [参数] body: 请求体字节。
// [返回] 账号标识；均缺失时返回空串。
// 最近修改时间：2026-10-17；改动原因：新增，账号标识提取。
func extractAuthID(body []byte) string {
	for _, key := range []string{"auth_id", "auth_index", "authID", "id"} {
		if v := strings.TrimSpace(gjson.GetBytes(body, key).String()); v != "" {
			return v
		}
	}
	return ""
}

// setAccountDisabled 修改指定账号的禁用状态并落盘。
// [参数] authID: 账号标识；disabled: 目标状态。
// [返回] 错误。
// 最近修改时间：2026-10-17；改动原因：新增，账号启停状态直写物理文件。
func setAccountDisabled(authID string, disabled bool) error {
	authID = strings.TrimSpace(authID)
	accounts, errList := listAllAuthFiles()
	if errList != nil {
		return errList
	}
	for _, acc := range accounts {
		if acc.AuthID != authID && acc.AuthID != strings.TrimSuffix(authID, ".json") {
			continue
		}
		acc.Disabled = disabled
		acc.UpdatedAt = time.Now().Format(time.RFC3339)
		path := acc.PhysicalPath
		if path == "" {
			path = getAccountsDir() + "/" + authID + ".json"
		}
		return writeAuthFileDirect(path, acc)
	}
	return fmt.Errorf("账号不存在：%s", authID)
}

// renewDueAtOf 计算下一次续期应发生的时间。
//
// 续期循环的周期来自配置 renew_interval_seconds；把「上次续期 + 周期」算出来，
// 面板才能区分「还没到点」与「循环已经停了」——这是用户唯一能观察续期是否
// 真的在跑的信号。周期口径与 renew_loop 的到期判定同源。
// [参数] lastRenewAt: 上次成功续期时间（RFC3339，可空）。
// [返回] 下次续期时间（RFC3339）；无上次续期时间时返回空串。
// 最近修改时间：2026-12-13 18:10:00；改动原因：周期口径收敛到 renewInterval，面板与调度不再各算一份。
func renewDueAtOf(lastRenewAt string) string {
	last, errParse := time.Parse(time.RFC3339, strings.TrimSpace(lastRenewAt))
	if errParse != nil {
		return ""
	}
	return last.Add(renewInterval()).Format(time.RFC3339)
}

// renewAgeSecondsOf 计算距上次成功续期的秒数。
// [参数] lastRenewAt: 上次成功续期时间（RFC3339，可空）。
// [返回] 秒数；从未续期或时间不可解析时返回 -1。
// 最近修改时间：2026-12-12 19:50:00；改动原因：新增，面板按数值展示更直观。
func renewAgeSecondsOf(lastRenewAt string) int64 {
	last, errParse := time.Parse(time.RFC3339, strings.TrimSpace(lastRenewAt))
	if errParse != nil {
		return -1
	}
	return int64(time.Since(last).Seconds())
}

// riskCooldownSecondsOf 返回账号的凭证级风控剩余冷却秒数。
//
// [参数] authID: 账号标识。
// [返回] 剩余秒数；未冷却时返回 0。
// 最近修改时间：2026-12-12 22:50:00；改动原因：新增，面板展示风控冷却剩余时长。
func riskCooldownSecondsOf(authID string) int64 {
	remaining := riskCooldownRemaining(authID)
	if remaining <= 0 {
		return 0
	}
	return int64(remaining.Seconds())
}

// riskReasonOf 返回账号的风控原因标签。
//
// [参数] authID: 账号标识。
// [返回] 原因标签；未冷却时返回空串。
// 最近修改时间：2026-12-12 22:50:00；改动原因：新增，面板展示风控原因。
func riskReasonOf(authID string) string {
	key := riskAccountKey(authID)
	riskMu.Lock()
	defer riskMu.Unlock()
	state, ok := riskStates[key]
	if !ok || !state.Until.After(time.Now()) {
		return ""
	}
	switch state.Kind {
	case riskKindVerification:
		return "verification"
	case riskKindRateLimit:
		return "rate_limit"
	}
	return ""
}
