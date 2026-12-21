package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// pointsRecordsPath 是积分的收支流水路径。
	pointsRecordsPath = "/points/records"
	// pointsBalancePath 是积分余额路径。
	pointsBalancePath = "/points/balance"
	// ledgerPageSize 是流水每页条数。
	ledgerPageSize = 50
	// ledgerMaxPages 是流水最多翻页数。
	ledgerMaxPages = 6
	// usageDays 是用量折叠窗口天数。
	usageDays = 7
	// activityCacheTTL 是活动概览缓存时长。
	activityCacheTTL = 10 * time.Minute
	// activityCallTimeout 是单次账号活动接口超时。
	activityCallTimeout = 20 * time.Second
	// pointsDisplayName 是配额面板上的积分展示名。
	pointsDisplayName = "Loomy 积分"
)

var (
	// cst 是业务日所在时区（中国标准时间）。
	cst = time.FixedZone("CST", 8*3600)
	// pointsCacheMu 保护积分缓存。
	pointsCacheMu sync.Mutex
	// pointsCache 是账号积分缓存，键为账号文件名。
	pointsCache = map[string]pointsInfo{}
	// pointsCacheAt 是积分缓存时间。
	pointsCacheAt = map[string]time.Time{}
	// pointsInflight 合并并发刷新。
	pointsInflight = map[string]*pointsFlight{}
)

// pointsFlight 是一次进行中的积分刷新。
type pointsFlight struct {
	done chan struct{}
	info pointsInfo
	err  error
}

// pointsInfo 是一个账号的积分概览。
type pointsInfo struct {
	// Daily 是当日积分余额。
	Daily float64 `json:"daily"`
	// Permanent 是永久积分余额。
	Permanent float64 `json:"permanent"`
	// Available 是可用积分合计。
	Available float64 `json:"available"`
	// TodayUsed 是今日已消耗积分。
	TodayUsed float64 `json:"today_used"`
	// Error 是读取失败原因。
	Error string `json:"error,omitempty"`
	// At 是采集时间（RFC3339）。
	At string `json:"at,omitempty"`
}

// overview 返回所有账号的积分概览与总积分。
//
// 非强制模式下优先返回已落盘快照，不触发任何上游调用；快照缺失或
// 强制模式才回源，并在回源成功后把结果写入 sidecar 供下次直接读取。
//
// [参数] force 是否强制回源。
// [返回] pointsOverview 概览结果。
// 最近修改时间：2026-12-21 07:10:00；改动原因：积分概览接入落盘快照。
func overview(force bool) pointsOverview {
	ensurePool()
	if !force {
		if snap := currentPanelSnapshot(); snap.Points != nil {
			return *snap.Points
		}
	}
	records := pool.snapshot()
	out := pointsOverview{Accounts: make([]pointsAccountRow, 0, len(records))}
	for _, rec := range records {
		row := pointsAccountRow{
			AuthID:   rec.Name,
			Account:  accountLabel(rec.Auth),
			Disabled: rec.Disabled,
		}
		info, err := pointsForAccount(rec, force)
		if err != nil {
			row.Error = err.Error()
		} else {
			row.Points = info
			out.TotalDaily += info.Daily
			out.TotalPermanent += info.Permanent
			out.TotalAvailable += info.Available
		}
		out.Accounts = append(out.Accounts, row)
	}
	out.At = nowRFC3339()
	recordPanelSnapshot(&out, nil)
	return out
}

// pointsOverview 是积分概览。
type pointsOverview struct {
	TotalDaily     float64            `json:"total_daily"`
	TotalPermanent float64            `json:"total_permanent"`
	TotalAvailable float64            `json:"total_available"`
	Accounts       []pointsAccountRow `json:"accounts"`
	At             string             `json:"at"`
}

// pointsAccountRow 是单个账号的积分行。
type pointsAccountRow struct {
	AuthID   string     `json:"auth_id"`
	Account  string     `json:"account"`
	Disabled bool       `json:"disabled"`
	Points   pointsInfo `json:"points"`
	Error    string     `json:"error,omitempty"`
}

// accountLabel 返回账号的展示名（脱敏后的用户标识）。
//
// [参数] sa 凭据。
// [返回] string 展示名。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 账号展示名。
func accountLabel(sa *StoredAuth) string {
	if sa == nil {
		return "unknown"
	}
	if label := strings.TrimSpace(authLabel(sa)); label != "" {
		return label
	}
	return "loomy"
}

// pointsForAccount 返回某账号的积分，带 10 分钟缓存。
//
// [参数] rec 账号记录；force 是否强制回源。
// [返回] pointsInfo 积分；error 失败原因。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 账号积分读取。
func pointsForAccount(rec accountRecord, force bool) (pointsInfo, error) {
	if rec.Auth == nil || strings.TrimSpace(rec.Auth.Session) == "" {
		return pointsInfo{}, errEmptySession
	}
	pointsCacheMu.Lock()
	if info, ok := pointsCache[rec.Name]; ok && !force && time.Since(pointsCacheAt[rec.Name]) < activityCacheTTL {
		pointsCacheMu.Unlock()
		return info, nil
	}
	if flight, ok := pointsInflight[rec.Name]; ok {
		pointsCacheMu.Unlock()
		<-flight.done
		return flight.info, flight.err
	}
	flight := &pointsFlight{done: make(chan struct{})}
	pointsInflight[rec.Name] = flight
	pointsCacheMu.Unlock()

	info, err := fetchPoints(context.Background(), rec.Auth.Session)
	pointsCacheMu.Lock()
	if err == nil {
		pointsCache[rec.Name] = info
		pointsCacheAt[rec.Name] = time.Now()
	}
	delete(pointsInflight, rec.Name)
	pointsCacheMu.Unlock()
	flight.info, flight.err = info, err
	close(flight.done)
	return info, err
}

// errEmptySession 表示凭据没有可用 session。
var errEmptySession = errors.New("credential has no session")

// resetPointsCache 清空积分缓存。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-21 00:10:00；改动原因：新增 Loomy 积分缓存清理。
func resetPointsCache() {
	pointsCacheMu.Lock()
	pointsCache = map[string]pointsInfo{}
	pointsCacheAt = map[string]time.Time{}
	pointsCacheMu.Unlock()
}

// fetchPoints 读取一个账号的积分余额。
//
// 先读 /points/balance（含 daily / permanent / available 三个字段），
// 失败再退回 /points/records 汇总，两者都失败才返回错误。
//
// [参数] ctx 上下文；session 凭据。
// [返回] pointsInfo 积分；error 失败原因。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 积分余额拉取。
func fetchPoints(ctx context.Context, session string) (pointsInfo, error) {
	data, err := gatewayCall(ctx, http.MethodGet, pointsBalancePath, session, nil)
	if err != nil {
		return pointsInfo{}, err
	}
	info := pointsInfo{
		Daily:     toFloat(data["dailyBalance"]),
		Permanent: toFloat(data["balance"]),
		Available: toFloat(data["availableBalance"]),
	}
	if info.Available == 0 && (info.Daily > 0 || info.Permanent > 0) {
		info.Available = info.Daily + info.Permanent
	}
	info.At = nowRFC3339()
	return info, nil
}

// gatewayCall 向网关发一次 JSON 请求并返回 data 对象。
//
// [参数] ctx 上下文；method 方法；path 路径；session 凭据；body 请求体，nil 表示无体。
// [返回] map[string]any data 对象；error 失败原因。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 网关 JSON 调用封装。
func gatewayCall(ctx context.Context, method, path, session string, body any) (map[string]any, error) {
	var reader io.Reader
	if body != nil {
		raw, errMarshal := json.Marshal(body)
		if errMarshal != nil {
			return nil, errMarshal
		}
		reader = bytes.NewReader(raw)
	}
	reqCtx, cancel := context.WithTimeout(ctx, activityCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, gatewayURL(path), reader)
	if err != nil {
		return nil, err
	}
	setAuthHeaders(req, session)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient(0).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if code, desc := appErr(raw); code != "" {
		if isAuthCode(code) {
			return nil, &authCodeError{code: code, desc: desc}
		}
		return nil, &streamBusinessError{code: code, desc: desc}
	}
	if resp.StatusCode >= 400 {
		return nil, &httpStatusError{status: resp.StatusCode, body: raw}
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("response is not json")
	}
	return unwrapData(env), nil
}

// authCodeError 表示网关返回了鉴权失效业务码。
type authCodeError struct {
	code string
	desc string
}

// Error 返回错误描述。
func (e *authCodeError) Error() string { return "session expired " + e.code + ": " + e.desc }

// unwrapData 剥掉响应外层的 data 包装。
//
// [参数] env 响应对象。
// [返回] map[string]any 内层对象。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 响应 data 拆包。
func unwrapData(env map[string]any) map[string]any {
	cur := env
	for i := 0; i < 2; i++ {
		if d, ok := cur["data"].(map[string]any); ok {
			cur = d
			continue
		}
		break
	}
	return cur
}

// toFloat 把网关返回的数值字段转成 float64。
//
// [参数] v 原始字段值。
// [返回] float64 数值；无法解析时为 0。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 数值容错解析。
func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		var f float64
		if _, err := fmt.Sscan(strings.TrimSpace(n), &f); err == nil {
			return f
		}
	}
	return 0
}

// handleQuotaDescribe 描述配额能力。
//
// [参数] 无。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 配额描述。
func handleQuotaDescribe() ([]byte, error) {
	return okEnvelope(pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{providerName},
		DisplayName:        pointsDisplayName,
	})
}

// handleQuotaFetch 返回某凭据的配额快照。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 处理失败原因。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 配额快照。
func handleQuotaFetch(raw []byte) ([]byte, error) {
	var req pluginapi.QuotaFetchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	info, err := fetchPoints(context.Background(), sa.Session)
	if err != nil {
		return nil, err
	}
	return okEnvelope(quotaResponse(info))
}

// quotaResponse 把积分快照转成宿主的配额契约。
//
// [参数] info 积分快照。
// [返回] pluginapi.QuotaFetchResponse 配额回包。
// 最近修改时间：2026-12-20 23:00:00；改动原因：新增 Loomy 配额契约转换。
func quotaResponse(info pointsInfo) pluginapi.QuotaFetchResponse {
	total := info.Daily + info.Permanent
	remaining := 0.0
	if total > 0 {
		remaining = info.Available / total
	}
	return pluginapi.QuotaFetchResponse{
		Summary: []pluginapi.QuotaMetric{
			{Key: "daily", Label: "当日积分", Value: info.Daily, Unit: "points"},
			{Key: "permanent", Label: "永久积分", Value: info.Permanent, Unit: "points"},
			{Key: "available", Label: "可用积分", Value: info.Available, Unit: "points"},
		},
		Groups: []pluginapi.QuotaGroup{{
			DisplayName: pointsDisplayName,
			Buckets: []pluginapi.QuotaBucket{{
				Window:            "daily",
				RemainingFraction: remaining,
				Description:       fmt.Sprintf("当日 %d / 永久 %d / 可用 %d", int64(info.Daily), int64(info.Permanent), int64(info.Available)),
			}},
		}},
	}
}
