package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// legacyAuthMigrationTimeout 限定一次存量凭据迁移的总时长。
const legacyAuthMigrationTimeout = 30 * time.Second

// 本文件负责把存量凭据文件里的旧 provider 名迁移到当前 ProviderID。
//
// 背景：宿主 internal/watcher/synthesizer/file.go 的 synthesizeFileAuths 只按
// 凭据文件的 type 字段决定把记录交给哪个插件解析，插件 <= 0.2.19 写入的 type
// 是 LegacyProviderID（"minimax"）。插件改名为 ProviderID（"minimax-oauth"）后，
// 宿主内存里这些账号的 Provider 仍停在旧名：热重载只会对已有 auth 对象重新
// 注册 executor 与模型，不会重新解析磁盘文件，于是
//   - internal/pluginhost/adapters.go 的 ModelsForAuth 按
//     normalizeProviderID(auth.Provider) 匹配插件标识符 → 不匹配 → 无模型注册；
//   - sdk/cliproxy/service_executors.go 的候选 provider 判定同样不命中 →
//     请求不会路由到本插件 executor。
// 表现就是管理面板里账号还在，但模型列表空、推理请求报 unknown provider。

// startLegacyAuthMigration 在后台执行一次存量凭据迁移。
//
// 之所以放在后台而不是注册流程里同步执行：迁移要经宿主 host.auth.save 回调，
// 而该回调会重新走 ParseAuths（再次进入本插件）并触发模型重注册；在宿主仍在
// 等待本次 plugin.register 返回时同步执行，等于在宿主持锁路径上反向回调它。
//
// [参数] 无
// [返回] 无
func (m *Manager) startLegacyAuthMigration() {
	if m.bridge == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil && m.bridge != nil {
				_ = m.bridge.Log("error", "legacy auth migration panicked", nil)
			}
		}()
		ctx, cancel := context.WithTimeout(m.workContext(), legacyAuthMigrationTimeout)
		defer cancel()
		entries, err := m.bridge.AuthList(ctx)
		if err != nil {
			debugTrace("legacy provider migration list failed err=%v", err)
			return
		}
		m.migrateLegacyAuthProviders(ctx, entries)
	}()
}

// migrateLegacyAuthProviders 逐条把旧 provider 名的凭据迁移到当前 ProviderID。
// [参数] ctx：调用上下文；entries：宿主报告的账号条目。
// [返回] 无；单条失败只记调试日志，不影响其余账号。
// 最近修改时间：2026-12-12 21:10:00；改动原因：新增，修复改名后存量账号不注册模型。
func (m *Manager) migrateLegacyAuthProviders(ctx context.Context, entries []pluginapi.HostAuthFileEntry) {
	if m.bridge == nil {
		return
	}
	for _, entry := range entries {
		// 1. 只处理有真实磁盘文件的账号；runtime-only 条目没有可改写的文件。
		if entry.RuntimeOnly || !filepath.IsAbs(entry.Path) {
			continue
		}
		// 2. 只处理旧 provider 名；已是当前 ProviderID 或其他插件的记录一律跳过。
		if entry.Type != LegacyProviderID && entry.Provider != LegacyProviderID {
			continue
		}
		if err := m.migrateLegacyAuthFile(ctx, entry); err != nil {
			debugTrace("legacy provider migration failed auth_index=%s err=%v", entry.AuthIndex, err)
		}
	}
}

// migrateLegacyAuthFile 把一个凭据文件的 type 字段改成当前 ProviderID。
//
// 改写走宿主的 host.auth.save 回调而不是直接写盘：宿主 saveAuthFile 会重新
// ParseAuths、落盘、upsertAuthRecordsForPath（同路径旧 auth 先 Remove 再
// Register）并触发 postAuthPersistHook → handleAuthUpdate，从而重新注册模型与
// executor。这是唯一不需要重启容器就能让改名生效的正规通道。
//
// [参数] ctx：调用上下文；entry：待迁移账号条目。
// [返回] 迁移错误；文件不是合法 JSON 或文件名不可用时返回错误且不改写。
func (m *Manager) migrateLegacyAuthFile(ctx context.Context, entry pluginapi.HostAuthFileEntry) error {
	// 1. 用真实文件名作为保存目标，避免宿主在凭据目录里另建一个同名新文件。
	name := filepath.Base(entry.Path)
	if !strings.EqualFold(filepath.Ext(name), ".json") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("credential file name is not usable")
	}
	raw, err := os.ReadFile(entry.Path)
	if err != nil {
		return fmt.Errorf("read credential failed")
	}
	// 2. 用 map 承载原始字段，只替换 type，令牌、id、label、region 等原样保留。
	var record map[string]any
	if json.Unmarshal(raw, &record) != nil {
		return fmt.Errorf("credential is not valid JSON")
	}
	if record["type"] == ProviderID {
		return nil // 已被迁移过，保持幂等。
	}
	record["type"] = ProviderID
	updated, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode credential failed")
	}
	if err := m.bridge.AuthSave(ctx, pluginapi.HostAuthSaveRequest{Name: name, JSON: updated}); err != nil {
		return err
	}
	debugTrace("legacy provider migrated auth_index=%s file=%s", entry.AuthIndex, name)
	return nil
}
