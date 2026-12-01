# Changelog

## 0.3.0 (2026-11-29)

### Refactor - 移除费用统计，面板聚焦 Token 用量

- 背景: 费用链路依赖本地价格簿与汇率换算，价格簿需随上游模型目录手工同步、易与真实计费脱节，反而给使用者制造「精确费用」的错觉；Token 用量本身可由上报数据直接算出，无需维护价格表。
- 改动: 删除 `cost.go` / `pricing.go` / `exchange_rate.go` / `modelsdev.go` 四个文件；下线 `/costs`、`/prices`、`/prices/sync`、`/exchange-rate` 全部资源与写路由；请求日志不再计算 `estimated_cost`、`price_source` 字段；面板移除「总费用」卡片、「估算费用/价格来源」两列、货币切换按钮与模型价格弹窗；4 个语言包从 288 个 key 收到 188 个（删 100 个定价/货币专属文案，同时按新列数重写 CSV 表头）。
- 语义: 请求日志的 CSV 导出从 25 列缩为 17 列（只去费用列，其余字段与顺序不变）；已存在的价格簿数据留在旧备份里不再读写，回滚旧版本时可继续使用；`/stats`、`/stats/groups`、`/requests`、`/preferences` 与备份/恢复行为完全不变。
- 验证: `cgo-shim-build.py` build+vet+test 全绿；新增 `TestBothDashboardVariantsDropCostUI`（两个渲染变体都不含任何费用标记，且 Token 卡片/请求表仍在）与 `TestCSVHeaderMatchesExportedColumns`（4 个语言包的表头列数必须等于导出列数 17 且不含费用字样）；对删除后的前端做无头 Chrome 加载，full 模式零控制台错误。

## 0.2.9 (2026-11-27)

### Fix - 插件自限内存上限并错峰启动，抑制容器 OOM

- 背景: 每个 CPA 插件以 `-buildmode=c-shared` 编译、各自链接一份完整 Go runtime，宿主的 `GOMEMLIMIT` 会被每个 runtime 独立读取，形不成整进程总预算；容器内存上限才是唯一硬约束。启动与批量高峰时多个 runtime 同时扩张，整进程会被 OOM 杀掉（生产实测：启动 23 秒内被 OOM，稳态仅 476MB）。
- 改动: 新增 `memory_limit.go`——插件 `init()` 里 `debug.SetMemoryLimit` 给自身堆设独立软上限（默认 128MiB，可用 `CPA_PLUGIN_MEMORY_LIMIT_MB` 覆盖），并提供 `goAfterStartupJitter` / `waitStartupJitter` 两个启动错峰助手（随机 0~3s）。feed 导入循环改为错峰启动。
- 语义: 软上限只作用于本插件自己的 runtime，超限只触发本插件 GC，不影响宿主与其它插件；错峰只推迟后台循环的首轮启动，不改变任何周期与业务语义；需要「停止即返回」的循环（doubao 续期、通知类）用 ctx 感知等待，不受睡眠影响。
- 验证: `cgo-shim-build.py` build+vet+test 全绿；新增 `memory_limit_test.go` 覆盖「默认/覆盖/非法值回落」「runtime 实际生效上限」「错峰后确实执行」「取消时立即返回」四类断言。
