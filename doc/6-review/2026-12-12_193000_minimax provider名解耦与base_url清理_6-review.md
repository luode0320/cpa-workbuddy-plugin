# minimax 插件 provider 名解耦与 base_url 属性清理 6-review

- 时间：2026-12-12 19:30
- 来源对象：minimax-provider 插件 ProviderID 由 `minimax` 改为 `minimax-oauth`，撤除属性层 base_url，兼容旧 type 凭据
- 结论：STYLE: PASS

## 检查范围

- `minimax/internal/plugin/plugin.go`（ProviderID / LegacyProviderID 常量与注释）
- `minimax/internal/plugin/auth.go`（ownsAuthRecord / isOwnProvider / isAPIKeyAuthAttrs / parseOAuthRecord / resolveCredential / RefreshAuth）
- `minimax/internal/plugin/executor.go`（resolveExecution 的 base_url 回填分支移除）
- `minimax/internal/plugin/auth_minimax_test.go`、`oauth_inference_test.go`、`executor_test.go`（测试断言更新与新增）
- 引用真源（只读取，不修改）：`~/go/pkg/mod/github.com/router-for-me/!C!L!I!proxy!A!P!I/v8@v8.0.32/sdk/cliproxy/service_executors.go`、`internal/pluginhost/adapters_executors.go`、`internal/runtime/executor/openai_compat_executor.go`

## 检查步骤与证据（6 步）

- STYLE-01 静态格式与编码一致性：6 个改动文件保持仓库既有 UTF-8 + CRLF 口径（`file` 实测 `UTF-8 text, with CRLF line terminators`）；以 `git stash` 回滚前后对比确认 `gofmt -l` 列出这三个文件属仓库既有状态（CRLF 导致 gofmt 将整文件视为需重写），非本轮引入；改动中无制表符/空格混用缩进、无尾随空白（`cat -A` 复核 108 行 grep 命中为中文注释误报，实际行尾为 `$`）。→ PASS
- STYLE-02 命名与符号引用一致：新常量 `ProviderID = "minimax-oauth"` 与 `LegacyProviderID = "minimax"` 命名沿用包内既有 `XxxID` 约定；辅助函数 `ownsAuthRecord` / `isOwnProvider` / `isAPIKeyAuthAttrs` 采用包内既有的 `isXxx` / 动词短语判定函数命名（比照 `isOAuthRecord`）；对外模型前缀常量 `config.DefaultModelPrefix` 未改动，仍为 `minimax`。→ PASS
- STYLE-03 注释分层与定义位置：新增注释均为「为什么」层（说明宿主判定链、为何不能写 base_url、旧 type 必须兼容），不重复代码字面含义；常量注释紧贴定义处；改写的测试注释同步为当前语义。→ PASS
- STYLE-04 函数签名与参数结构：`ownsAuthRecord(reqProvider, typeValue, recordProvider string) bool` 与既有 `ParseAuth` 的判定入参一一对应，无多余参数；`isAPIKeyAuthAttrs(map[string]string) bool` 单入参单返回，未引入接口或抽象层。→ PASS
- STYLE-05 结构落点：常量声明保留在 `plugin.go` 顶部常量区，判定辅助函数放在 `auth.go` 的 `authProvider.Identifier` 之后（与 `ParseAuth` 邻近），未新建文件、未跨包搬迁。→ PASS
- STYLE-06 公共复用：复用既有 `config.KeyTypeOAuth`、`config.DefaultPriority`、`config.NormalizeRegion`、`orDefaultStr`，未新增等价工具函数；base_url 摘除逻辑集中在 `RefreshAuth` 一处，未在多个调用点重复实现。→ PASS
- STYLE-07 接口契约/数据访问：属性层写入的键集合由 `{region, key_type, priority, base_url}` 收敛为 `{region, key_type, priority}`，变更点唯一且被测试断言覆盖；`RefreshAuth` 对非本插件 provider 与 API Key 记录均保持原样透传，未扩大职责；未在注释或测试夹具中写入凭据原值。→ PASS
- STYLE-08 语言与框架特异写法：Go 标准写法，无框架特异技巧；`map` 拷贝使用显式容量 `make(map[string]string, len(attrs))` 与既有写法一致；表驱动测试沿用包内既有 `cases := []struct{...}` + `t.Run` 形态。→ PASS
- STYLE-09 测试资产与编码前契约：真实测试入口 `python scripts/cgo-shim-build.py minimax`，build / vet / test 全绿（plugin 包 14.765s）；`TestPublicID` 已固定「对外模型名 = `minimax/MiniMax-M3`」契约并通过，证明改 ProviderID 不影响客户端可见模型名。→ PASS

## 跟随依据

- 常量与判定函数的写法跟随 `plugin.go` 既有 `const (...)` 单条 + 上方块注释形态。
- 属性 map 的构造与合跟随 `auth.go` 原有 `map[string]string{` 字面量形态，未改为 map 合并工具。
- 测试命名跟随包内 `Test<对象><行为>` 约定（`TestOAuthRecordOmitsBaseURL`、`TestRefreshAuthStripsLegacyOAuthBaseURL`、`TestAuthParseAcceptsLegacyProviderRecord`）。

## 发现位置与处理

- 初版仅计划修改 `ProviderID`。核对宿主源码后发现 `hasNativeOpenAICompatExecutorConfig` 的第一条判定是「凭据属性带 base_url 即返回 true」，该判定先于 config 条目名比对，故单独改 ID 无效 → 追加 `parseOAuthRecord`、`RefreshAuth`、`resolveCredential`、`resolveExecution` 四处 base_url 处理。
- `resolveCredential` 与 `resolveExecution` 各有一处等价的 oauth base_url 回填（同一历史补丁的两个落点）→ 两处一并移除，避免留下半套逻辑。
- `TestOAuthRecordCarriesDerivedBaseURL` / `TestRefreshAuthBackfillsDerivedBaseURL` 断言的是已被证伪的旧结论 → 改写为 `TestOAuthRecordOmitsBaseURL` / `TestRefreshAuthStripsLegacyOAuthBaseURL`，并补充「API Key 记录 base_url 原样保留」「非本插件 provider 不受影响」两条防误伤断言。
- `TestExecutorIdentifierAndCountTokens` 硬编码 `"identifier":"minimax"` → 改为按 `ProviderID` 拼接，避免以后改名再次漏改。
- **收口复核发现只改 `ParseAuth` 的兼容不够**：宿主 `adapters_executors.go` 的 `Refresh` 在插件返回 Provider 非空时**直接采用插件值**（空值才回填旧值），若 `RefreshAuth` 原样透传旧名，续期后凭据 `Provider` 仍是 `minimax`，`executorKeyFromAuth` 照旧路由到原生 executor → `RefreshAuth` 增加 Provider 回写为当前 ProviderID，并新增 `TestRefreshAuthRewritesLegacyProvider`。
- **同批复核发现三处同类严格比较会给存量账号造成可见影响**：`panel.go` 账号列表过滤（旧名账号在面板凭空消失）、`auth_cleanup.go` 清理任务遍历（旧名凭据永不被清理）、`plugin.go` 注册去重（旧名记录不去重，可能重复写凭据）→ 三处统一改用 `isOwnProvider`。
- **第三轮复核：五处运行期严格比较必须一并兼容**。`executor.go:66`（执行入口）、`quota.go:44`（额度）、`accountops.go:86`（导入）、`auth_cleanup.go:230/310`（禁用前所有权校验、清理记录识别）都以 `Provider/Type != ProviderID` 严格比较。宿主内存里的存量凭据在续期前仍带旧名，这些比较会让它们在运行期被判「provider 不匹配」而无法执行，并在导入与清理路径上被静默跳过（留下永不清理的孤儿凭据文件）。五处统一改用 `isOwnProvider`。复查后非测试代码中仅剩 `isOwnProvider` 自身定义与一处错误消息分支使用等值比较。
- `quota.go` 我最初判断「由宿主按当前 provider 发起、不需要兼容」是错的：续期前宿主沿用的就是凭据上记录的旧 provider 名，已随本轮一并改为兼容。
- 修正测试记录中「`compat_name` 分支属 v8.1.17 新增、v8.0.32 无此项」的错误表述：实测 v8.0.32 同函数已含该项，两版本一致。

## 边界

- 本轮只做代码与测试，未发布、未部署、未触碰生产 config.yaml、未重启任何容器。
- `gofmt` 全仓普遍不通过属仓库既有 CRLF 状态，本轮不扩大范围去批量格式化。
