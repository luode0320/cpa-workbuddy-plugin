package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 本文件实现「导入的凭据快照如何落盘」的保真合并。
//
// 为什么不能只写 StoredAuth 结构体：
//
//  1. 结构体是白名单。宿主写入的未知字段（后续版本新增的键、宿主自己的元信息）
//     在结构体往返中会被丢弃，导入一次就把宿主那份文件削成插件认识的字段集合。
//  2. Cookie 快照同理。savedCookie 内嵌 http.Cookie，而 http.Cookie 的 JSON
//     形态含路径、域、过期时间、安全标记等一整组字段；逐字段挑拣会丢掉
//     HttpOnly / SameSite / Secure 之类影响上游判定与回放语义的属性。
//
// 因此本文件的合并以「原始 JSON map」为基准：读线上物理文件 → 得到 map →
// 只覆盖插件确实要更新的键 → 原样写回。宿主未知字段天然存活。

// credentialRawMap 读取一份凭据文件的原始 JSON map。
//
// 文件不存在时返回空 map（不是错误）：新建账号走的就是「线上没有文件」这条路径。
// 读取失败或内容不是 JSON 对象时返回错误，避免用空 map 覆盖掉线上完整文件。
// [参数] path: 凭据文件绝对路径。
// [返回] 原始 JSON map 与错误。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，map 级保真合并的读取侧。
func credentialRawMap(path string) (map[string]any, error) {
	out := map[string]any{}
	if strings.TrimSpace(path) == "" {
		return out, nil
	}
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		if os.IsNotExist(errRead) {
			return out, nil
		}
		return nil, errRead
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out, nil
	}
	var probe any
	if errUnmarshal := json.Unmarshal(raw, &probe); errUnmarshal != nil {
		return nil, fmt.Errorf("凭据文件不是合法 JSON：%w", errUnmarshal)
	}
	node, okNode := probe.(map[string]any)
	if !okNode {
		return nil, fmt.Errorf("凭据文件顶层不是 JSON 对象")
	}
	return node, nil
}

// mergeImportedAuthMap 把导入快照合并进线上凭据的原始 JSON map。
//
// 会话组（cookie_header + cookies 快照）必须同源：滚动续期后的新 sessionid 与
// 旧 Cookie 快照混用会让上游按未登录拒绝。三条口径：
//
//  1. 导入源带完整快照（导出回灌）：线上 updated_at 比导入更新时整组保留线上；
//     否则取导入的 cookie_header 与导入的快照（两者同源）。
//  2. 导入源只有 Cookie（纯粘贴 / 令牌换发）：取本次的 cookie_header。线上快照
//     属于旧会话，Cookie 变了就必须清掉、让它随新 Cookie 重新播种；Cookie 没变
//     则保留快照，不做无谓降级。
//  3. 显式重新登录：同第 2 条，且必须允许覆盖线上会话——用户刚在浏览器登录过，
//     此时不覆盖等于白登录一次。
//
// 设备组（s_v_web_id / device_id / web_id / web_tab_id / bot_id / ms_token）是
// 账号级稳定量：线上已有就保留线上，缺失才用导入值补。ms_token 必须过
// isMsTokenShaped 形态校验后才允许写入。
//
// 状态组（disabled / auth_invalid / created_at / last_renew_at）不被导入重置：
// 停用态与失效标记属于线上运行状态，导入不该把它们抹掉。线上没有这两个键、
// 而导入源明确表态时，才按导入源写入（新建账号不能凭空丢掉停用态）。
// [参数] online: 线上凭据的原始 JSON map（可为 nil，表示新建）。
// [参数] imported: 导入快照（可为 nil，表示本次只有 Cookie）。
// [参数] newCookie: 本次导入带来的 Cookie header。
// [返回] 合并后的 map（就地修改并返回同一张表）。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，map 级保真合并。
func mergeImportedAuthMap(online map[string]any, imported *importCredential, newCookie string) map[string]any {
	if online == nil {
		online = map[string]any{}
	}
	newCookie = strings.TrimSpace(newCookie)
	if newCookie == "" {
		return online
	}

	// 1. 会话组。
	onlineCookie := strings.TrimSpace(textFieldOf(online, "cookie_header"))
	switch {
	case imported != nil && imported.hasCookieSnapshot():
		// 导出回灌：线上更新更近时整组保留线上，避免用旧会话覆盖可用会话。
		if shouldKeepOnlineSession(onlineStoredAuthOf(online), imported) {
			return mergeImportedDeviceGroup(online, imported)
		}
		online["cookie_header"] = newCookie
		// 快照按原始 JSON 值写回：http.Cookie 的路径、域、过期时间与安全标记
		// 一并保留，结构化拆解会丢掉它们并造成快照降级。
		online["cookies"] = imported.CookiesRaw
	case imported != nil && imported.ExplicitLogin:
		// 显式重新登录：Cookie 必然是新鲜的，覆盖线上会话。
		online["cookie_header"] = newCookie
		delete(online, "cookies")
	case onlineCookie != newCookie:
		// 纯 Cookie 粘贴且 Cookie 与线上不同：线上快照属于旧会话，必须清掉，
		// 否则新旧会话混用会被上游按未登录拒绝。
		online["cookie_header"] = newCookie
		delete(online, "cookies")
	default:
		// Cookie 与线上一致：不动会话组，保留线上快照，不做无谓降级。
		return mergeImportedDeviceGroup(online, imported)
	}
	return mergeImportedDeviceGroup(online, imported)
}

// mergeImportedDeviceGroup 把导入的设备组与状态组并进线上 map。
//
// 设备组：线上优先，缺失才用导入值补。ms_token 归入设备组口径——它与指纹一样
// 是账号级稳定量，线上已有合法值时保留，缺失时才用导入值（且必须通过
// isMsTokenShaped 形态校验）。
//
// 状态组：线上状态优先，导入只补空缺。停用态与失效标记属于线上运行状态，
// 导入不该把它们抹掉；线上没有该键而导入源明确表态时才写入导入值。
// [参数] online: 线上凭据的原始 JSON map（就地修改）。
// [参数] imported: 导入快照（可空）。
// [返回] 合并后的 map（同一张表）。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，设备组与状态组的合并。
func mergeImportedDeviceGroup(online map[string]any, imported *importCredential) map[string]any {
	if online == nil {
		online = map[string]any{}
	}
	if imported == nil {
		return online
	}

	// 1. 设备组：线上优先，缺失才用导入值补。
	for _, key := range []string{"s_v_web_id", "device_id", "web_id", "web_tab_id", "bot_id"} {
		if strings.TrimSpace(textFieldOf(online, key)) != "" {
			continue
		}
		value := importedFieldOf(imported, key)
		if value != "" {
			online[key] = value
		}
	}
	if strings.TrimSpace(textFieldOf(online, "ms_token")) == "" && isMsTokenShaped(imported.MsToken) {
		online["ms_token"] = imported.MsToken
	}

	// 2. 状态组：线上状态优先，导入只补空缺。
	if strings.TrimSpace(textFieldOf(online, "created_at")) == "" && imported.CreatedAt != "" {
		online["created_at"] = imported.CreatedAt
	}
	if strings.TrimSpace(textFieldOf(online, "last_renew_at")) == "" && imported.LastRenewAt != "" {
		online["last_renew_at"] = imported.LastRenewAt
	}
	// 停用与失效标记只在导入源明确表态且线上尚未表态时才写入：
	// 线上已有值一律保留（导入不得重置运行状态），线上没有值而导入源带了
	// 就按导入源写（新建账号时不能凭空丢掉停用态）。
	if _, exists := online["disabled"]; !exists && imported.HasDisabled {
		online["disabled"] = imported.Disabled
	}
	if _, exists := online["auth_invalid"]; !exists && imported.HasAuthInvalid {
		online["auth_invalid"] = imported.AuthInvalid
	}
	return online
}

// importedFieldOf 取导入快照里与线上键同名的标量值。
//
// 设备组五个键在导入快照与线上 JSON 里同名，故用一张表统一取值，
// 避免在两处各写一遍字段名导致改一处漏一处。
// [参数] imported: 导入快照。
// [参数] key: 字段名。
// [返回] 字段值；没有该字段时返回空串。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，设备组字段取值。
func importedFieldOf(imported *importCredential, key string) string {
	if imported == nil {
		return ""
	}
	switch key {
	case "s_v_web_id":
		return imported.SVWebID
	case "device_id":
		return imported.DeviceID
	case "web_id":
		return imported.WebID
	case "web_tab_id":
		return imported.WebTabID
	case "bot_id":
		return imported.BotID
	}
	return ""
}

// onlineStoredAuthOf 从线上原始 map 构造一个用于比较的账号结构。
//
// 会话组判定只需要 UpdatedAt 与 CookieHeader 两个字段，用结构体承载是为了
// 复用 shouldKeepOnlineSession 这一条判定口径，避免 map 版与结构体版各写一套
// 时间比较逻辑而产生分叉。
// [参数] online: 线上凭据的原始 JSON map。
// [返回] 用于比较的账号结构；输入为空时返回 nil。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，会话组判定的复用入口。
func onlineStoredAuthOf(online map[string]any) *StoredAuth {
	if online == nil {
		return nil
	}
	return &StoredAuth{
		CookieHeader: textFieldOf(online, "cookie_header"),
		UpdatedAt:    textFieldOf(online, "updated_at"),
	}
}

// saveImportedCredentials 落盘一次导入的凭据快照，并保证不降级线上账号。
//
// 流程：
//  1. 解析 Cookie 并打判据端点，确认登录态真实有效；
//  2. 派生账号标识与文件名，定位线上是否已有同名账号；
//  3. 读线上原始 JSON map，按 mergeImportedAuthMap 合并（保住宿主未知字段）；
//  4. 合并后补齐插件必需的身份字段与设备标识兜底；
//  5. 原子写盘，并在宿主尚未接管时注册到宿主。
//
// 判据不通过时**不落盘**，避免把垃圾凭据写成可用账号。
// [参数] header: 用户粘贴或导入的 Cookie header。
// [参数] label: 备注名（可空）。
// [参数] imported: 导入快照（可空，此时按纯 Cookie 导入处理）。
// [参数] timeout: 判据请求超时。
// [返回] 落盘后的账号结构与错误。
// 最近修改时间：2026-12-14 01:20:00；改动原因：新增，导入落盘的保真合并入口。
func saveImportedCredentials(header, label string, imported *importCredential, timeout time.Duration) (*StoredAuth, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return nil, fmt.Errorf("cookie 不能为空")
	}
	creds, errParse := parseCredentials(header)
	if errParse != nil {
		return nil, errParse
	}

	probed, errProbe := probeAccountInfo(creds, timeout)
	if errProbe != nil {
		return nil, errProbe
	}

	authID := authIDFor(probed)
	if authID == "" {
		return nil, fmt.Errorf("无法派生账号标识：凭据缺少 sec_user_id 与 flow_cur_user_sec_id")
	}
	fileName := authFileNameFor(probed)
	fullPath := filepath.Join(getAccountsDir(), fileName)

	// 1. 定位线上已有账号：同账号再次导入时必须保住线上的完整文件。
	online, errList := listAllAuthFiles()
	if errList != nil {
		return nil, errList
	}
	var onlineAccount *StoredAuth
	for _, acc := range online {
		if acc == nil {
			continue
		}
		if acc.AuthID == authID || acc.AuthID == strings.TrimSuffix(fileName, ".json") {
			onlineAccount = acc
			break
		}
	}

	// 2. 读线上原始 map：这是保住宿主未知字段的前提。
	onlineMap := map[string]any{}
	targetPath := fullPath
	if onlineAccount != nil {
		readMap, errRead := credentialRawMap(onlineAccount.PhysicalPath)
		if errRead != nil {
			// 线上文件读不出来时不能按「线上为空」处理——那会用残缺内容覆盖它。
			return nil, fmt.Errorf("读取线上凭据失败：%w", errRead)
		}
		onlineMap = readMap
		if onlineAccount.PhysicalPath != "" {
			targetPath = onlineAccount.PhysicalPath
		}
	}

	// 3. 合并：会话组按来源判定，设备组线上优先、导入补空缺。
	merged := mergeImportedAuthMap(onlineMap, imported, header)

	now := time.Now().Format(time.RFC3339)
	if strings.TrimSpace(textFieldOf(merged, "auth_id")) == "" {
		merged["auth_id"] = authID
	}
	if strings.TrimSpace(textFieldOf(merged, "type")) == "" {
		merged["type"] = providerName
	}
	if strings.TrimSpace(textFieldOf(merged, "provider")) == "" {
		merged["provider"] = providerName
	}
	if strings.TrimSpace(textFieldOf(merged, "flow_cur_user_sec_id")) == "" {
		merged["flow_cur_user_sec_id"] = probed.FlowSecUserID
	}
	if strings.TrimSpace(textFieldOf(merged, "sec_user_id")) == "" {
		merged["sec_user_id"] = probed.SecUserID
	}
	if probed.UserID > 0 {
		merged["user_id"] = probed.UserID
	}
	if strings.TrimSpace(textFieldOf(merged, "screen_name")) == "" {
		merged["screen_name"] = probed.ScreenName
	}
	if strings.TrimSpace(textFieldOf(merged, "mobile")) == "" {
		merged["mobile"] = probed.Mobile
	}
	if strings.TrimSpace(textFieldOf(merged, "created_at")) == "" {
		merged["created_at"] = now
	}
	merged["updated_at"] = now

	// 4. 备注名：显式给的优先，其次沿用线上，再退到昵称与脱敏标识。
	resolvedLabel := strings.TrimSpace(label)
	if resolvedLabel == "" {
		resolvedLabel = strings.TrimSpace(textFieldOf(merged, "label"))
	}
	if resolvedLabel == "" {
		resolvedLabel = strings.TrimSpace(probed.ScreenName)
	}
	if resolvedLabel == "" {
		resolvedLabel = "豆包 " + maskIdentifier(authID)
	}
	merged["label"] = resolvedLabel

	// 5. 设备标识兜底：只在真正缺失时才派生，绝不覆盖线上已有值。
	//
	// 设备指纹 s_v_web_id 就地采集：它是浏览器 tea SDK 写在 Cookie 里的设备级
	// 值，也是推理链路能否出字的必需项（见 fingerprintOf）。线上已有就保留
	// 线上的，缺失时才从本次 Cookie 里取；Cookie 里也没有才留空，由重新
	// 授权补采。
	if strings.TrimSpace(textFieldOf(merged, "s_v_web_id")) == "" {
		if fp := cookieValue(header, "s_v_web_id"); fp != "" {
			merged["s_v_web_id"] = fp
		}
	}
	deviceID := strings.TrimSpace(textFieldOf(merged, "device_id"))
	if deviceID == "" {
		deviceID = deviceIDFor(&StoredAuth{AuthID: authID, CookieHeader: header})
	}
	merged["device_id"] = deviceID
	if strings.TrimSpace(textFieldOf(merged, "web_id")) == "" {
		merged["web_id"] = deviceID
	}
	if strings.TrimSpace(textFieldOf(merged, "web_tab_id")) == "" {
		merged["web_tab_id"] = randomUUID()
	}
	if strings.TrimSpace(textFieldOf(merged, "bot_id")) == "" {
		merged["bot_id"] = defaultBotID
	}

	// 6. 落盘。
	data, errMarshal := json.MarshalIndent(merged, "", "  ")
	if errMarshal != nil {
		return nil, fmt.Errorf("序列化凭据失败：%w", errMarshal)
	}
	if errWrite := writeCredentialFile(targetPath, data); errWrite != nil {
		return nil, errWrite
	}
	// 宿主尚未接管该凭据时注册过去，保证面板读的是同一份文件。
	if onlineAccount == nil {
		if errSave := hostAuthSaveJSON(filepath.Base(targetPath), data); errSave == nil {
			if hostPath := hostAuthFilePathByName(filepath.Base(targetPath)); hostPath != "" {
				targetPath = hostPath
			}
		}
	}

	out := &StoredAuth{}
	if errUnmarshal := json.Unmarshal(data, out); errUnmarshal == nil {
		out.PhysicalPath = targetPath
		return out, nil
	}
	return &StoredAuth{AuthID: authID, Label: resolvedLabel, CookieHeader: header, PhysicalPath: targetPath}, nil
}
