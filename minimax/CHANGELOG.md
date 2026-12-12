# Changelog

## 0.2.20 (2026-12-12)

### Fix - provider 名与原生 openai-compatibility 条目不撞车

- 现象：0.2.19 消除了 401 `missing provider baseURL`，但通道仍 404，请求落点是
  账号网关的 `/chat/completions`，而非插件自己的 `/mavis/api/v1/llm/v1/messages`。
- 根因：宿主 `sdk/cliproxy/service_executors.go` 的 `hasNativeOpenAICompatExecutorConfig`
  有两条判定，命中任一就为该 provider 保留原生 openai-compatibility executor 并跳过插件
  executor 注册：① 凭据属性 `base_url` 非空立即返回 true（先于 config 遍历）；② 由
  `Provider` 推导的候选名与 `config.yaml` 里某条 openai-compatibility 的 `name` 相等。
  生产 `config.yaml` 有一条 `name: "minimax"` 的原生条目，与本插件历史 provider 名撞车；
  而 0.2.18/0.2.19 为消除 401 写入属性层的 `base_url` 又持续命中第 ① 条。
- 修复：
  - `ProviderID` 由 `minimax` 改为 `minimax-oauth`，彻底避开同名条目。本插件**不实现
    付费 Key 能力**，付费 Key 继续由 CPA 原生 openai-compatibility 承担。
  - 属性层不再写入 `base_url`（`parseOAuthRecord`）；`RefreshAuth` 改为摘除遗留
    `base_url`，并回写 Provider 为当前 `ProviderID`（宿主只在插件返回空值时才回填旧值）。
  - `resolveCredential` / `resolveExecution` 移除同源的 oauth `base_url` 回填。
  - 新增 `LegacyProviderID` 与 `isOwnProvider`，`ParseAuth`、执行入口、额度、导入、
    面板过滤、清理路径与注册去重全部兼容存量 `type:"minimax"` 凭据。
  - 对外模型名前缀仍由 `model-prefix`（默认 `minimax`）决定，客户端可见模型名不变。
- 回归：`TestOAuthRecordOmitsBaseURL`、`TestRefreshAuthStripsLegacyOAuthBaseURL`、
  `TestRefreshAuthRewritesLegacyProvider`、`TestAuthParseAcceptsLegacyProviderRecord` 新增；
  旧断言 `base_url` 必存在的两个用例改写为断言其不存在。
- 已知未验证：生产行为需上线后由真实请求证实；存量凭据的重新材料化依赖宿主续期或重载。

## 0.2.19 (2026-12-12)

### Fix - 存量 OAuth 凭据续期时补齐 base_url（0.2.18 未能覆盖已安装凭据）

- 现象：0.2.18 热重载生效（`hot reloaded active_version=0.2.18`、落盘 `.so` sha256 与 release 一致）后，
  生产 4 个 oauth 账号的宿主凭据属性仍为空，真实请求继续 401 `missing provider baseURL`，整池依旧不可用。
- 根因：`base_url` 只写进了 `ParseAuth` 的返回值，而存量凭据是 0.2.17 及更早版本材料化的，宿主已持久化的属性里没有该键；
  插件的 `RefreshAuth` 此前把 `req.Attributes` 原样透传，续期不会重新材料化属性，旧凭据永远补不上。
- 修复：`RefreshAuth` 在 `base_url` 缺失时按 `region` 补 `oauthAgentOrigin(region)`（cn → `https://agent.minimaxi.com`，
  intl → `https://agent.minimax.io`），只补缺失键，已存在的 `base_url` 与其他属性一律不改写。
- 回归：新增 `TestRefreshAuthBackfillsDerivedBaseURL`，断言缺 `base_url` 的存量属性续期后带上账号网关、既有属性保留、
  已带 `base_url` 的 API Key 凭据不被改写；撤销该修复时用例失败（`base_url = ""`），构成有效反证。
- 运维：热重载后触发一次账号续期/刷新即可让存量凭据重新材料化。

## 0.2.18 (2026-12-12)
