package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
)

// 本文件实现登录授权账号的 access_token 续期，以及授权账号推理所需的凭据读取。
//
// 契约取自 MiniMax-AI/MiniMax-Code 官方开源仓库：
//   - packages/oauth-core/src/oauth-client.ts：refreshToken() 以表单提交
//     grant_type=refresh_token、refresh_token、client_id、scope、audience 到
//     tokenEndpoint；响应缺少 refresh_token 时沿用旧值。
//   - packages/oauth-core/src/endpoint-config.ts：tokenEndpoint 为
//     account.<region>/oauth2/token，国内 account.minimax.cn、国际 account.minimax.io。

const (
	// oauthRefreshGrantType 是刷新令牌的 grant_type（官方常量）。
	oauthRefreshGrantType = "refresh_token"
	// oauthRefreshSkew 是到期前提前续期的提前量。
	oauthRefreshSkew = 10 * time.Minute
	// oauthRefreshDailyInterval 是主动续期的最长间隔，保证每 8 小时至少续期一次。
	oauthRefreshDailyInterval = 8 * time.Hour
	// oauthRefreshDedup 是并发续期的去重窗口，避免同一 refresh_token 被重复使用。
	oauthRefreshDedup = 30 * time.Second
	// oauthRefreshTimeout 限定单次续期请求。
	oauthRefreshTimeout = 20 * time.Second
)

// errOAuthExpired 是授权失效时对外返回的统一文案。
var errOAuthExpired = errors.New("登录已过期，请重新授权")

// errOAuthNoRefreshToken 表示凭据没有 refresh_token，不能续期。
var errOAuthNoRefreshToken = errors.New("凭据缺少 refresh_token")

// oauthRefreshMemo 缓存一次续期结果，供并发失败请求复用同一次刷新。
type oauthRefreshMemo struct {
	at     time.Time
	from   string
	record authRecord
	err    error
}

// oauthRefresher 串行化续期请求，避免并发刷新互相作废 refresh_token。
var oauthRefresher = struct {
	mu   sync.Mutex
	memo map[string]oauthRefreshMemo
}{memo: map[string]oauthRefreshMemo{}}

// isOAuthRejected 判断上游是否以未授权或禁止访问拒绝了令牌。
// [参数] status：上游 HTTP 状态码。
// [返回] true 表示应当尝试续期。
func isOAuthRejected(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// oauthRecordKey 返回凭据的续期去重键。
// [参数] record：授权账号凭据。
// [返回] 优先 record.ID，缺失时用令牌摘要。
func oauthRecordKey(record authRecord) string {
	if id := strings.TrimSpace(record.ID); id != "" {
		return id
	}
	return oauthCredentialID(record.RealUserID, record.AccessToken)
}

// oauthRecordFromStorage 从宿主下发的凭据原文里读出登录授权账号。
// 宿主把凭据文件原文放进 ExecutorRequest.StorageJSON，OAuth 账号没有
// api_key 属性，access_token 只能从这里取。
// [参数] raw：宿主下发的 StorageJSON。
// [返回] 凭据记录、access_token、是否是可推理的授权账号。
// 最近修改时间：2026-12-12 01:40:00；改动原因：新增，修复授权账号在 executor 路径被判「缺少 api key」。
func oauthRecordFromStorage(raw []byte) (authRecord, string, bool) {
	var record authRecord
	if len(strings.TrimSpace(string(raw))) == 0 || json.Unmarshal(raw, &record) != nil {
		return authRecord{}, "", false
	}
	token := strings.TrimSpace(record.AccessToken)
	if token == "" || !isOAuthRecord(record) {
		return authRecord{}, "", false
	}
	return record, token, true
}

// oauthMessagesPath 是授权账号接入推理模型的 Anthropic 兼容路径。
// 实测：该网关的 /chat/completions 返回 503 direct_route_not_configured，
// 只有 mavis 下的 /messages 可用。
const oauthMessagesPath = "/mavis/api/v1/llm/v1/messages"

// oauthAgentOrigin 返回区域对应的账号网关基址（推理接口挂在这下面）。
// [参数] region：cn 或 global。
// [返回] 形如 https://agent.minimaxi.com 的基址。
// 最近修改时间：2026-12-12 01:40:00；改动原因：新增，授权账号推理端点与开放平台不同域。
func oauthAgentOrigin(region string) string {
	if region == config.RegionCN {
		return signinGatewayCN
	}
	return signinGatewayGlobal
}

// parseOAuthTime 解析凭据里的 RFC3339 时间。
// [参数] value：时间字符串。
// [返回] 解析结果；空值或格式非法时返回零值。
func parseOAuthTime(value string) time.Time {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// oauthTokenNeedsRefresh 判断授权账号是否应当在发起请求前主动续期。
// [参数] record：授权账号凭据；now：当前时间。
// [返回] true 表示需要续期。
// 最近修改时间：2026-12-11 19:30:00；改动原因：保底续期间隔由每天改为每 8 小时。
func oauthTokenNeedsRefresh(record authRecord, now time.Time) bool {
	// 1. 没有 refresh_token 的凭据无法续期，只能提示重新授权。
	if strings.TrimSpace(record.RefreshToken) == "" {
		return false
	}
	// 2. 距上次续期满 8 小时即主动续期，保证每 8 小时至少续期一次。
	if refreshedAt := parseOAuthTime(record.RefreshedAt); !refreshedAt.IsZero() &&
		now.Sub(refreshedAt) >= oauthRefreshDailyInterval {
		return true
	}
	// 3. 已知到期时间时，进入提前量窗口即续期。
	if expiresAt := parseOAuthTime(record.ExpiresAt); !expiresAt.IsZero() {
		return !now.Add(oauthRefreshSkew).Before(expiresAt)
	}
	// 4. 到期时间未知且从未续期过时，先续期一次建立基准。
	return strings.TrimSpace(record.RefreshedAt) == ""
}

// ensureOAuthToken 在发起账号侧请求前按需续期。
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 可用的凭据；续期失败时原样返回，由后续请求暴露真实状态。
// 最近修改时间：2026-12-11 16:24:00；改动原因：新增，使签到与额度查询前先拿到新令牌。
func (m *Manager) ensureOAuthToken(ctx context.Context, record authRecord) authRecord {
	if !oauthTokenNeedsRefresh(record, time.Now()) {
		return record
	}
	refreshed, err := m.refreshOAuthToken(ctx, record)
	if err != nil {
		debugTrace("oauth refresh skipped id=%s err=%v", oauthRecordKey(record), err)
		return record
	}
	return refreshed
}

// renewOAuthTokenForRetry 在上游拒绝令牌后尝试续期一次。
// [参数] ctx：调用上下文；record：被拒的凭据。
// [返回] 可重试的凭据与是否续期成功。
func (m *Manager) renewOAuthTokenForRetry(ctx context.Context, record authRecord) (authRecord, bool) {
	if strings.TrimSpace(record.RefreshToken) == "" {
		return record, false
	}
	refreshed, err := m.refreshOAuthToken(ctx, record)
	if err != nil {
		debugTrace("oauth refresh retry failed id=%s err=%v", oauthRecordKey(record), err)
		return record, false
	}
	if strings.TrimSpace(refreshed.AccessToken) == "" {
		return record, false
	}
	return refreshed, true
}

// refreshOAuthToken 用 refresh_token 换新令牌并写回凭据文件。
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 续期后的凭据；缺少 refresh_token 或上游拒绝时返回错误。
func (m *Manager) refreshOAuthToken(ctx context.Context, record authRecord) (authRecord, error) {
	if strings.TrimSpace(record.RefreshToken) == "" {
		return record, errOAuthNoRefreshToken
	}
	// 1. 同一凭据的并发续期收敛为一次真实请求，结果在去重窗口内复用。
	key := oauthRecordKey(record)
	oauthRefresher.mu.Lock()
	defer oauthRefresher.mu.Unlock()
	if memo, ok := oauthRefresher.memo[key]; ok &&
		time.Since(memo.at) < oauthRefreshDedup && memo.from == record.AccessToken {
		return memo.record, memo.err
	}
	// 2. 未命中缓存时发起真实刷新，并记录结果供并发调用复用。
	refreshed, err := m.requestOAuthRefresh(ctx, record)
	oauthRefresher.memo[key] = oauthRefreshMemo{at: time.Now(), from: record.AccessToken, record: refreshed, err: err}
	return refreshed, err
}

// requestOAuthRefresh 按官方契约向账号站发起一次刷新请求。
// [参数] ctx：调用上下文；record：授权账号凭据。
// [返回] 续期后的凭据；连接失败、响应异常或被拒时返回错误。
// 最近修改时间：2026-12-11 16:24:00；改动原因：新增，此前 refresh_token 落盘后从未被使用。
func (m *Manager) requestOAuthRefresh(ctx context.Context, record authRecord) (authRecord, error) {
	do := m.hostDoFunc()
	if do == nil {
		return record, errors.New("宿主 HTTP 通道不可用")
	}
	// 1. 按官方字段拼表单，客户端为公开客户端，无 client_secret。
	form := url.Values{}
	form.Set("grant_type", oauthRefreshGrantType)
	form.Set("refresh_token", record.RefreshToken)
	form.Set("client_id", oauthClientID)
	form.Set("scope", oauthScope)
	form.Set("audience", oauthAudience)
	region := orDefaultRegion(record.Region, config.DefaultRegion)
	reqCtx, cancel := context.WithTimeout(ctx, oauthRefreshTimeout)
	defer cancel()
	// 2. 请求令牌端点；请求体与响应体都不写入日志。
	resp, err := do(reqCtx, pluginapi.HTTPRequest{
		Method: http.MethodPost,
		URL:    oauthAccountOrigin(region) + "/oauth2/token",
		Headers: http.Header{
			"Content-Type": {"application/x-www-form-urlencoded"},
			"Accept":       {"application/json"},
		},
		Body: []byte(form.Encode()),
	})
	if err != nil {
		return record, errors.New("续期请求失败：无法连接账号站")
	}
	var token oauthTokenResponse
	if err := json.Unmarshal(resp.Body, &token); err != nil {
		return record, errors.New("续期响应格式无法解析")
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		if code := strings.TrimSpace(token.Error); code != "" {
			return record, fmt.Errorf("续期被上游拒绝（%s）", code)
		}
		return record, fmt.Errorf("续期失败（http %d）", resp.StatusCode)
	}
	// 3. 更新凭据：refresh_token 缺省时沿用旧值，到期时间按 expires_in 重算。
	refreshed := record
	refreshed.AccessToken = token.AccessToken
	if next := strings.TrimSpace(token.RefreshToken); next != "" {
		refreshed.RefreshToken = next
	}
	now := time.Now().UTC()
	refreshed.RefreshedAt = now.Format(time.RFC3339)
	if token.ExpiresIn > 0 {
		refreshed.ExpiresAt = now.Add(time.Duration(token.ExpiresIn) * time.Second).Format(time.RFC3339)
	} else {
		refreshed.ExpiresAt = ""
	}
	// 4. 写回宿主账号库，让新令牌重新被索引。
	if err := m.saveOAuthRecord(ctx, refreshed); err != nil {
		debugTrace("oauth refresh save failed id=%s err=%v", oauthRecordKey(refreshed), err)
	}
	return refreshed, nil
}

// saveOAuthRecord 通过宿主 AuthSave 写回续期后的凭据。
// [参数] ctx：调用上下文；record：续期后的凭据。
// [返回] 写入错误；凭据缺少 ID 或宿主桥不可用时返回错误。
func (m *Manager) saveOAuthRecord(ctx context.Context, record authRecord) error {
	id := strings.TrimSpace(record.ID)
	if id == "" {
		return errors.New("凭据缺少 id，无法写回")
	}
	if m.bridge == nil {
		return errors.New("宿主桥不可用")
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return errors.New("凭据序列化失败")
	}
	saveCtx, cancel := context.WithTimeout(ctx, registerRefreshTimeout)
	defer cancel()
	return m.bridge.AuthSave(saveCtx, pluginapi.HostAuthSaveRequest{Name: id + ".json", JSON: raw})
}
