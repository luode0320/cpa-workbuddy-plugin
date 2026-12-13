// account_key.go 收敛「账号标识」在全插件范围内的唯一口径。
//
// 为什么需要这个文件（2026-12-13 退役写盘禁用时暴露出的真实缺陷）：
// 同一个账号在插件里会以三种形态出现——
//   - f.ID / c.ID：宿主 auth.ID，形如 "workbuddy-<uid>.json"，路由侧（调度、
//     换号、面板、慢速与轮换观测）全部以它为键；
//   - Account.UID：形如 "<uid>"，是账号在文件命名与插件内部的稳定身份；
//   - Auth.AccessToken：凭据令牌，既不是账号标识也不是稳定键。
//
// 退役前失败记账用 AccessToken 当键，而路由判据用 f.ID。两者归一化后完全
// 对不上（令牌既不含 workbuddy- 前缀也不是 uid），后果有两类：
//  1. 冷却与永久封禁记在了一个路由侧永远查不到的键上——判据形同虚设；
//  2. 令牌明文被写进 sidecar 文件与日志，违反凭据红线。
//
// 本文件确立口径：所有账号级状态（失败冷却、永久封禁、轮换、慢速）一律以
// 「归一化后的 UID」为键。宿主 f.ID（workbuddy-<uid>.json）归一化后正好等于
// UID，因此同一账号无论从哪条路径进来，落到状态表里的键都相同。
//
// 令牌形态被显式拒绝：它既不能稳定标识账号（刷新即变），也不该落盘。
// 遇到只有令牌的场景，正确做法是用 Account.UID 兜底；UID 也拿不到时
// 直接放弃这一次记账，而不是把凭据写进状态表。
//
// 最近修改时间：2026-12-13；改动原因：新增，收敛账号标识口径并切断令牌入键。
package main

import "strings"

// accountKeyLooksLikeToken 判定一个标识是否疑似 access token 形态。
//
// 判定依据：JWT 形态（含两段以上以 "." 分隔的段）或是长度明显超过账号 UID
// 的长随机串。workbuddy 的 UID 是 32 位十六进制，宿主 f.ID 是
// "workbuddy-<uid>.json"，两者都不会命中下面的形态。
//
// [参数] s：待判定的标识。
// [返回] true 表示该标识疑似凭据令牌，不得作为账号键使用。
// 最近修改时间：2026-12-13；改动原因：新增。
func accountKeyLooksLikeToken(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	// JWT 形态：header.payload.signature。
	if strings.Count(s, ".") >= 2 {
		return true
	}
	// UID 是 32 位十六进制；超过这个长度且不像文件名时按令牌处理。
	if len(s) > 40 && !strings.HasSuffix(strings.ToLower(s), ".json") {
		return true
	}
	return false
}

// accountKeyAllowed 判定一个标识能否作为账号键写入状态表。
//
// 令牌形态一律拒绝：状态表会被落盘（sidecar）或打进日志，凭据明文不该
// 出现在那里；而令牌刷新即变，天然不是稳定键。
//
// [参数] key：候选账号键。
// [返回] true 表示该键可以写入账号级状态表。
// 最近修改时间：2026-12-13；改动原因：新增。
func accountKeyAllowed(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	return !accountKeyLooksLikeToken(key)
}

// accountKeyFromStoredAuth 从凭据快照推导账号键。
//
// 取值顺序只有一条：Account.UID。它是账号在文件命名、宿主列表与插件内部
// 共用的稳定身份，且归一化后与宿主 f.ID（workbuddy-<uid>.json）完全相同。
//
// 刻意不从 AccessToken 推导：令牌既不稳定（刷新即变）又会明文落进 sidecar
// 与日志。UID 拿不到时返回空串，调用方据此放弃这一次记账。
//
// [参数] sa：凭据快照，允许为 nil。
// [返回] 归一化后的账号键；无法确定时返回空串。
// 最近修改时间：2026-12-13；改动原因：新增。
func accountKeyFromStoredAuth(sa *storedAuth) string {
	if sa == nil {
		return ""
	}
	uid := normalizeFailoverKey(sa.Account.UID)
	if !accountKeyAllowed(uid) {
		return ""
	}
	return uid
}

// accountKeyFromHostID 从宿主给的 auth.ID 推导账号键。
//
// 宿主 auth.ID 形如 "workbuddy-<uid>.json"（见宿主 auth_provider.go 的
// authIDForPath：返回相对 authDir 的文件路径），归一化后正好是 uid。
// 若宿主传入的是令牌形态（理论上不会），直接拒绝。
//
// [参数] hostID：宿主给的 auth.ID。
// [返回] 归一化后的账号键；无法确定时返回空串。
// 最近修改时间：2026-12-13；改动原因：新增。
func accountKeyFromHostID(hostID string) string {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return ""
	}
	key := normalizeFailoverKey(hostID)
	if !accountKeyAllowed(key) {
		return ""
	}
	return key
}
