package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 本文件覆盖导入侧的字段保真与「不降级」行为。
//
// 覆盖目标对应 2026-12-13 生产根因：导出后再导入把可用账号降级成缺指纹、
// 缺 ms_token 的账号。导出侧一直是完整的，丢字段发生在导入侧，因此这些用例
// 锁的是「导入后线上文件里该有的字段还在」。

// newAccountInfoStub 起一个判据端点桩，返回固定成功响应。
//
// [参数] t: 测试上下文。
// [参数] secUserID: 桩返回的账号句柄。
// [参数] screenName: 桩返回的昵称。
// [返回] 桩服务。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，判据端点桩复用。
func newAccountInfoStub(t *testing.T, secUserID, screenName string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":"success","data":{"sec_user_id":"` + secUserID + `","user_id":87654321,"screen_name":"` + screenName + `"}}`))
	}))
}

// writeOnlineCredential 在临时目录里写一份线上凭据文件，返回文件路径。
//
// [参数] t: 测试上下文。
// [参数] dir: 账号目录。
// [参数] body: 凭据 JSON 内容。
// [返回] 文件绝对路径。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，构造线上账号夹具。
func writeOnlineCredential(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "doubao-online.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatalf("写线上凭据失败：%v", err)
	}
	return path
}

// TestMergeImportedAuthMapKeepsFingerprint 校验导入后设备指纹不被清空。
//
// 这是「导出后再导入导致账号降级」的第一重原因：旧实现只取 Cookie，
// s_v_web_id 整个丢失，上游按陌生设备回 710022004。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定指纹不降级。
func TestMergeImportedAuthMapKeepsFingerprint(t *testing.T) {
	online := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"s_v_web_id":    "verify_live_fp_AAA",
		"updated_at":    "2026-12-13T10:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		SVWebID:      "verify_live_fp_BBB",
		UpdatedAt:    "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(online, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "s_v_web_id"); got != "verify_live_fp_AAA" {
		t.Errorf("线上指纹应原样保留，实际 %q", got)
	}
}

// TestMergeImportedAuthMapFillsMissingFingerprint 校验线上缺指纹时用导入值补齐。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定指纹回填。
func TestMergeImportedAuthMapFillsMissingFingerprint(t *testing.T) {
	online := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":    "2026-12-13T10:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		SVWebID:      "verify_live_fp_BBB",
		UpdatedAt:    "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(online, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "s_v_web_id"); got != "verify_live_fp_BBB" {
		t.Errorf("线上缺指纹时应由导入值补齐，实际 %q", got)
	}
}

// TestMergeImportedAuthMapKeepsOnlineSessionWhenOnlineNewer 校验线上更新时不覆盖会话。
//
// 线上账号在导入之后仍被续期链路刷新过，用旧导出覆盖会把可用会话换成过期会话。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定会话组不降级。
func TestMergeImportedAuthMapKeepsOnlineSessionWhenOnlineNewer(t *testing.T) {
	online := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_new",
		"updated_at":    "2026-12-13T12:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_old",
		HasSnapshot:   true,
		CookiesRaw:    []any{map[string]any{"source": "https://www.doubao.com/", "cookie": map[string]any{"Name": "sessionid", "Value": "sess_old"}}},
		UpdatedAt:     "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(online, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "cookie_header"); got != "flow_cur_user_sec_id=sec_a; sessionid=sess_new" {
		t.Errorf("线上更新更近时应保留线上会话，实际 %q", got)
	}
	if _, exists := merged["cookies"]; exists {
		t.Error("保留线上会话时不应写入导入的旧快照")
	}
}

// TestMergeImportedAuthMapExplicitLoginOverridesSession 校验显式登录能覆盖线上会话。
//
// 用户刚在浏览器重新登录，Cookie 必然是新的；不覆盖等于白登录一次。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定显式登录例外。
func TestMergeImportedAuthMapExplicitLoginOverridesSession(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_old",
		"updated_at":    "2026-12-13T12:00:00Z",
		"cookies":       []any{map[string]any{"source": "https://www.doubao.com/", "cookie": map[string]any{"Name": "sessionid", "Value": "sess_old"}}},
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_new",
		ExplicitLogin: true,
		UpdatedAt:     "2026-12-13T12:30:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "cookie_header"); got != "flow_cur_user_sec_id=sec_a; sessionid=sess_new" {
		t.Errorf("显式重新登录应覆盖线上会话，实际 %q", got)
	}
	if _, exists := merged["cookies"]; exists {
		t.Error("显式重新登录后旧快照应清掉，避免新旧会话混用")
	}
}

// TestMergeImportedAuthMapPlainCookieClearsStaleSnapshot 校验纯 Cookie 粘贴清旧快照。
//
// 线上快照属于旧会话，Cookie 变了就必须清掉；否则新旧会话混用会被上游按未登录拒绝。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定纯 Cookie 路径的快照处理。
func TestMergeImportedAuthMapPlainCookieClearsStaleSnapshot(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_old",
		"updated_at":    "2026-12-13T12:00:00Z",
		"cookies":       []any{map[string]any{"source": "https://www.doubao.com/", "cookie": map[string]any{"Name": "sessionid", "Value": "sess_old"}}},
	}
	newCookie := "flow_cur_user_sec_id=sec_a; sessionid=sess_new"

	merged := mergeImportedAuthMap(onlineMap, nil, newCookie)
	if got := textFieldOf(merged, "cookie_header"); got != newCookie {
		t.Errorf("纯 Cookie 导入应写入新 Cookie，实际 %q", got)
	}
	if _, exists := merged["cookies"]; exists {
		t.Error("Cookie 变更后旧快照应清掉，避免新旧会话混用")
	}
}

// TestMergeImportedAuthMapSameCookieKeepsSnapshot 校验 Cookie 未变时保留快照。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定无谓降级的规避。
func TestMergeImportedAuthMapSameCookieKeepsSnapshot(t *testing.T) {
	snapshot := []any{map[string]any{"source": "https://www.doubao.com/", "cookie": map[string]any{"Name": "sessionid", "Value": "sess_same"}}}
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_same",
		"updated_at":    "2026-12-13T12:00:00Z",
		"cookies":       snapshot,
	}

	merged := mergeImportedAuthMap(onlineMap, nil, "flow_cur_user_sec_id=sec_a; sessionid=sess_same")
	if _, exists := merged["cookies"]; !exists {
		t.Error("Cookie 未变时应保留线上快照")
	}
}

// TestMergeImportedAuthMapKeepsMsToken 校验 ms_token 不被清空。
//
// 这是「导出后再导入导致账号降级」的第二重原因：缺 ms_token 上游回 710022002。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定签名令牌不降级。
func TestMergeImportedAuthMapKeepsMsToken(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"ms_token":      "msTokenOnlineValueAAA",
		"updated_at":    "2026-12-13T12:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		MsToken:      "msTokenImportedValueBBB",
		UpdatedAt:    "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "ms_token"); got != "msTokenOnlineValueAAA" {
		t.Errorf("线上 ms_token 应原样保留，实际 %q", got)
	}
}

// TestMergeImportedAuthMapRejectsMalformedMsToken 校验形态不合法的 ms_token 不写入。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定 ms_token 形态校验。
func TestMergeImportedAuthMapRejectsMalformedMsToken(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":    "2026-12-13T12:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		MsToken:      "bad token with spaces!",
		UpdatedAt:    "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "ms_token"); got != "" {
		t.Errorf("形态不合法的 ms_token 不应写入，实际 %q", got)
	}
}

// TestMergeImportedAuthMapKeepsUnknownHostFields 校验宿主未知字段不被削掉。
//
// 宿主可能写入插件不认识的键；结构体往返会丢掉它们，map 级合并才能保住。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定宿主未知字段存活。
func TestMergeImportedAuthMapKeepsUnknownHostFields(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header":    "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":       "2026-12-13T12:00:00Z",
		"host_only_field":  "must-survive",
		"another_host_key": 42,
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		UpdatedAt:    "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if got := textFieldOf(merged, "host_only_field"); got != "must-survive" {
		t.Errorf("宿主未知字段应存活，实际 %q", got)
	}
	if got, ok := merged["another_host_key"].(int); !ok || got != 42 {
		t.Errorf("宿主未知数值字段应存活，实际 %v", merged["another_host_key"])
	}
}

// TestMergeImportedAuthMapKeepsCookieSnapshotFidelity 校验 Cookie 快照全字段保真。
//
// http.Cookie 的 JSON 形态含路径、域、过期时间与安全标记；结构化拆解只留四个
// 字段会造成快照降级。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定 Cookie 快照全字段保真。
func TestMergeImportedAuthMapKeepsCookieSnapshotFidelity(t *testing.T) {
	snapshot := []any{map[string]any{
		"source": "https://www.doubao.com/",
		"cookie": map[string]any{
			"Name":     "sessionid",
			"Value":    "sess_a",
			"Path":     "/",
			"Domain":   ".doubao.com",
			"Expires":  "2026-12-20T10:00:00Z",
			"HttpOnly": true,
			"Secure":   true,
			"SameSite": 2,
		},
	}}
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":    "2026-12-13T09:00:00Z",
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		HasSnapshot:   true,
		CookiesRaw:    snapshot,
		UpdatedAt:     "2026-12-13T12:00:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	raw, ok := merged["cookies"].([]any)
	if !ok || len(raw) != 1 {
		t.Fatalf("快照应原样写回，实际 %v", merged["cookies"])
	}
	item, okItem := raw[0].(map[string]any)
	if !okItem {
		t.Fatalf("快照条目应为对象，实际 %T", raw[0])
	}
	cookie, okCookie := item["cookie"].(map[string]any)
	if !okCookie {
		t.Fatalf("快照 Cookie 应为对象，实际 %T", item["cookie"])
	}
	for _, key := range []string{"Name", "Value", "Path", "Domain", "Expires", "HttpOnly", "Secure", "SameSite"} {
		if _, exists := cookie[key]; !exists {
			t.Errorf("Cookie 快照字段 %s 丢失", key)
		}
	}
}

// TestMergeImportedAuthMapKeepsStatusFlags 校验停用与失效标记不被导入重置。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定状态组不降级。
func TestMergeImportedAuthMapKeepsStatusFlags(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":    "2026-12-13T12:00:00Z",
		"disabled":      true,
		"auth_invalid":  true,
	}
	imported := &importCredential{
		CookieHeader:   "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		Disabled:       false,
		HasDisabled:    true,
		AuthInvalid:    false,
		HasAuthInvalid: true,
		UpdatedAt:      "2026-12-13T09:00:00Z",
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if disabled, _ := merged["disabled"].(bool); !disabled {
		t.Error("线上停用标记不应被导入重置")
	}
	if invalid, _ := merged["auth_invalid"].(bool); !invalid {
		t.Error("线上失效标记不应被导入重置")
	}
}

// TestMergeImportedAuthMapAppliesImportedStatusOnNewAccount 校验新建账号保留导入源的停用态。
//
// 线上还没有这个账号时不存在「线上状态」可保留；若忽略导入源携带的停用标记，
// 导入一个已停用账号就会变成启用态，等于凭空放行一个用户明确关掉的账号。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:10:00；改动原因：新增，锁定新建账号的停用态不丢。
func TestMergeImportedAuthMapAppliesImportedStatusOnNewAccount(t *testing.T) {
	imported := &importCredential{
		CookieHeader:   "flow_cur_user_sec_id=sec_new; sessionid=sess_new",
		Disabled:       true,
		HasDisabled:    true,
		AuthInvalid:    true,
		HasAuthInvalid: true,
	}

	merged := mergeImportedAuthMap(map[string]any{}, imported, imported.CookieHeader)
	if disabled, _ := merged["disabled"].(bool); !disabled {
		t.Error("新建账号应保留导入源的停用标记")
	}
	if invalid, _ := merged["auth_invalid"].(bool); !invalid {
		t.Error("新建账号应保留导入源的失效标记")
	}
}

// TestMergeImportedAuthMapKeepsOnlineEnabledStatus 校验线上已启用时不因导入源停用而被关停。
//
// 与「线上停用不被导入重置」互为反向：导入不得替线上做停用决定，
// 否则一次导入就能把正在服役的账号关掉。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:10:00；改动原因：新增，锁定线上启用态不被导入覆盖。
func TestMergeImportedAuthMapKeepsOnlineEnabledStatus(t *testing.T) {
	onlineMap := map[string]any{
		"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"updated_at":    "2026-12-13T12:00:00Z",
		"disabled":      false,
	}
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		Disabled:     true,
		HasDisabled:  true,
	}

	merged := mergeImportedAuthMap(onlineMap, imported, imported.CookieHeader)
	if disabled, exists := merged["disabled"].(bool); !exists || disabled {
		t.Error("线上启用态不应被导入源覆盖为停用")
	}
}

// TestMergeImportedAuthMapOmitsAbsentStatusOnNewAccount 校验导入源未表态时不凭空写状态键。
//
// 纯 Cookie 粘贴的导入源没有任何状态信息，凭空写 disabled=false 会把
// 「未表态」误记成「明确启用」，与状态组「线上优先、不替线上决定」的语义冲突。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 02:10:00；改动原因：新增，锁定状态键缺失不补写。
func TestMergeImportedAuthMapOmitsAbsentStatusOnNewAccount(t *testing.T) {
	imported := &importCredential{
		CookieHeader: "flow_cur_user_sec_id=sec_new; sessionid=sess_new",
	}

	merged := mergeImportedAuthMap(map[string]any{}, imported, imported.CookieHeader)
	if _, exists := merged["disabled"]; exists {
		t.Error("导入源未携带状态时不应凭空写入 disabled 键")
	}
	if _, exists := merged["auth_invalid"]; exists {
		t.Error("导入源未携带状态时不应凭空写入 auth_invalid 键")
	}
}

// TestImportCredentialFromBodyReadsSiblingFields 校验兄弟字段被同源读取。
//
// 面板把整条凭据对象放在 json 节点提交，指纹、令牌、快照都在同一层；
// 旧实现只取 Cookie，兄弟字段整层丢失。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定同源字段读取。
func TestImportCredentialFromBodyReadsSiblingFields(t *testing.T) {
	body, errMarshal := json.Marshal(map[string]any{
		"json": map[string]any{
			"cookie_header": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
			"label":        "导出账号",
			"s_v_web_id":   "verify_live_fp_CCC",
			"ms_token":     "msTokenFromExport",
			"device_id":    "7300000000000000099",
			"web_id":       "7300000000000000088",
			"web_tab_id":   "00000000-0000-4000-8000-000000000077",
			"bot_id":       "bot-from-export",
			"cookies": []any{map[string]any{
				"source": "https://www.doubao.com/",
				"cookie": map[string]any{"Name": "sessionid", "Value": "sess_a"},
			}},
		},
	})
	if errMarshal != nil {
		t.Fatalf("构造请求体失败：%v", errMarshal)
	}

	cred := importCredentialFromBody(body)
	if cred == nil {
		t.Fatal("应从 json 节点定位到凭据")
	}
	if cred.CookieHeader != "flow_cur_user_sec_id=sec_a; sessionid=sess_a" {
		t.Errorf("Cookie 应取自同源节点，实际 %q", cred.CookieHeader)
	}
	if cred.SVWebID != "verify_live_fp_CCC" {
		t.Errorf("指纹应与 Cookie 同源读取，实际 %q", cred.SVWebID)
	}
	if cred.MsToken != "msTokenFromExport" {
		t.Errorf("ms_token 应与 Cookie 同源读取，实际 %q", cred.MsToken)
	}
	if cred.DeviceID != "7300000000000000099" {
		t.Errorf("device_id 应与 Cookie 同源读取，实际 %q", cred.DeviceID)
	}
	if cred.WebTabID != "00000000-0000-4000-8000-000000000077" {
		t.Errorf("web_tab_id 应与 Cookie 同源读取，实际 %q", cred.WebTabID)
	}
	if cred.BotID != "bot-from-export" {
		t.Errorf("bot_id 应与 Cookie 同源读取，实际 %q", cred.BotID)
	}
	if !cred.hasCookieSnapshot() {
		t.Error("应识别出携带的 Cookie 快照")
	}
	if cred.Label != "导出账号" {
		t.Errorf("备注名应取自同源节点，实际 %q", cred.Label)
	}
}

// TestImportCredentialFromBodyPlainCookieHasNoSnapshot 校验纯 Cookie 不带快照标记。
//
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定快照缺失与空快照的区分。
func TestImportCredentialFromBodyPlainCookieHasNoSnapshot(t *testing.T) {
	body, errMarshal := json.Marshal(map[string]any{
		"cookie": "flow_cur_user_sec_id=sec_a; sessionid=sess_a",
		"label":  "手工",
	})
	if errMarshal != nil {
		t.Fatalf("构造请求体失败：%v", errMarshal)
	}

	cred := importCredentialFromBody(body)
	if cred == nil {
		t.Fatal("应定位到凭据")
	}
	if cred.hasCookieSnapshot() {
		t.Error("纯 Cookie 导入不应标记为携带快照")
	}
	if cred.SVWebID != "" {
		t.Errorf("纯 Cookie 导入不应带出指纹，实际 %q", cred.SVWebID)
	}
}

// TestSaveImportedCredentialsKeepsOnlineFile 校验再次导入不覆盖线上完整文件。
//
// 端到端闭环：先在账号目录放一份完整凭据（含宿主未知字段与指纹），
// 再用同一账号的 Cookie 走一遍导入落盘，校验线上文件里的关键字段仍在。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-14 01:30:00；改动原因：新增，锁定「再次导入不降级」的端到端行为。
func TestSaveImportedCredentialsKeepsOnlineFile(t *testing.T) {
	dir := t.TempDir()
	setAccountsDir(dir)
	defer setAccountsDir("")

	srv := newAccountInfoStub(t, "sec_handle_for_import_test_0123456789abcdef", "导入保真")
	defer srv.Close()
	restore := swapAccountInfoEndpoint(srv.URL + "/passport/account/info/v2/")
	defer restore()

	// 线上文件：凭据完整，且带一个宿主未知字段。
	authID := authIDFor(&credentials{SecUserID: "sec_handle_for_import_test_0123456789abcdef"})
	fileName := authFileNameFor(&credentials{SecUserID: "sec_handle_for_import_test_0123456789abcdef"})
	online := map[string]any{
		"type":            providerName,
		"provider":        providerName,
		"auth_id":         authID,
		"cookie_header":   validCookieHeader,
		"s_v_web_id":      "verify_online_fp_ZZZ",
		"ms_token":        "msTokenOnlineZZZ",
		"device_id":       "7300000000000000123",
		"web_id":          "7300000000000000456",
		"web_tab_id":      "00000000-0000-4000-8000-000000000012",
		"bot_id":          "bot-online",
		"host_only_field": "must-survive",
		"label":           "线上账号",
		"created_at":      "2026-12-01T00:00:00Z",
		"updated_at":      "2026-12-13T12:00:00Z",
	}
	raw, errMarshal := json.MarshalIndent(online, "", "  ")
	if errMarshal != nil {
		t.Fatalf("序列化线上凭据失败：%v", errMarshal)
	}
	path := writeOnlineCredential(t, dir, string(raw))
	// 线上文件名要符合豆包命名空间，否则 listAllAuthFiles 不会收录它。
	realPath := filepath.Join(dir, fileName)
	if err := os.Rename(path, realPath); err != nil {
		t.Fatalf("重命名为豆包命名空间失败：%v", err)
	}

	if _, errSave := saveImportedCredentials(validCookieHeader, "", nil, 5*time.Second); errSave != nil {
		t.Fatalf("再次导入应成功：%v", errSave)
	}

	backRaw, errRead := os.ReadFile(realPath)
	if errRead != nil {
		t.Fatalf("回读线上文件失败：%v", errRead)
	}
	var back map[string]any
	if errUnmarshal := json.Unmarshal(backRaw, &back); errUnmarshal != nil {
		t.Fatalf("线上文件应为合法 JSON：%v", errUnmarshal)
	}
	if got := textFieldOf(back, "s_v_web_id"); got != "verify_online_fp_ZZZ" {
		t.Errorf("再次导入后指纹应保留，实际 %q", got)
	}
	if got := textFieldOf(back, "ms_token"); got != "msTokenOnlineZZZ" {
		t.Errorf("再次导入后 ms_token 应保留，实际 %q", got)
	}
	if got := textFieldOf(back, "device_id"); got != "7300000000000000123" {
		t.Errorf("再次导入后 device_id 应保留，实际 %q", got)
	}
	if got := textFieldOf(back, "web_tab_id"); got != "00000000-0000-4000-8000-000000000012" {
		t.Errorf("再次导入后 web_tab_id 应保留，实际 %q", got)
	}
	if got := textFieldOf(back, "bot_id"); got != "bot-online" {
		t.Errorf("再次导入后 bot_id 应保留，实际 %q", got)
	}
	if got := textFieldOf(back, "host_only_field"); got != "must-survive" {
		t.Errorf("再次导入后宿主未知字段应存活，实际 %q", got)
	}
	if got := textFieldOf(back, "label"); got != "线上账号" {
		t.Errorf("再次导入后备注名应沿用线上，实际 %q", got)
	}
}
