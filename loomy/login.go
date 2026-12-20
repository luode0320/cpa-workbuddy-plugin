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

// extractSessionFromExchange 在 Loomy 页面上下文内调用换票接口，返回 model-session。
//
// 书签脚本内联执行这段 JS：它只能在 loomy.xunfei.cn 页面里跑（同源带 Cookie），
// 因此把 fetch 目标写成相对路径 /api/workspace/auth/model-session。
// 返回的 session 直接作为插件凭据（上游 Authorization: Bearer <session>）。
const loomyBookmarkletScript = "(function(){fetch('/api/workspace/auth/model-session',{method:'POST',credentials:'same-origin',headers:{'Content-Type':'application/json'},body:'{}'}).then(function(r){return r.json()}).then(function(j){var d=j&&j.data||{};var s=d.session;if(!s){throw new Error('no session')}location.href='__CALLBACK__#session='+encodeURIComponent(s)+'&uid='+encodeURIComponent(d.userId||'')}).catch(function(e){alert('Loomy 授权失败: '+e)})})()"

// loginBridgeHTML 返回桥接页 HTML：书签一键授权 + cookie 粘贴兜底。
//
// 主通道是书签：Loomy 登录态是 HttpOnly Cookie，页面脚本读不到，但同源
// fetch 会自动带上它；书签在 loomy.xunfei.cn 页面里调用换票接口拿到
// model-session，跳回本插件回调页完成落盘（对齐豆包的「登录后点书签回调」）。
//
// 兜底通道保留 cookie 粘贴：书签被 CSP 拦截或用户手上已有 cookie 时可用。
//
// [参数] state 登录会话标识。
// [返回] string 桥接页 HTML。
// 最近修改时间：2026-12-21 00:10:00；改动原因：桥接页改为书签一键授权，保留粘贴兜底。
func loginBridgeHTML(state string) string {
	// 书签里的回调地址必须带上用户实际访问的 origin：书签在 loomy.xunfei.cn
	// 页面执行，相对路径会解析到 loomy 自己的域名而不是插件。占位符在页面
	// 加载时由 location.origin 替换（同豆包 __CPA_ORIGIN__ 做法，反代/端口自然生效）。
	// 书签永远不带 state：书签要能长期复用，不能把一次性会话标识烤进书签内容。
	// 带 state 的宿主弹窗靠 adoptPendingLoginSession 认领结果，不需要书签带会话。
	cbURL := cpaOriginPlaceholder + loomyLoginCallbackURL("")
	bm := "javascript:" + strings.ReplaceAll(loomyBookmarkletScript, "__CALLBACK__", cbURL)
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	b.WriteString("<title>Loomy 登录</title><style>")
	b.WriteString("body{font-family:-apple-system,'Segoe UI','Microsoft YaHei',sans-serif;background:#f5f6f8;color:#1f2328;margin:0;padding:40px 16px;display:flex;justify-content:center}")
	b.WriteString(".card{background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(0,0,0,.08);max-width:640px;width:100%;padding:32px}")
	b.WriteString("h1{font-size:20px;margin:0 0 12px}p,li{line-height:1.7;font-size:14px}")
	b.WriteString(".bm{display:inline-block;background:#2563eb;color:#fff;border-radius:8px;padding:10px 18px;text-decoration:none;font-size:14px;cursor:grab;margin:6px 0}")
	b.WriteString("textarea{width:100%;box-sizing:border-box;min-height:72px;border:1px solid #d0d7de;border-radius:8px;padding:10px;font-size:13px;font-family:monospace}")
	b.WriteString("button{margin-top:10px;background:#2563eb;color:#fff;border:none;border-radius:8px;padding:10px 22px;font-size:14px;cursor:pointer}")
	b.WriteString(".note{background:#fff7e6;border:1px solid #ffd591;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:13px;color:#874d00}")
	b.WriteString(".err{background:#fef2f2;border:1px solid #fecaca;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:14px;color:#991b1b}")
	b.WriteString("</style></head><body><div class=\"card\">")
	b.WriteString("<h1>Loomy 登录</h1>")
	b.WriteString("<p>Loomy 登录态是浏览器 HttpOnly Cookie，页面脚本读不到；下面这个书签会在 Loomy 页面内替你调一次换票接口，把 session 交给本插件。装一次即可长期复用。</p>")
	b.WriteString("<p><strong>① 安装授权书签</strong>（只做一次，把按钮拖到书签栏）：</p>")
	// href 不内联写死：脚本经 jsLiteral 注入后由页面脚本按 location.origin 改写，
	// 内联属性会被 HTML 转义打乱引号（与 doubao 书签同一做法）。
	b.WriteString("<a class=\"bm\" id=\"bmLink\" draggable=\"true\" href=\"#\">Loomy 一键授权</a>")
	b.WriteString("<p><strong>② 在 Loomy 页面登录</strong>（<a href=\"https://loomy.xunfei.cn/web/\" target=\"_blank\" rel=\"noopener\">打开 Loomy 网页</a>，手机号 + 验证码登录）。</p>")
	b.WriteString("<p><strong>③ 登录后点一下书签栏里的「Loomy 一键授权」</strong>，页面会自动跳回本插件并完成登录。</p>")
	if state == "" {
		b.WriteString("<p class=\"note\">这是面板独立入口：账号落盘后回到面板点「刷新账号」即可看到。新增账号或更换登录态时，重复上面三步即可。</p>")
	} else {
		// cookie 兜底提交必须带 state（handleLoginBridgeSubmit 用它登记宿主弹窗）；
		// 固定书签入口没有会话，不渲染这个表单，避免提交必 400。
		b.WriteString("<details><summary>方式二：手动粘贴 workspace cookie（书签被拦截时用）</summary>")
		b.WriteString("<form id=\"bridge\" data-state=\"" + html.EscapeString(state) + "\">")
		b.WriteString("<textarea id=\"cookie\" rows=\"4\" placeholder=\"粘贴 loomy_web_session=... 的 cookie\"></textarea>")
		b.WriteString("<button type=\"submit\">提交</button></form>")
		b.WriteString("<p id=\"status\">等待提交</p></details>")
	}
	b.WriteString("<div class=\"note\">书签只做一件事：在 Loomy 页面内调用换票接口取 model-session 并交给本插件。它不读取、也不上传你的 Cookie，内容不含任何密钥，可以长期保留。若提示会话过期，请回管理页重新发起登录。</div>")
	b.WriteString("<script>(function(){var BM=" + jsLiteral(bm) + ";var bmEl=document.getElementById('bmLink');")
	b.WriteString("if(bmEl){bmEl.setAttribute('href',BM.split('" + cpaOriginPlaceholder + "').join(location.origin));")
	b.WriteString("bmEl.addEventListener('click',function(e){e.preventDefault();alert('请把这个按钮拖到浏览器书签栏（不要直接点击），然后在 Loomy 页面点击该书签。')})}")
	b.WriteString("var f=document.getElementById('bridge');var s=document.getElementById('status');")
	b.WriteString("if(!f)return;f.addEventListener('submit',function(e){e.preventDefault();")
	b.WriteString("var v=document.getElementById('cookie').value.trim();if(!v){s.textContent='请先粘贴 cookie';return;}")
	b.WriteString("fetch('/v0/resource/plugins/" + providerName + "/login/submit?state='+encodeURIComponent(f.dataset.state),")
	b.WriteString("{method:'GET',cache:'no-store',headers:{'" + loginBridgeCookieHeader + "':v}})")
	b.WriteString(".then(function(r){return r.json();})")
	b.WriteString(".then(function(j){var ok=j&&(j.success||(j.result&&j.result.success));s.textContent=ok?'导入成功':'导入失败：'+(j&&(j.message||(j.result&&j.result.message))||'未知错误');})")
	b.WriteString(".catch(function(err){s.textContent='提交失败：'+err;});});})();</script>")
	b.WriteString("</div></body></html>")
	return b.String()
}

// loomyLoginCallbackURL 构造书签跳回的回调页地址（绝对路径，供不同 origin 跳转）。
//
// [参数] state 登录会话标识。
// [返回] string 回调页 URL（相对路径；书签里用 location.href 原生可达）。
// 最近修改时间：2026-12-21 00:10:00；改动原因：新增 Loomy 书签回调地址。
func loomyLoginCallbackURL(state string) string {
	base := "/v0/resource/plugins/" + providerName + loginCallbackPath
	if strings.TrimSpace(state) == "" {
		return base
	}
	return base + "?state=" + url.QueryEscape(state)
}


// loginCallbackPath 是书签回调页路径（resource 路由，免管理密钥）。
//
// 与登录桥接页分开：桥接页负责「装书签、给入口」，本路径负责「收 session」。
// 与豆包 /login/callback 同形，避免把接收逻辑挤进桥接页。
const loginCallbackPath = "/login/callback"

// loginCallbackSessionHeader 是书签回调页同源回传 session 的请求头。
//
// session 不走 query：resource 路由的访问日志会记录完整 URL，凭据会因此
// 落进宿主日志。改走「fragment（浏览器不发给服务端）+ 同源请求头」后，
// 服务端日志里只剩 state。
const loginCallbackSessionHeader = "X-Loomy-Session"

// loginCallbackUserHeader 是书签回调页同源回传 userId 的请求头。
//
// userId 用于凭据文件名（loomy-<uid>.json）；不带它多账号会共用 loomy-default.json
// 互相覆盖。它不是凭据，但仍走请求头与 session 同批回传。
const loginCallbackUserHeader = "X-Loomy-User"

// handleLoginCallback 处理书签回调页的 session 回传。
//
// 首次打开（无 header）返回接收页：页面读 location.hash 里的 session，
// 经同源请求头回传。第二次请求（带 header）把 session 落盘并登记成功。
//
// 安全边界：state 一次性且 15 分钟过期，等于一次性的短时凭证；session 只
// 在内存里用一次，不落日志。
//
// [参数] req 宿主透传的 resource 请求（state 在 query，session 在请求头）。
// [返回] pluginapi.ManagementResponse HTML 接收页或 JSON 结果。
// 最近修改时间：2026-12-21 00:20:00；改动原因：新增 Loomy 书签回调接收。
func handleLoginCallback(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state != "" && !validLoginState(state) {
		return loginCallbackShell("", "登录会话不存在或已过期（15 分钟有效）。请回到管理页重新发起。")
	}
	session := strings.TrimSpace(req.Headers.Get(loginCallbackSessionHeader))
	if session == "" {
		return loginCallbackShell(state, "")
	}
	if state != "" && loginImportedAuthID(state) != "" {
		return mgmtJSONResponse(http.StatusOK, map[string]any{
			"ok":      true,
			"message": "该授权已完成，请回到管理页查看账号。",
		})
	}
	userID := strings.TrimSpace(req.Headers.Get(loginCallbackUserHeader))
	auth, errSave := sessionImport(session, userID)
	if errSave != nil {
		if state != "" {
			markLoginFailed(state, errSave.Error())
		}
		return mgmtJSONResponse(http.StatusOK, map[string]any{
			"ok":      false,
			"message": errSave.Error(),
		})
	}
	raw, err := buildAuthFileJSON(auth, false)
	if err != nil {
		return mgmtJSONResponse(http.StatusOK, map[string]any{"ok": false, "message": "凭据编码失败"})
	}
	name := authFileName(auth.UserID)
	if err := hostAuthSaveJSON(name, raw); err != nil {
		return mgmtJSONResponse(http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}
	_ = refreshPool()
	if state == "" {
		// 没有会话：认领最近一个未完成会话，让宿主弹窗自动关闭。
		adopted := adoptPendingLoginSession(name)
		message := "授权成功，账号已保存；回到面板刷新即可看到。"
		if adopted {
			message = "授权成功，管理页会自动关闭并显示该账号。"
		}
		return mgmtJSONResponse(http.StatusOK, map[string]any{"ok": true, "auth_id": name, "message": message})
	}
	if !markLoginImported(state, name) {
		return mgmtJSONResponse(http.StatusOK, map[string]any{
			"ok":      true,
			"auth_id": name,
			"message": "账号已保存，但登录会话已过期；可直接在面板使用该账号。",
		})
	}
	return mgmtJSONResponse(http.StatusOK, map[string]any{
		"ok":      true,
		"auth_id": name,
		"message": "授权成功，正在通知管理页…",
	})
}

// loginCallbackShell 渲染书签回调接收页。
//
// 页面读 location.hash 里的 session，经同源请求头回传后再展示结果；
// 回传成功后立即清掉地址栏里的 fragment，避免凭据留在浏览历史里。
//
// [参数] state 登录会话标识；detail 非空时为错误说明（不执行回传）。
// [返回] pluginapi.ManagementResponse HTML 接收页。
// 最近修改时间：2026-12-21 00:20:00；改动原因：新增 Loomy 书签回调接收页。
func loginCallbackShell(state, detail string) pluginapi.ManagementResponse {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	b.WriteString("<title>Loomy 账号授权</title><style>")
	b.WriteString("body{font-family:-apple-system,'Segoe UI','Microsoft YaHei',sans-serif;background:#f5f6f8;color:#1f2328;margin:0;padding:40px 16px;display:flex;justify-content:center}")
	b.WriteString(".card{background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(0,0,0,.08);max-width:560px;width:100%;padding:32px}")
	b.WriteString("h1{font-size:20px;margin:0 0 12px}p{line-height:1.7;font-size:14px}")
	b.WriteString(".note{background:#fff7e6;border:1px solid #ffd591;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:13px;color:#874d00}")
	b.WriteString(".err{background:#fef2f2;border:1px solid #fecaca;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:14px;color:#991b1b}")
	b.WriteString(".ok{background:#f0fdf4;border:1px solid #86efac;border-radius:8px;padding:10px 14px;margin-top:16px;font-size:14px;color:#166534}")
	b.WriteString("a{color:#2563eb}</style></head><body><div class=\"card\">")
	if detail != "" {
		b.WriteString("<h1>无法继续</h1><div class=\"err\">" + html.EscapeString(detail) + "</div>")
		b.WriteString("<p class=\"note\">请回到管理页重新发起授权。</p></div></body></html>")
		return mgmtHTMLResponse([]byte(b.String()))
	}
	b.WriteString("<h1>正在完成授权</h1><div id=\"result\" class=\"note\">正在接收凭据…</div>")
	b.WriteString("<a id=\"backPanel\" style=\"display:none;margin-top:16px\" href=\"/v0/resource/plugins/" + providerName + "/panel\">打开 Loomy 面板</a>")
	b.WriteString("<script>")
	b.WriteString("var STATE=" + jsString(state) + ";")
	b.WriteString("var IMPORT='/v0/resource/plugins/" + providerName + loginCallbackPath + "'+(STATE?'?state='+encodeURIComponent(STATE):'');")
	b.WriteString("var p=new URLSearchParams(location.hash.replace(/^#/,''));")
	b.WriteString("var session=p.get('session')||'';var uid=p.get('uid')||'';")
	b.WriteString("var box=document.getElementById('result');")
	b.WriteString("function show(text,cls){box.className=cls;box.textContent=text}")
	b.WriteString("if(!session){show('未收到授权凭据，请回到管理页重新发起授权。','err')}else{")
	b.WriteString("  var headers={}; headers['" + loginCallbackSessionHeader + "']=session; if(uid){headers['" + loginCallbackUserHeader + "']=uid;}")
	b.WriteString("  fetch(IMPORT,{method:'GET',cache:'no-store',headers:headers}).then(function(r){return r.json()})")
	b.WriteString("  .then(function(j){")
	b.WriteString("    try{history.replaceState(null,'',location.pathname+(location.search||''))}catch(e){}")
	b.WriteString("    if(j&&j.ok){show(j.message||'授权成功，正在通知管理页…','ok');var b=document.getElementById('backPanel');if(b)b.style.display='inline-block'}")
	b.WriteString("    else{show('授权失败：'+(j&&j.message||'未知错误'),'err')}")
	b.WriteString("  }).catch(function(e){show('提交失败：'+e,'err')})")
	b.WriteString("}")
	b.WriteString("</script></div></body></html>")
	return mgmtHTMLResponse([]byte(b.String()))
}

// sessionImport 用书签回传的 model-session 直接构造凭据（无需再换票）。
//
// 与 sessionExchange 的区别：sessionExchange 用 cookie 换票；书签已在页面
// 内完成换票，拿到的是最终 session，这里只做校验与过期时间默认值。
//
// [参数] session 书签回传的 model-session 文本；userID 书签回传的账号标识（可空）。
// [返回] *StoredAuth 凭据；error 校验失败原因。
// 最近修改时间：2026-12-21 00:50:00；改动原因：sessionImport 增加 userId 以区分多账号。
func sessionImport(session, userID string) (*StoredAuth, error) {
	session = strings.TrimSpace(session)
	if session == "" || len(session) > 16384 || strings.ContainsAny(session, "\r\n\x00") {
		return nil, fmt.Errorf("无效的登录凭据")
	}
	userID = strings.TrimSpace(userID)
	if len(userID) > 128 || strings.ContainsAny(userID, "\r\n\x00/\\") {
		userID = ""
	}
	// 探活：任何字符串都能当 session 落盘的话，用户拿到一个过期/伪造的
	// session 也会看到「授权成功」，随后所有请求 401。这里用一次轻量 GET /models
	// 确认会话真的有效（只读，不产生用量；成功响应体忽略）。
	if err := verifySession(session); err != nil {
		return nil, err
	}
	return &StoredAuth{
		Type:         providerName,
		AuthProtocol: "workspace",
		Session:      session,
		UserID:       userID,
		ExpiresAt:    time.Now().UTC().Add(sessionTTL).Format(time.RFC3339),
		CreatedAt:    timeNowRFC3339(),
		Status:       "active",
	}, nil
}

// verifySession 用轻量请求确认带过来的 session 真能访问上游。
//
// 只发一次 GET /models：只读、无用量，401/403 或鉴权业务码即判定无效。
// 探活本身失败（网络错误等）也不放行——错误 session 落盘比让用户重试更糟。
//
// [参数] session 待校验的 model-session。
// [返回] error 会话无效或校验失败的原因。
// 最近修改时间：2026-12-21 03:20:00；改动原因：书签回传 session 增加有效探活。
func verifySession(session string) error {
	raw, status, err := gatewayGet(modelsPath, session, modelsTimeout, maxModelsBody)
	if err != nil {
		return fmt.Errorf("无法确认授权是否有效，请检查网络后重试")
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("授权已失效，请重新登录 Loomy 后再点一次书签")
	}
	if status != http.StatusOK {
		return fmt.Errorf("授权校验失败（HTTP %d），请稍后重试", status)
	}
	// 网关也会以 HTTP 200 + 业务错误码的形式拒绝（如 100001 会话失效），
	// 只看状态码会把失效会话放行，这里复用 appErr 的鉴权码判定。
	if code, desc := appErr(raw); code != "" && isAuthCode(code) {
		if desc == "" {
			desc = code
		}
		return fmt.Errorf("授权已失效（%s），请重新登录 Loomy 后再点一次书签", desc)
	}
	return nil
}

// adoptPendingLoginSession 把一次无 state 的成功授权登记到最近的待完成会话。
//
// 固定书签不带 state（书签要能长期复用，不能烤进一次性标识），但用户很常见
// 的操作是：从宿主「添加账号」弹窗打开引导页，装好书签后在自己的 Loomy 标签
// 页点书签。此时带 state 的会话正等着结果，认领它就能让弹窗自动关闭。
//
// [参数] authID 刚落盘的账号标识。
// [返回] 认领成功时返回 true。
// 最近修改时间：2026-12-21 00:20:00；改动原因：新增 Loomy 固定书签结果回传宿主弹窗。
func adoptPendingLoginSession(authID string) bool {
	authID = strings.TrimSpace(authID)
	if authID == "" {
		return false
	}
	loginSessionsMu.Lock()
	defer loginSessionsMu.Unlock()
	var targetState string
	var targetStarted time.Time
	for state, session := range loginSessions {
		if session == nil {
			continue
		}
		if time.Since(session.startedAt) > loginStateTTL {
			delete(loginSessions, state)
			continue
		}
		if session.importedAuthID != "" {
			continue
		}
		if targetState == "" || session.startedAt.After(targetStarted) {
			targetState = state
			targetStarted = session.startedAt
		}
	}
	if targetState == "" {
		return false
	}
	loginSessions[targetState].importedAuthID = authID
	loginSessions[targetState].lastError = ""
	return true
}

// loginImportedAuthID 返回会话已登记的账号标识（未登记时为空串）。
//
// [参数] state 登录会话标识。
// [返回] 账号标识。
// 最近修改时间：2026-12-21 00:20:00；改动原因：新增 Loomy 回调重放保护。
func loginImportedAuthID(state string) string {
	state = strings.TrimSpace(state)
	if state == "" {
		return ""
	}
	loginSessionsMu.Lock()
	defer loginSessionsMu.Unlock()
	session, ok := loginSessions[state]
	if !ok || time.Since(session.startedAt) > loginStateTTL {
		return ""
	}
	return session.importedAuthID
}

// cpaOriginPlaceholder 是书签里等待替换成插件所在域 origin 的占位符。
//
// 不能直接在服务端拼绝对地址：插件跑在容器里，看不到用户实际访问的域名
// （反向代理 / 端口映射都会改写）。引导页在浏览器里加载，location.origin
// 就是用户真实可用的地址，替换后才不会把 session 发到 loomy.xunfei.cn。
const cpaOriginPlaceholder = "__CPA_ORIGIN__"

// jsLiteral 把脚本编码成可安全嵌入 <script> 的 JSON 字符串字面量。
//
// 直接拼接会被脚本里的引号、反斜杠破坏；JSON 编码保证转义正确，再把 "</"
// 替换成 "<\/"，避免提前闭合 <script> 标签（与 doubao 书签同一做法）。
//
// [参数] s 原始脚本文本。
// [返回] string 带引号的 JSON 字面量。
// 最近修改时间：2026-12-21 03:40:00；改动原因：新增 Loomy 书签脚本安全注入。
func jsLiteral(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return "\"\""
	}
	return strings.ReplaceAll(string(raw), "</", "<\\/")
}

// jsString 把文本编码成安全的 JS 字符串字面量（含引号）。
//
// [参数] s 原始文本。
// [返回] string 带引号的 JS 字符串字面量。
// 最近修改时间：2026-12-21 00:20:00；改动原因：新增 Loomy 回调页注入字面量编码。
func jsString(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return "\"\""
	}
	return string(raw)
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
		pendingMessage := "等待在 Loomy 页面点击「Loomy 一键授权」书签完成授权"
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

// handleLoginBridgePage 响应桥接页 GET 请求，返回书签引导页。
//
// 两种入口：
//   - 带 state（宿主「添加账号」弹窗打开）：渲染一次性书签，回调后弹窗自动关闭；
//   - 不带 state（面板独立入口 / 固定书签）：渲染不带 state 的固定书签，
//     可长期复用，回调时由 adoptPendingLoginSession 认领最近的待完成会话。
//
// [参数] req 宿主透传的 resource 请求（state 在 query）。
// [返回] pluginapi.ManagementResponse HTML 回包。
// 最近修改时间：2026-12-21 01:00:00；改动原因：支持无 state 固定书签入口，文案与一次性行为对齐。
func handleLoginBridgePage(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	state := strings.TrimSpace(req.Query.Get("state"))
	if state != "" && !validLoginState(state) {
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
