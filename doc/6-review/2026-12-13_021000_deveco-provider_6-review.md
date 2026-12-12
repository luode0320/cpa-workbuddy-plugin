# 6-review：deveco-provider 插件本地测试与缺陷修复风格回归

- 文档类型：代码风格一致性回归（6-review）
- 时间：2026-12-13 03:15
- 来源对象：`deveco/`（38 个 .go + panel.html，本轮新增 `active_ping.go`，修改 `stream.go` / `host_nocgo.go` / `upstream.go` / `executor.go` / `management_actions.go`）、`test/deveco/`（7 个测试文件）、`.github/workflows/build.yml`、`scripts/deveco_login_probe.py`、`.gitignore`
- 结论：**STYLE: PASS**

本结论只覆盖代码风格、格式、位置、注释、日志、可读性与目录归位，**不判断业务正确性、需求覆盖或发布放行**。

## 检查范围

- 改动文件：deveco/ 下 38 个 .go 与 panel.html、test/deveco/ 下 7 个测试文件、build.yml、deveco_login_probe.py、.gitignore
- 规则来源：`PROJECT_STYLE.md`、`code-style-consistency-rules`、`naming-rules`、`comment-rules`、`code-quality-rules`、`golang-patterns`、`code-generation-style-rules` 的 references
- 全局反例库：`user-style-feedback-library.md` active 条目（重点规避 STYLE-CASE-GO-001 禁吞 error、STYLE-CASE-GO-002 禁 iota、STYLE-CASE-GO-003 禁函数内 var(...) 分组、STYLE-CASE-ALL-001 禁匿名闭包、STYLE-CASE-ALL-002 禁泛型+高阶函数过度抽象）

## 风格证据

- `STYLE-01` 静态格式与编码一致性：38 个 .go 全部 UTF-8、`gofmt -l` 无输出、`grep __BT__` 清零；行数全部 ≤200（最大 `stream.go` 195 行，总 4231 行），符合 AGENTS.md 单文件 ≤200 行基线；测试文件 7 个均为 LF/UTF-8，通过 shim 复制执行。→ PASS
- `STYLE-02` 命名与符号引用一致：新增符号 `sendActivePing` / `firstStreamOutput` / `streamChunkContent` / `releaseUpstreamSession` / `modelFromStreamBody` 与既有一致，全部小驼峰归属本能力；HTTP 头 `x-deveco-*` 与上游协议逐字一致；auth 文件前缀 `deveco-` 与 provider id `deveco-provider` 解耦命名，见 `authFilePrefix`。→ PASS
- `STYLE-03` 注释分层与定义位置：158 个函数中 132 个带中文 `[参数]` / `[返回]` / `最近修改时间` / `改动原因` 元信息（其余为无参 getter、测试函数或纯入口），`PROJECT_STYLE.md` 元信息口径一致；注释紧贴被说明对象，无模型字段上方多行机制块注释、无配置项上方多行过程注释。→ PASS
- `STYLE-04` 函数签名与参数结构：新增函数签名最小必要——`sendActivePing(sa, model)`、`firstStreamOutput(stream io.Reader)`、`releaseUpstreamSession(upstream, sa, model)`；`doJSON` 用 `jsonRequest` 收拢 5 参数，`exchangeJWTToken` 收敛单返回 `*storedAuth`；无可变参数、无单实现接口、无参数结构体过度抽象。→ PASS
- `STYLE-07` 接口契约与数据访问：登录走宿主 `pluginapi.AuthLoginStartResponse` / `AuthLoginPollResponse` 既有契约；落盘经 `host.auth.save` 单一通道，不双写物理文件；模型走 `model.static` / `for_auth` 注册契约；凭据读取只走 `req.StorageJSON`；无新增数据访问路径。→ PASS
- `STYLE-08` 语言与框架特异写法：`grep iota` 无命中；6 处 `var (` 全部位于顶层（`callback_port.go:14` / `config.go:68` / `dashboard.go:43` / `errors.go:5` / `models.go:40` / `upstream_chat.go:26`），无函数内 var 分组；`_, _ =` / `_ =` 均为 HTTP 响应写入、资源关闭、可选 JSON 解析等合理忽略，非吞 error；无匿名闭包堆积、无泛型+高阶函数过度抽象。→ PASS
- `STYLE-09` 测试资产与编码前契约：7 个测试文件共 56 个用例，全部位于根 `test/deveco/`（package main），源码目录零 `*_test.go`，由 shim 镜像复制执行；哨兵测试验证镜像真实进入编译后删除；`go build` / `go vet` / `go test` 全绿；生产代码无测试专用分支与环境开关。→ PASS
- `STYLE-脱敏` 日志与错误：`fingerprint()` 只输出 sha256 前 12 位，`truncate()` 限制正文长度；测试记录全程未回显凭据原值；`error` 文案不带 token / secret。→ PASS

## 跟随依据

- 测试落点遵循用户级 test-program-rules / 项目 AGENTS.md 强制：源码目录禁测试文件，测试统一放根 `test/deveco/`，与仓库 18 插件惯例一致。
- 探活改流式首包即停：跟随项目 skill `project-cpa-workbuddy-plugin-sse-and-ping-optimization-rules` 强制口径（`/test-active` 走 `stream:true, max_tokens:1` 并在首个有效帧返回 + 业务错误帧拦截）。
- 移除 `http.Client.Timeout`、改 transport 连接级超时 + 调用点 context：避免客户端级超时截断流式响应体，符合 Go HTTP 流式惯例。
- 新增 `active_ping.go` 单文件承载探活链路，不改 `management_actions.go` 既有职责边界，符合「一个同级目录只含一种业务」与手术式改动。
- 测试文件 newline 用 LF、UTF-8 无 BOM，跟随仓库 Go 源码常见落盘形态；`.github/workflows/build.yml` 保持既有 UTF-8 + CRLF（679 行），未批量转换。

## 发现位置与处理

1. **`config_models_test.go` 大小写断言写反（本轮测试暴露，已修正）**：错误信息写 `must be case-insensitive`，断言却期望小写不被排除；生产 `modelExcluded` 明确用 `strings.ToLower` 归一化，语义正确，故只修测试断言，不动生产代码，重跑 shim 全绿。
2. **测试污染自动扫描工具受限（如实记录，非风控失败）**：`scan_test_pollution.py --diff-only` 在 Windows 因仓库根 0 字节未跟踪文件 `./nul`（Windows 保留设备名）被 rg 读取时报 `os error 1`、退出码 2；安全策略禁止对 `nul` 执行移动/删除，故改用源码目录零 `*_test.go` + 无测试专用分支 + 无环境开关三项只读证据核验，结论同为无测试污染。
3. **微函数门禁与仓库现状（如实记录）**：`deveco/` 按既有 provider 插件传统形态实现（配置访问器、回调处理、注册封装等小函数密集），未为迎合微函数门禁做破坏性拆分；函数行数与参数均达标，未新增无收益抽象。
4. **CI test 矩阵未覆盖镜像测试（长期现状，非本轮引入）**：`.github/workflows/build.yml` 的 `go test ./...` working-directory 为 `matrix.dir`，根 `test/deveco/` 不在其 module 内；仓库 18 插件同构，本轮本地 shim 已真实覆盖，未改 CI 结构。
