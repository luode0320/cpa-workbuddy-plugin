# traework / workbuddy 令牌续期统一口径测试记录

时间：2026-12-14
关联实施：`doc/3-实施/2026-12-14_010000_traework-workbuddy令牌续期统一为8小时主动加24小时临期兜底_实施总览.md`

## 1. 本地门禁

命令：`python scripts/cgo-shim-build.py traework` / `python scripts/cgo-shim-build.py workbuddy`

| 插件 | build | vet | test |
|---|---|---|---|
| traework | PASS | PASS | PASS |
| workbuddy | PASS | PASS | PASS |

## 2. 新增/改写用例

| 用例 | 覆盖点 |
|---|---|
| TestNeedsKeepalive（改写） | 三条命中任一即刷：到期≤24h / 距上次续期≥8h / 从未续期过 |
| TestKeepaliveActiveIntervalBoundary | 距上次续期恰好 8h 必须续；7.5h 不得续 |
| TestKeepaliveActiveIntervalConfig | 默认 8h；配置覆盖为 4h；负值回落缺省 |
| TestMergeAuthDocKeepsRefreshedAt | mergeAuthDoc 保留 refreshedAt 与其它全部顶层键 |
| traework 补充 8 个用例 | 槽位去重、429 rate-limited 分类、跨天重试预算重置 |

## 3. 变异验证（3 项，全部被 KILLED）

| 变异 | 结果 |
|---|---|
| ① traework 去掉主动续期分支 | KILLED |
| ② traework 槽位退回按天去重 | KILLED |
| ③ workbuddy 去掉主动续期分支 | KILLED |

变异后均已复原，工作树回到干净状态（改动仅为本轮目标文件）。

## 4. 生产行为验证（2026-12-14 00:36–00:53 CST）

| 验证项 | 期望 | 实测 |
|---|---|---|
| traework 新槽位轮实际触发 | 00 点槽位跑一轮（改造前每天只跑 1 轮） | 00:37:36 触发，29 个账号：28 refreshed + 1 session-dead |
| traework refreshedAt 落盘 | 成功续期的账号顶层写入 RFC3339 时间戳 | 28/30 有值；顶层键 deviceId/disabled/expiredAt/failedCount/note/provider/refreshToken/refreshedAt 等完整保留 |
| workbuddy 手动保号刷新 | 强制全量刷新全部账号 | 00:52:16 POST /keepalive → 4 账号全部 status=refreshed |
| workbuddy refreshedAt 落盘 | 4 账号顶层写入 unix 秒 | 4/4 有值（2026-12-13T16:52:17Z）；顶层键 disabled/failed_count/logo/note/provider/success_count/type 完整保留 |
| 生效版本 | 宿主 metadata.version = 目标版本 | traework 1.0.7、workbuddy 1.2.1 |
| 新增配置项可见 | config_fields 含 keepalive_interval_hours | 两个插件均含该字段 |
| 续期间隔口径 | active_interval_hours = 8 | 两个插件均返回 8 |
| 调度点 | schedule = [0,4,8,12,16,20] | 两个插件一致 |
| 落盘二进制一致性 | 生产 .so sha256 = release zip 内 .so sha256 | traework b264c58f…1cae2fd、workbuddy 593a4925…51b61b1，均一致 |
| 容器未重启 | RestartCount=0 | RestartCount=0，StartedAt=2026-12-11T19:35:17Z |

## 5. 未覆盖项

- workbuddy 1.2.1 于 00:50:10 才加载，本轮尚未等到其下一个 4 小时槽位自动轮次；定时轮行为以代码门禁（keepaliveDue）+ 手动保号刷新链路验证为准。
- deveco 侧续期改造由 mvs_7124e1ed6f9444a6a5f501fa9efa9ad9 会话负责，其测试与发布证据不在本记录范围。

## 6. 生产复验（2026-12-14 20:45–21:00 CST：修复版被 08:30 重启抹掉后重装）

> 背景：1.0.8 / 1.2.2 于 02:23 / 02:24 热重载生效，但容器在 08:30 被 stop/start，宿主配置回落到旧版并把新二进制当孤儿删除，生产回退为 1.0.6 / 1.1.1。本节是重装后的复验证据。

| 验证项 | 期望 | 实测 |
|---|---|---|
| 回退机制（日志原证） | — | 08:30:42/43 `plugin loaded` traework **1.0.6**、workbuddy **1.1.1**；08:30:55 `old plugin file removed` traework 1.0.7/1.0.8、workbuddy 1.2.0/1.2.1/1.2.2 |
| traework 重装 | hot reload 生效 | install 返回 `installed`+`restart_required:false`；20:49:06 `hot reloaded active_version=1.0.8 retired_version=1.0.6` |
| workbuddy 重装 | hot reload 生效 | **首次 install 只落盘不加载**（无 hot reload 记录、`/keepalive/status` 仍为旧字段）；同版本二次 install 后 20:50:55 `hot reloaded active_version=1.2.2 retired_version=1.1.1` |
| 调度口径 | 8h 承诺 + 1h 判定 + 7h 阈值 | 两插件均 `active_interval_hours=8 / check_interval_hours=1 / refresh_threshold_hours=7 / requested_interval_hours=8` |
| traework 定时轮（非手动 force） | 命中检查点自动续期 | `last_run.when=2026-12-14T20:50:08+08:00`，29 账号：28 refreshed + 1 session-dead |
| workbuddy 定时轮（非手动 force） | 同上 | `last_run.when=2026-12-14T20:51:58+08:00`，2/2 refreshed |
| traework refreshedAt 落盘 | 成功续期账号顶层 RFC3339 | 28 个 = `2026-12-14T12:50:08~10Z`（session-dead 账号无该字段，符合 manual-toggle-only 策略） |
| workbuddy refreshedAt 落盘 | 顶层写入 | 2 个 = `2026-12-14T12:51:58Z`（此前该字段缺失的问题消除） |
| 落盘二进制一致性 | .so sha256 = release zip 内 .so | traework `c5a62cd617183e20aae2b54e7c4aed1458c5676313246c076bbeb4a15c561f02`、workbuddy `a94adf0016b9b6c3416a959c1d4e526b4688bbd9030efc5a9a71ad52a73c8b4d`，均一致 |
| 容器未重启 | RestartCount=0 且 StartedAt 不变 | `StartedAt=2026-12-14T00:30:42Z`、`RestartCount=0` |
| 版本元数据持久化 | 写入宿主 bind mount | 宿主 `config/config.yaml` mtime=20:48:54，且含 `traework-provider-v1.0.8` 版本元数据 |

**仍未闭环**：实际续期间隔 ≤8h 需要用「自动轮」的时间戳差值证明。基准为 12:50:08Z（traework）/ 12:51:58Z（workbuddy），阈值 7h → 下一轮自动续期应落在 **19:50Z–20:50Z（12-15 03:50–04:50 CST）**；届时以 `refreshedAt` 差值核对。本轮**未使用手动 force**，避免把人工时间戳当成自动间隔证据。容器若在此期间再次重启，取证需重新起算。
