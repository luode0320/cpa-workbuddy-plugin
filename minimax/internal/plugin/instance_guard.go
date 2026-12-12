// instance_guard.go 让热重载后的旧插件实例自行退出常驻循环。
//
// 宿主热重载只把旧 .so 记入 retired 列表、不调用 plugin_shutdown，旧实例的
// goroutine 会一直跑到进程结束。若多代实例同时写凭据文件，同一账号会被反复
// 禁用/恢复，最后写入者获胜，账号池持续震荡。机制照搬 workbuddy 的已验证方案：
// tmpfs 标记文件登记「纳秒36进制-pid」，循环每轮比对，死进程标记由新实例接管。
// 标记文件名按插件区分，避免与 workbuddy / traework 互相顶掉。
//
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，防止积分扫描跨代误写。
package plugin

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// instanceGuardOnce 保证本进程只登记一次。
	instanceGuardOnce sync.Once
	// instanceGuardID 是本实例的唯一标识。
	instanceGuardID string
	// instanceMarkerPath 是标记文件路径；单测可替换为临时路径，避免碰生产实例。
	instanceMarkerPath = filepath.Join(os.TempDir(), "cpa-minimax-provider-instance")
)

// ClaimPluginInstance 供 main 包在 init 阶段登记实例所有权。
// 包装非导出的 claimPluginInstance，保持守卫逻辑在本包内收敛。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，跨包登记入口。
func ClaimPluginInstance() {
	claimPluginInstance()
}

// pluginInstancePath 返回本插件的实例所有权标记文件路径。
// [返回] 标记文件的绝对路径。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func pluginInstancePath() string {
	return instanceMarkerPath
}

// claimPluginInstance 把本实例登记为当前活跃实例。
// [返回] 无。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增，登记前先判孤儿标记。
func claimPluginInstance() {
	instanceGuardOnce.Do(func() {
		instanceGuardID = strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid())
		if owner, err := os.ReadFile(pluginInstancePath()); err == nil && orphanOwnerMarker(string(owner)) {
			log.Printf("[minimax] taking over orphan instance marker (previous %s no longer alive)", strings.TrimSpace(string(owner)))
		}
		if err := os.WriteFile(pluginInstancePath(), []byte(instanceGuardID), 0o644); err != nil {
			log.Printf("[minimax] write instance marker failed: %v", err)
		}
	})
}

// orphanOwnerMarker 判断标记内容是否属于「已退出进程留下的孤儿标记」。
// 只有能明确解出 pid、且该进程确实已不存在时才认定为孤儿；内容存在但解析不出
// pid 的标记一律按「可能是更新实例」处理，宁可多停一个循环，也不让未知来源的
// 标记失去历史守卫语义。
// [参数] owner：标记文件的原始内容。
// [返回] true 表示标记所有者进程已不存在，本实例应当接管。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func orphanOwnerMarker(owner string) bool {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return true
	}
	idx := strings.LastIndex(owner, "-")
	if idx < 0 || idx == len(owner)-1 {
		return false
	}
	pid, err := strconv.Atoi(owner[idx+1:])
	if err != nil || pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return false
	}
	return !processAlive(pid)
}

// pluginInstanceSuperseded 报告本实例是否已被更新实例取代。
// [返回] true 表示应停止常驻循环。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func pluginInstanceSuperseded() bool {
	claimPluginInstance()
	raw, err := os.ReadFile(pluginInstancePath())
	if err != nil {
		return false
	}
	owner := strings.TrimSpace(string(raw))
	if owner == instanceGuardID {
		return false
	}
	if orphanOwnerMarker(owner) {
		if err := os.WriteFile(pluginInstancePath(), []byte(instanceGuardID), 0o644); err != nil {
			log.Printf("[minimax] take over orphan marker failed: %v", err)
		}
		return false
	}
	return true
}

// retireIfSuperseded 是常驻循环的统一实例守卫闸门。
// [参数] loop：循环名，仅用于停止日志定位。
// [返回] true 表示本实例已被取代，调用方必须立即 return。
// 最近修改时间：2026-12-13 04:00:00；改动原因：新增。
func retireIfSuperseded(loop string) bool {
	if !pluginInstanceSuperseded() {
		return false
	}
	log.Printf("[minimax] %s stopped: superseded by newer instance", loop)
	return true
}
