# 6-review：deveco-provider 五项加固（账号续期 / 余额耗尽禁用 / 余额恢复 / 模型冷却 / 思考推理）风格回归

- 文档类型：代码风格一致性回归（6-review）
- 时间：2026-12-14 00:20
- 来源对象：`deveco/`（新增 18 个文件，修改 11 个文件）、`test/deveco/`（新增 9 个测试文件，修改 1 个）
- 结论：**STYLE: PASS**

本结论只覆盖代码风格、格式、位置、注释、日志、可读性与目录归位，**不判断业务正确性、需求覆盖或发布放行**。

## 检查范围

- 改动文件（39 个）：
  - 新增生产文件：`thinking_mode.go`（48）、`thinking_inject.go`（58）、`model_catalog_cache.go`（14）、`balance_guard.go`（120）、`balance_write.go`（165）、`host_bridge.go`（199）、`balance_loop.go`（90）、`balance_scan.go`（129）、`active_guard.go`（126）、`cooldown.go`（150）、`scheduler.go`（103）、`failure_class.go`（124）、`executor_cooldown.go`（73）、`renew_backoff.go`（109）、`renew_gate.go`（116）、`config_guard_accessors.go`（65）、`plugin_config_fields.go`（101）、`stream_frames.go`（129）
  - 修改生产文件：`auth_data.go`、`config.go`、`executor.go`、`login_setup.go`、`model_registry.go`、`models.go`、`plugin.go`、`registration.go`、`stream.go`、`upstream_decode.go`、`upstream_models.go`
  - 新增测试文件：`thinking_mode_test.go`、`thinking_inject_test.go`、`balance_guard_test.go`、`balance_loop_test.go`、`balance_write_test.go`、`cooldown_test.go`、`renew_backoff_test.go`、`renew_gate_test.go`、`scheduler_test.go`
  - 修改测试文件：`helper_test.go`
- 规则来源：`PROJECT_STYLE.md`、`code-style-consistency-rules`、`naming-rules`、`comment-rules`、`code-quality-rules`、`time-util-rules`、`golang-patterns`、`test-program-rules`、`code-generation-style-rules` 的 references
- 步骤推导：`code-style-consistency-rules/scripts/static_owner_router.py --root "D:/谷歌云盘/luode-skills"`（退出码 0，命中 STYLE-01/02/03/04/07/08/09 共 7 步；STYLE-05/06/10 本轮未在路由中出现）
- 全局反例库：`user-style-feedback-library.md` active 条目（STYLE-CASE-GO-001 禁吞 error、STYLE-CASE-GO-002 禁 iota、STYLE-CASE-GO-003 禁函数内 var(...) 分组、STYLE-CASE-ALL-001 禁匿名闭包、STYLE-CASE-ALL-002 禁泛型+高阶函数过度抽象）

## 风格证据

- `STYLE-01` 静态格式与编码一致性：39 个文件逐字节核验全部 UTF-8 无 BOM、纯 LF（`crlf=0`）、无尾随空白、无 U+FFFD 替换字符；`gofmt -l deveco/ test/deveco/` 无输出（本轮修正了 `test/deveco/balance_write_test.go:195` 与 `test/deveco/scheduler_test.go:26` 两处缩进对齐缺空格）。→ PASS
- `STYLE-02` 命名与符号引用一致：新增符号沿用既有前缀族划分能力域——`thinking*`（思考）、`balance*`（余额）、`modelCooldown*` / `isModelCoolingDown`（冷却）、`renew*`（续期退避）、`host*`（宿主桥接）；结构体与字段均为插件内部小写形态（`balanceGuardMarker` / `balanceWriteResult` / `pumpStreamParams` / `renewScheduleParams` / `balanceWriteParams` / `balanceEncodeParams` / `balanceSyncParams` / `hostAuthStatusParams`），与既有 `storedAuth` / `featureConfig` 同族；无同义不同名（`modelCooldownKey` 与 `renewBackoffKey` 分属不同键空间，注释已写明区分）。→ PASS
- `STYLE-03` 注释分层与定义位置：本轮新增与修改的函数全部带中文元信息（`[参数]` / `[返回]` / `最近修改时间：2026-12-13 19:30:00；改动原因：…`）；结构体字段一律一句话作用说明、未平摊函数格式；局部变量集中在函数开头声明；类型注释只写语义不写过程；`deveco/renew_gate.go` 原有的一处 U+FFFD 乱码（`返回退避窗口结束的刻`）已修为 `返回退避窗口结束的时刻`。既有 5 处元信息缺失（`auth_data.go:88` `isDevEcoAuthEntry`、`config.go` 的 `defaultFeatureConfig` / `currentConfig` / `loadConfig` / `modelExcluded`）经与 `HEAD` 版本逐字比对确认为 0.1.5 遗留、非本轮引入，未纳入本轮改动范围。→ PASS
- `STYLE-04` 函数签名与参数结构：本轮 6 处超阈值签名已全部收敛为结构体——`pumpStream`（4 参 → `pumpStreamParams`）、`nextRefreshAfterWithBackoff`（3 参 → `renewScheduleParams`）、`applyBalanceState`（3 参 → `balanceWriteParams`）、`encodeBalanceFields`（3 参 → `balanceEncodeParams`）、`syncAccountBalanceState`（3 参 → `balanceSyncParams`）、`setHostAuthDisabled`（3 参 → `hostAuthStatusParams`）；结构体字段命名遵循 `XxxParams` 口径且全部必填；复检后 `deveco/` 内剩余 3 参函数仅 `releaseUpstreamSession` 与 `buildLoginURL` 两处，经与 `HEAD` 逐字比对为 0.1.5 遗留、非本轮引入。→ PASS
- `STYLE-07` 接口契约与数据访问：本轮新增的宿主契约调用面全部按 v7.3.20 SDK 实际字段写：`pluginapi.SchedulerPickResponse{AuthID, Handled, Reject, RejectReason, RejectCode}`（未使用 v8 才有的 `ExcludeCandidates`）、`pluginapi.AuthRefreshResponse{Auth, NextRefreshAfter}`、`pluginapi.ConfigField{Name, Type, Description}`、`pluginapi.ThinkingSupport{Min, Max, Levels, DynamicAllowed, ZeroAllowed}`（未虚构 `BudgetTokens`）；管理 API 请求体字段名与宿主 handler 的 json tag 逐字一致（`name` / `auth_index` / `disabled`）；错误路径一律 `fmt.Errorf(... %w)` 包装上抛、无吞错；时间处理全部走 `time.Time` 与 `time.Duration`，未出现裸日期格式串或混用时区口径。→ PASS
- `STYLE-08` 语言与框架特异写法：本轮新增 18 个文件 `grep iota` 无命中、无函数内 `var (...)` 分组、无 `_, _ =` 吞 error、无 `context.TODO()`；`deveco/host_bridge.go` 原用 `go func()` 写外部变量 `resp`/`callErr` 再由主协程读，超时分支返回时 goroutine 可能仍在写，构成数据竞争——已按 `coze/cpa_disable_sync.go` 的对标写法改为带缓冲 channel 回传结果（`callResult` 结构体），`go test -race ./...` 退出码 0、无竞争报告。→ PASS
- `STYLE-09` 测试资产与编码前契约：9 个新增测试文件全部落在根 `test/deveco/`（package main）镜像目录，源码目录 `deveco/` 零 `*_test.go`；`scripts/cgo-shim-build.py deveco` 完成 build / vet / test 全绿（`all green (deveco)`）；生产 Linux 服务器以 `setpriv --reuid=65534 --regid=65534 --clear-groups`（nobody 身份）真实执行 **181 PASS / 0 FAIL / 0 SKIP**，退出码 0。→ PASS

## 本轮发现并修复的问题

1. **`deveco/renew_gate.go:56` 注释含 U+FFFD 替换字符**：`返回退避窗口结束的刻`（真实乱码，非终端显示问题）。已修为 `返回退避窗口结束的时刻`，全量字节级复查确认 `deveco/` 与 `test/deveco/` 已无替换字符。
2. **`deveco/host_bridge.go` 管理 API 调用存在数据竞争**：`go func()` 直接写外层 `resp` / `callErr` 变量，主协程在超时分支返回后 goroutine 可能仍在写同一变量。已改为带缓冲 channel 回传 `callResult`，与 `coze/cpa_disable_sync.go` 同构；`go test -race ./...` 通过。
3. **`deveco/config_accessors.go` 涨到 201 行超 200 行基线**：本轮新增 5 个守卫配置访问器挤入既有文件。已拆为同级 diamond 文件 `deveco/config_guard_accessors.go`（65 行），原文件回到 141 行。
4. **`deveco/stream.go` 涨到 213 行超 200 行基线**：本轮新增 `pumpStreamParams` 结构体导致越线。已把 SSE 分帧与清洗逻辑拆到 `deveco/stream_frames.go`（129 行），原文件降至 97 行。
5. **`deveco/plugin.go` 的 `pluginRegistration` 涨到 110 行超 80 行函数基线**：本轮新增 5 个 `ConfigField` 声明。已把配置项声明拆到 `deveco/plugin_config_fields.go`（101 行），`pluginRegistration` 回到 30 行。
6. **6 处函数参数超阈值**：`pumpStream`（4 参）、`nextRefreshAfterWithBackoff` / `applyBalanceState` / `encodeBalanceFields` / `syncAccountBalanceState` / `setHostAuthDisabled`（各 3 参）。全部收敛为 `XxxParams` 结构体，同步更新生产调用点与测试调用点。
7. **两处 gofmt 缩进对齐缺空格**：`test/deveco/balance_write_test.go:195`、`test/deveco/scheduler_test.go:26`。已 `gofmt -w` 修正，复检 `gofmt -l` 无输出。
8. **两处本轮制造的死代码**：`deveco/balance_guard.go` 的 `balanceGuardDisabledKey` 常量从未被引用；`deveco/host_bridge.go` 末尾的 `var _ = pluginapi.HostAuthSaveRequest{}` 占位符无实际作用（`hostAuthSaveJSON` 已在 `deveco/auth_file.go` 真实存在）。两处均已删除，并连带移除随之无用的 `pluginapi` import。

## 遗留问题（如实记录，不计入本轮结论）

1. **既有 5 处函数注释元信息缺失**：`deveco/auth_data.go:88` `isDevEcoAuthEntry`、`deveco/config.go` 的 `defaultFeatureConfig` / `currentConfig` / `loadConfig` / `modelExcluded`。经与 `HEAD` 版本逐字比对确认为 0.1.5 遗留、非本轮引入；本轮未扩大改动范围处理，留作后续独立清理。
2. **既有 2 处函数参数超阈值**：`deveco/executor.go:113` `releaseUpstreamSession`（3 参）、`deveco/login_setup.go:50` `buildLoginURL`（3 参）。同样经比对确认为 0.1.5 遗留、非本轮引入。
3. **`deveco/host_bridge.go` 199 行贴 200 行基线**：本轮 `setHostAuthDisabled` 收敛后该文件为 199 行，仍在基线内但余量仅 1 行；后续新增宿主桥接能力时需优先拆分。
4. **STYLE-05 / STYLE-06 / STYLE-10 本轮未在 owner 路由中出现**：本轮改动集中在 `deveco/` 单模块内部，`package-structure-rules` / `common-util-rules` / `micro-function-rules` 的触发信号未命中，未做对应步骤；不据「未命中」推断这三个维度已自动合规。

## 验证证据

- 本地：`python -X utf8 scripts/cgo-shim-build.py deveco` → `go build` / `go vet` / `go test` 全绿，退出码 0（`all green (deveco)`）。
- 竞态：`go test -race ./...` → `ok github.com/luode0320/cpa-workbuddy-plugin/deveco 1.102s`，退出码 0，无竞争报告。
- 生产 Linux（`cpa-server`，交叉编译 `GOOS=linux GOARCH=amd64` 后以 nobody 身份运行）：**181 PASS / 0 FAIL / 0 SKIP**，退出码 0。两个 Linux 专属权限用例（`TestWriteAuthFileAtomicKeepsOldFileWhenReplaceFails`、`TestWriteAuthFileAtomicKeepsOwnerOnlyPermission`）在 Windows 上跳过、在 Linux 上真实执行并通过。
- 变异验证（7 个变异体在生产 Linux 上以 nobody 身份执行）：`thinking-nested-key` / `balance-ignore-total` / `cooldown-no-clear-on-success` / `renew-gate-removed` / `renew-gate-never-blocks` / `scheduler-drops-model-check` / `scheduler-ignore-disabled` —— **7/7 全部 KILLED**。其中 `thinking-nested-key` 首轮 SURVIVED，定位为测试盲区（用例只断言 `thinking.type` 的值、不校验对象是否多出键），已补 `TestThinkingPayloadHasOnlyTypeKey` 断言 `thinking` 对象只含 `type` 一个键，重跑后该变异被杀死。


## 复审补记（2026-12-14，改动后重跑）

首轮 6-review 结论产出后，本轮又改了 2 个文件：`deveco/config.go`（余额轮询周期默认值从 600 秒改回 900 秒并补取值理由注释）与 `test/deveco/balance_loop_test.go`（新增 `TestBalanceCheckIntervalDefaultsTo900`）。按「改动后必须重跑风格回归」的口径，对这 2 个文件补跑了完整 6-review：

| 检查项 | 证据 | 结论 |
|---|---|---|
| 步骤路由 | `static_owner_router.py --root "D:/谷歌云盘/luode-skills" --changed "deveco/config.go,test/deveco/balance_loop_test.go"` → 退出码 0，命中 STYLE-01/02/03/04/07/08/09 共 7 步（与首轮一致） | — |
| STYLE-01 静态格式与编码一致性 | 两文件均 UTF-8 无 BOM、纯 LF（`crlf=0`）、无尾随空白、无 U+FFFD 替换字符、以换行结尾；`gofmt -l deveco/ test/deveco/` 无输出 | PASS |
| STYLE-02 命名与符号引用一致 | 新增用例名 `TestBalanceCheckIntervalDefaultsTo900` 与被测常量 `defaultBalanceCheckIntervalSecs`、访问器 `balanceCheckIntervalSeconds()` 语义一致；沿用同文件既有 `TestBalanceCheckIntervalRespectsMinimum` 的命名族 | PASS |
| STYLE-04 注释位置与元信息 | `config.go` 新增注释写在常量正上方并说明**为什么取 900 秒**（上游配额按小时窗口刷新，轮询更密不会更早发现额度变化、只会多打上游），未写成过程描述；测试用例注释同样先讲判据再讲行为 | PASS |
| STYLE-07 错误处理与时间口径 | 本次改动不涉及错误路径与时间格式化；`defaultBalanceCheckIntervalSecs` 与既有 `defaultModelCacheSecs` / `defaultRequestTimeoutSecs` 同为包级 `time.Duration` 秒数常量写法，未引入裸数字口径 | PASS |
| STYLE-08 语言与框架特异写法 | 两文件无 `iota`、无函数内 `var (...)` 分组、无吞 error、无 `context.TODO()`；`config.go:87` 的 `var (` 是**包级**变量分组，不属于「函数内 var(...) 分组」禁项 | PASS |
| STYLE-09 测试资产与编码前契约 | 新增用例仍落在根 `test/deveco/` 镜像目录（package main），`deveco/` 目录零 `*_test.go`；`scripts/cgo-shim-build.py deveco` 全绿（`all green (deveco)`，退出码 0）；生产 Linux 以 nobody 身份真实执行 **181 PASS / 0 FAIL / 0 SKIP**，退出码 0；7 个变异体重跑仍 **7/7 KILLED** | PASS |

复审结论：**STYLE: PASS**（维持首轮结论）。

## 负向边界

本轮 6-review 只判断写法、位置、格式、注释与既有习惯一致性，不判断五项能力的业务正确性、不重新验需求覆盖、不替代真实功能测试、不作发布放行结论。业务结论见 `doc/5-tests/` 本轮测试记录与 `doc/3-实施/` 实施总览。