package plugin

import (
	"context"
	"strings"
)

// persistPanelSnapshotForLive 按宿主当前账号清单落盘面板快照。
//
// 为什么不能用 nil 表示「不剔除」：nil 会让已删除账号的旧条目被写回磁盘，
// sidecar 里就会残留宿主早已不存在的孤儿键（2026-12-13 生产观察到 1 个孤儿键）。
// 取不到账号清单时宁可跳过本次落盘，也不退回无过滤写入。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13 20:15:00；改动原因：新增，面板写盘统一按 live 集合过滤。
func (m *Manager) persistPanelSnapshotForLive() {
	ctx, cancel := context.WithTimeout(m.workContext(), panelSnapshotListTimeout)
	defer cancel()
	entries, err := m.minimaxAuthEntries(ctx)
	if err != nil {
		// 取不到账号清单时跳过落盘：宁可不写，也不写回已删除账号的旧条目。
		debugTrace("panel persist skipped list failed err=%v", err)
		return
	}
	live := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if index := strings.TrimSpace(entry.AuthIndex); index != "" {
			live[index] = struct{}{}
		}
	}
	if err := persistPanelSnapshot(live); err != nil {
		debugTrace("panel persist failed err=%v", err)
	}
}
