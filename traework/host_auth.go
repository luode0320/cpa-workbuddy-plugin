// host_auth.go wraps the host's auth-store RPC (host.auth.list / get /
// get_bundle). These are the only paths the plugin uses to read auth files;
// writes go through hostAuthPersist / hostAuthSaveJSON in authfile.go.
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// rpcHostAuthListResponse mirrors the host's host.auth.list envelope result.
type rpcHostAuthListResponse struct {
	Files []pluginapi.HostAuthFileEntry `json:"files"`
}

type rpcHostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

// hostAuthListAll 返回宿主认证目录里的全部条目，不做任何前缀过滤。
//
// 只供 legacy 单文件迁移（legacy_auth_migrate.go）使用：它必须能看见
// legacy 名 traework.json，而该名称恰好不匹配 traework- 前缀，会被常规
// 枚举漏掉。除此之外的调用方一律走 hostAuthList，避免把其它插件的认证
// 纳入本插件的面板与调度。
//
// [返回]
//   - []pluginapi.HostAuthFileEntry: 宿主返回的全部认证文件条目；error: RPC 失败
func hostAuthListAll() ([]pluginapi.HostAuthFileEntry, error) {
	raw, err := hostCall(pluginabi.MethodHostAuthList, nil)
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		return nil, fmt.Errorf("host.auth.list: bad envelope")
	}
	var resp rpcHostAuthListResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		return nil, err
	}
	return resp.Files, nil
}

// hostAuthList returns all traework credentials known to the host.
//
// [参数]
//   - 无
//
// [返回]
//   - []pluginapi.HostAuthFileEntry: 文件名带 traework- 前缀的条目；error: RPC 失败
//
// 最近修改时间：2026-11-08；改动原因：改为复用 hostAuthListAll 再过滤，行为不变。
func hostAuthList() ([]pluginapi.HostAuthFileEntry, error) {
	files, err := hostAuthListAll()
	if err != nil {
		return nil, err
	}
	// Filter by filename prefix, NOT by Type/Provider: many existing auth
	// files on disk don't carry a "type"/"provider" field, and the prefix is
	// the only reliable cross-version discriminator.
	out := make([]pluginapi.HostAuthFileEntry, 0, len(files))
	// Disk files are named traework-<uid>.json (authFilePrefix), NOT
	// providerName+"-" — filtering by "traework-provider-" hid every
	// imported credential from the panel (accounts always empty).
	prefix := authFilePrefix
	for _, f := range files {
		if strings.HasPrefix(strings.ToLower(f.Name), prefix) {
			out = append(out, f)
		}
	}
	return out, nil
}

// hostAuthGetFn 是凭据读取的包级测试接缝：生产指向真实 host RPC，单测替换
// 为内存假宿主。续期链路（keepalive.go）依赖这个接缝才能在不碰宿主的情况下
// 验证「手动强制刷新」等行为。
// 最近修改时间：2026-12-14 03:40:00；改动原因：新增，为续期链路补测试接缝。
var hostAuthGetFn = hostAuthGet

// hostAuthGet fetches the parsed credential for one auth index.
func hostAuthGet(authIndex string) (*traeAuth, error) {
	phys, err := hostAuthGetPhysical(authIndex)
	if err != nil {
		return nil, err
	}
	return parseTraeAuth(phys.JSON)
}

// hostAuthGetBundle is one host.auth.get for both the parsed credential and
// the physical metadata (avoids a double RPC in the dashboard).
//
// 走 hostAuthGetPhysicalFn 而不是直接调 hostAuthGetPhysical：面板行构建是唯一
// 需要「同一份假宿主同时提供列表与物理文档」的链路，没有注入点就没有任何
// 单测能覆盖行字段（见 panel_rotation_badge_test.go）。
func hostAuthGetBundle(authIndex string) (*traeAuth, *hostAuthPhysical, error) {
	phys, err := hostAuthGetPhysicalFn(authIndex)
	if err != nil {
		return nil, nil, err
	}
	a, err := parseTraeAuth(phys.JSON)
	if err != nil {
		return nil, phys, err
	}
	return a, phys, nil
}

// waitAuthDisabledState polls host.auth.list until the account's in-memory
// disabled state matches want. The host applies direct file writes through its
// async file watcher, so a toggle must confirm the new state before the panel
// reloads — otherwise the dashboard reads the stale pre-write memory state.
//
// 禁用的确认尤其重要：写盘成功但宿主没吸收 = 「写了就算禁了」的静默失效，
// 请求仍会被路由到这个已知坏号。
//
// [参数] authIndex：宿主 auth_index；want：期望的 disabled 状态；timeout：最长等待。
// [返回] true 表示宿主内存状态已与期望一致。
// 最近修改时间：2026-10-22；改动原因：新增，供禁用探活机制确认写盘已被宿主吸收。
func waitAuthDisabledState(authIndex string, want bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		files, err := hostAuthList()
		if err == nil {
			for _, f := range files {
				if f.AuthIndex != authIndex {
					continue
				}
				if f.Disabled == want {
					return true
				}
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// hostAuthListFn 是 zip 导出链路的账号枚举测试接缝：生产指向真实 host RPC，
// 单测替换为内存桩，避免为可测性改动既有调用方。
// 物理文件读取复用 failover_disable.go 已有的 hostAuthGetPhysicalFn。
var hostAuthListFn = hostAuthList
