# Changelog

## 0.4.2 — 2026-12-13（ModelRouter 修复同名别名路由）

### 变更

- **声明宿主 ModelRouter 能力并接管别名路由**：注册能力新增 `model_router: true`，实现 `model.route` RPC；对 `lobster-provider` 频道独占、且上游确实可服务的别名，返回 provider 目标把执行锁定到本插件，绕过宿主按凭据 priority 筛选时把 lobster 剔除的同名候选池竞争。`deepseek-v4.1-flash` 现在稳定走 lobster，上游模型仍还原为 `deepseek-flash`。
- **别名快照随宿主配置刷新**：`auth.parse`、`model.for_auth`、`model.static` 三处下发点统一刷新别名表与排除清单，整体替换旧快照；多频道同时声明的别名（如 `free`）不争抢，宿主排除的上游模型（如 `MiniMax-M4`）不认领。
- **thinking 后缀保留**：`deepseek-v4.1-flash(high)` 用基名匹配别名，目标模型保留后缀，宿主执行期自动反解回上游模型。
- 新增 `router_test.go`：覆盖目标别名认领、独占判定、宿主排除、未知模型、空快照、thinking 后缀、`model.static` 刷新与 RPC 响应契约。

### 边界

- `free` 同时被 `minimax-oauth` 声明，按裁决维持现状交给 minimax，本插件不认领。
- 宿主为第三方只读模块，未修改；上游模型还原由宿主执行期别名反解完成。

## 0.4.1 — 2026-12-12（定时周期调整 + 面板令牌到期展示）

### 变更

- **自动签到调度周期改为 8 小时**：`checkin_interval_minutes` 默认 30 → 480 分钟；调度器每 8 小时跑一轮 catch-up，每个账号每天仍最多签到一次（成功后当日跳过）。
- **自动续期周期改为 8 小时**：`refresh_interval_seconds` 默认 24h → 8h（28800 秒），宿主据此调度 `RefreshAuth`；~30 天令牌周期内约留 90 次重试机会。
- **账号面板展示令牌到期时间**：`/accounts` 行数据新增 `token_expiry`（取自凭据 `expiresAt`，回退 JWT `exp`，UTC RFC3339），卡片以「本地时间（UTC 对照）」渲染，不新增任何带凭据的上游请求。
- 同步更新默认值单测与 `checkin_interval_minutes` 配置项描述。

## 未发布 — 文档补充（待随下一版本进入 CHANGELOG）

### 文档 - 补充「升级后仍被解析为旧版本」的插件商店排障步骤（不含代码变更）

- 现象: 远端 registry 已是 0.4.0，生产执行 `POST /v0/management/plugin-store/lobster-provider/install?version=0.4.0` 仍回 `502 plugin_manifest_invalid` / `direct plugin version "0.4.0" not found`。
- 根因: 宿主 `install` 的版本解析优先取 `config.yaml` 里已固化的 `plugins.store.lobster-provider` 块（`version` 与 5 个 `artifacts` 上次安装时被写回），远端 registry 更新后不会自动覆盖；`plugins.store-sources` 只决定「去哪儿拉清单」，不覆盖已写回的条目。
- 修复: README 新增「升级后插件商店仍显示旧版本 / install 报 version not found」一节 —— 区分「本地 store 块过期」与「registry CDN 缓存」两种 not found、给出可直接替换的 store 段（0.4.0 的 5 个平台 url / sha256 / size 均取自 registry.json）、备份命令、`docker restart` 后 install 与 `docker exec sha256sum` 对比 zip 内 `.so` 的核验步骤。
- 边界: 只改文档，不动生产 `config.yaml`、不改代码逻辑；`darwin/arm64` 缺席是 `allow_partial` 构建的既有事实（该平台在 GitHub 队列被 cancel），文档明确禁止手补。

## 0.4.0 — 2026-12-10（行为面收敛 + 风控停放）

封号治理：把「自动化流量」压下去，并把上游风控停用升级为账号级终止态。

0.3.0 的结论是「身份字段有三处硬偏差」。这一版补上另一半：真正决定处罚的是**行为**。
官方仓库的申诉单（[#2936](https://github.com/netease-youdao/LobsterAI/issues/2936)、
[#3023](https://github.com/netease-youdao/LobsterAI/issues/3023)）都把封号归因于第三方插件
「每日自动签到 + 模型目录高频带凭据轮询」，第三方插件的事实记录
（[dsh-our-free-model#850](https://github.com/Ebony-Vinyl/dsh-our-free-model/issues/850)）
抄下了上游停用文案原文：「勿通过第三方反向代理或插件转接、共享本账号的服务额度。
再次出现异常使用可能导致永久停用」。因此本版按「少打、错峰、失败退避、被停就彻底停」处理。

### 修复

- **风控停用不再被当成可重试错误**（新增 `suspend.go`）：识别上游停用文案及其中的恢复时刻，
  在整段窗口内对该账号**零上游请求**（对话、模型目录、积分、签到全部跳过），直接返回
  `credential_suspended`（`http_status=403`）。停放截止时刻写入状态文件，重启/热重载后继续生效，
  不会把惩罚窗口从头再走一遍。文案解析失败时保守按 24 小时。
  识别要求「硬性文案」或「策略句 + 明确恢复时间」，普通 429/400 不会被误判（有反例测试）。
- **模型目录不再固定 TTL 硬打**：`model_refresh_minutes` 可配（默认沿用 1 小时，`0` 只用静态表），
  每次刷新加 ±20% 抖动，同一账号的回源串行化（并发调用不会各打一次），失败后按
  `30s × 2^(n-1)`（上限 30 分钟）退避，退避期内直接回落静态表。
- **签到后不再多打一次积分接口**：领取成功原本会额外 `GET /api/user/profile-summary` 只为回填
  一个余额数字，与后台备注刷新重复。该调用已移除，余额由备注刷新或面板按需获取。

### 指纹

- **默认不再发送 `User-Agent`**：0.3.0 拼出的 Electron 形态 UA 缺 `Electron/<version>`，
  这种形态浏览器与 Electron 都不会发出，属于自造的强识别特征；且没有任何证据表明上游校验身份字段，
  因此选扰动最小的一侧。`user_agent` 配置项保留，抓到官方真实值可整串覆盖。

### 配置

- 新增 `note_refresh_jitter_percent`、`note_refresh_retry_minutes`、`model_refresh_minutes`。
- `quota_refresh_minutes` 语义收窄为「管理端点读取积分的缓存 TTL」，不再驱动后台流量；
  后台节奏由 `note_refresh_minutes`（默认 180）独立控制。

### 测试

- `pacing_test.go`：抖动区间与均值、退化输入、退避单调与封顶。
- `suspend_test.go`：真实文案解析恢复时刻、改写文案、普通错误反例、停放不缩短、重载持久化、到期自动解除。
- `models_pacing_test.go`：失败退避与封顶、退避到期、`model_refresh_minutes` 三态（未设/0/低于下限）。
- `note_refresh_test.go`：无变化不发请求、余额变化/备注缺失/读取失败时不得走捷径、失败退避、`0` 关闭。

## 0.4.0 — 2026-12-10

后台积分备注刷新不再按固定周期对每个账号强制回源。

此前 `startNoteRefresher` 每轮都调用 `collectCredits(true)`，`force=true` 绕过 60 秒缓存，
`quota_refresh_minutes` 默认 30 分钟，于是**每个账号每 30 分钟产生一次带凭据的
`GET /api/user/profile-summary`**，账号数线性放大。这纯属展示性数字，却构成恒定周期性的
带凭据自动化流量，与上游风控关注点重合（见 README「上游风控停用」）。

### 修复

- **有变化才回源**：每轮先读凭据文件里已保存的备注（宿主的本地读取）。备注中的余额与上一轮观测到的
  余额一致时，该账号本轮不发请求，也**不重写凭据文件**（避免无故触发宿主凭据 watcher）。余额变了、
  备注被清空、或凭据读取失败时才真正回源。
- **独立节奏 + 错峰**：新增 `note_refresh_minutes`（默认 180）作为后台刷新周期，
  `note_refresh_jitter_percent`（默认 20）为每个账号在周期内随机错开，避免整池同时唤醒。
- **按账号退避**：新增 `note_refresh_retry_minutes`（默认 30，最小 5）。某账号回源失败后按此退避，
  连续失败逐次翻倍（上限为刷新周期），不再每轮重新打同一个失败账号。凭据列表整体读取失败不再计为
  某个账号的失败。
- **扁平格式凭据保留备注**：`parseStored` 的扁平分支丢了顶层 `note`，导致这类凭据读不到自己上一轮
  写入的备注，"无变化跳过"永远不成立、每轮都重写文件。已修正。

### 配置

- 新增 `note_refresh_minutes` / `note_refresh_jitter_percent` / `note_refresh_retry_minutes`，
  均有默认值，现有 `config.yaml` 无需改动。
- `quota_refresh_minutes` 语义收窄：现在只决定管理端点读取积分的缓存有效期，**不再**驱动后台刷新。
  `0` 关闭缓存，但不再关闭后台刷新；要关闭后台刷新请用 `note_refresh_minutes: 0`。

### 不变

- 面板「刷新积分」与管理端点 `GET /accounts?refresh=1`、`POST /refresh` 仍是强制回源并写回备注；
  `/accounts`、`/credits` 的路径与语义均未改变。

### 测试

- 锁定"积分未变化时第二轮后台刷新不产生上游请求"（同时断言备注被读取而非上游被调用）。
- 锁定余额变化、备注缺失、备注读取失败三种情况仍会回源。
- 锁定失败账号的退避生效：一分钟后不重试，退避到期重试一次，第二次失败后退避翻倍。
- 锁定 `note_refresh_minutes: 0` 时后台循环完全不读账号、不发请求。
- 锁定配置兼容：`quota_refresh_minutes` 原语义与默认值保持，新节奏默认 180 分钟且与旧开关解耦。
- 锁定 `persistNote` 对相同备注不重写文件，且嵌套/扁平两种凭据形态下写入的备注都能读回。

## 0.3.0 — 2026-12-10

出站身份与官方桌面客户端对齐：版本、能力声明、安装指纹、UA。

线上 10 个账号被封 9 个之后，从官方客户端安装包
（`codown.youdao.com/lobsterai/official`，本机 2026.11.30 构建的 `resources/app.asar`）
逐条读出了上游真正看到的身份字段，发现三处硬偏差。这里不宣称封号原因已被证明——
被封账号已删除、日志里也没有封禁码——但这三处偏差是客观事实，且都属于"可避免"的信号。

### 修复

- **安装指纹不再随登录漂移**：`oauth.go` 原先每次 `handleStartLogin` 都 `newUUID()` +
  `nowMillis()`。对照客户端源码，`installation_uuid` 是**一次安装生成一次、永久复用**
  （`getOrCreateInstallationId()` 先读持久值，缺失才生成）。改为写入插件状态文件
  （`installation_uuid` / `installation_keyfrom`），所有登录复用；冷启动尚无凭据目录时退化为
  进程内缓存，并在宿主报告 `auth_dir` 后立即落盘。原值不会因重登而改变。
- **能力声明补全**：`X-LobsterAI-Client-Capabilities` 从单一的 `kimi-k3-agentic-v1`
  改为客户端源码里的完整 bundle
  `virtual-models-v1,kimi-k3-agentic-v1,thinking-level-control-v1,upstream-error-details-v1,context-window-selection-v1`。
  这是客户端对"我是哪个构建"的自证，只报 1/5 等于自曝非官方客户端。
- **客户端版本对齐**：`2026.9.4` → `2026.11.30`（客户端 `app.getVersion()` 实际取值）。
- **User-Agent 改为 Electron 默认形态**：原先 `LobsterAI/2026.9.4` 是任何浏览器与 Electron
  都不会发出的裸标识；改为
  `Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) lobsterai/<ver> Chrome/159.0.8154.6 Safari/537.36`。
  Electron 版本号无从证实，故**刻意不填**而不猜一个假值，可用 `user_agent` 精确覆盖。
- **补 `traceparent`**：客户端在鉴权请求上发送 W3C 链路头，此前完全缺失。

### 配置

- 新增 `client_capabilities`、`user_agent` 两个可热改字段：上游发新版时无需重新发版即可
  同步能力包与 UA。
- `client_version` 默认值同步上调，语义不变。

### 测试

- 能力包逐字比对官方取值（漂移即失败）、UA 形态断言、安装指纹「同进程稳定 / 重启后不变 /
  无状态目录时仍稳定」三个边界、`traceparent` 格式与唯一性、
  `authHeaders` 头集合锁定（防后续重构静默丢字段）。

## 0.2.3 — 2026-12-10

面板模型测试对齐 workbuddy：修掉重复行，补批量测试与并发保护。

上游 `/api/models/available` 偶尔会把同一个模型 id 列两次，插件原样转出，面板就渲染出两行
一模一样的模型，宿主注册表也会把同一个模型登记两遍。另外单点测试没有并发闸门，连点几个
模型会同时打上游，实际只是被上游串行排队，界面看起来像卡住。

### 修复

- **模型目录去重**：`modelsForAuth` 收上游结果后按 model id 折叠重复项（保留首次出现的
  顺序与显示名），面板数据接口再按客户端可见 id 兜底一次，两侧都不再出现重影。
  静态兜底表同样加了漂移守卫测试。
- **测试弹窗并发保护**：测试期间锁住整张列表，单点与批量共用同一把锁，同一时刻只允许一个
  探测在途。
- **过期响应丢弃**：打开弹窗时记录目标账号，响应回来先校验；切账号或关窗后到达的旧列表
  不再覆盖新内容。

### 面板

- 行内结果带语义前缀：通过显示 `✓ 933ms`，失败显示 `✗ 原因`。
- 底部新增统计条（成功 x / 失败 y / 共 n）与「全部测试」按钮；批量串行执行、实时回显进度，
  已通过的模型自动跳过，不重复消耗额度。

## 0.2.2 — 2026-12-09

自动续期失效修复：token 只能靠人工点刷新，到点后凭据被宿主静默移出刷新队列。

宿主自动刷新循环解析触发条件的顺序是 `NextRefreshAfter` → `RefreshEvaluator(Runtime)` →
`refresh_interval_seconds` → `ProviderRefreshLead`。插件此前只下发 `NextRefreshAfter`
（= `expiresAt - 10min`），后三级全空：`lobster-provider` 不在宿主的
`refreshLeadFactories`（只注册 codex/claude/antigravity/kimi/xai/copilot/devin/meta），
也不暴露 evaluator。结果是凭据被排到临到期前十分钟，到点后 `nextRefreshCheckAt` 与
`shouldRefresh` 双双返回 false，`handleDueAuth` 直接 `remove(authID)` —— 一次
`RefreshAuth` 都不会发生，access token 就这么放到过期。

更麻烦的是刷新成功后宿主会无条件 `NextRefreshAfter = time.Time{}`，排期只能靠
`LastRefreshedAt + interval` 重建；没有 interval 就等于「续期一次即永久退出队列」，
所以此前连手动刷新也只是把死线往后挪一轮。

### 修复

- **`toAuthData` 补 `refresh_interval_seconds`**（默认 86400 秒 / 24 小时）：
  宿主 `authPreferredInterval` 由此得到排期依据，`nextRefreshCheckAt` 与
  `shouldRefresh` 两条路径同时生效，每次刷新成功后按 `LastRefreshedAt + interval`
  自动重建下一轮，形成闭环。30 天有效期内留 29 次重试机会。
- **补 `access_token` / `refresh_token`**：`authHasRefreshCredential` 只认这两个键，
  缺失时 401 兜底刷新（`tryRefreshAfterUnauthorized`）直接短路，令牌被上游提前拒绝
  后无自动恢复路径。同时让管理页凭据条目能渲染过期时间而不是空白。
- **补 `expires_at`**：供 `authPreferredInterval` 分支比较剩余寿命，也让
  `HasValidAccessToken` 在刷新失败后正确判定「旧令牌是否还能继续服务」。
- **四个键仅在存在 refreshToken 时下发**：对不可续期的凭据声明 interval 会让宿主
  反复排期一个 `RefreshAuth` 必然失败的账号，把「静默停放」变成「持续报错」。
- **首轮排期提前到 `now + interval`**：原逻辑排到 `expiresAt - 10min`，等于把全部
  续期机会压缩成最后一次尝试；现在从 24 小时后就开始周期性续期，同时用
  `expiresAt - skew` 兜底，令牌临近失效时不会被 interval 推过死线。
- **interval 可配**：`refresh_interval_seconds`（下限 300 秒，防病态配置打爆上游）。

### 测试

- `TestToAuthDataCarriesRefreshInterval` / `TestToAuthDataCarriesRefreshCredential`：
  钉死宿主契约键，改名即失败（编译器不会报的静默回归）。
- `TestToAuthDataOmitsIntervalWithoutRefreshToken`：不可续期凭据不得下发 interval。
- `TestNextRefreshAfterStartsCadenceImmediately` / `TestNextRefreshAfterNeverPassesExpiry`：
  首轮排期既不能拖到临期，也不能越过令牌死线。
- `TestRefreshIntervalConfigClampsAndOverrides`：配置覆盖与下限夹取。

## 0.2.1 — 2026-12-09

可排除模型清单缺项修复：真实存在的 `deepseek-flash` 在面板里选不到。

宿主用 `model.static` 同时构建全局注册表和面板的「可排除的模型」候选清单，而这条路径
从来不带凭据上下文。此前它恒定返回硬编码的 18 条旧表，于是出现了两套互相矛盾的目录：
`model.for_auth` 按凭据实时拉到 23 条（含 `deepseek-flash`），面板候选却只有 18 条。
两处后果——面板里看不到该模型；即使直接用 API 调用，宿主注册表里也没有它。

### 修复

- **目录解析链改为四级**：实时缓存 → 任一可用凭据的单次发现 → 过期缓存 → 硬编码表。
  新增 `staticCatalog` / `widestCachedModels` / `staleCachedModels` / `discoverWithAnyAuth`。
  中间两级是关键：冷启动时缓存为空，若直接落到硬编码表，插件注册那一刻公告的就是旧数据。
- **硬编码表按上游重刷**：以 `GET /api/models/available` 的 23 条为准重建，补入
  `deepseek-flash`、`deepseek-v4-flash-vision-exp`、`MiniMax-M4`、`MiniMax-M3.1-Flash`、
  `qwen4-max`、`qwen3.8-*`、`kimi-k3*`、`kimi-k2.8-preview`、`glm-5.4`、`glm-5.3*`、
  `doubao-seed-2-1-pro-260915`；移除 12 条已下线项（`glm-5`、`glm-5.1`、`glm-5v-turbo`、
  `kimi-k2.5`、`kimi-k2.6`、`kimi-k2.7-code*`、`qwen3.6-plus`、`MiniMax-M2.7`、`doubao-*-260628` 等）。
- **不再让一次失败收缩公告集**：缓存过期也优先返回上次结果，避免刷新失败时宿主把仍可用的模型注销。
- **10 秒发现预算**：单次发现受 context 超时约束，慢上游不会拖住插件注册。
- `model.for_auth` 的凭据解析失败分支改走同一条解析链，不再独自落回旧表。

### 测试

- `TestStaticModelsCoverLiveCatalog` / `TestStaticModelsHasNoRetiredEntries` 作为漂移守卫：
  上游新增模型而表里没有、或表里残留已下线模型，测试即失败。
- 三级回退顺序各有独立用例（实时缓存 / 过期缓存 / 空缓存落表）。

## 0.2.0 — 2026-12-09

运行时状态持久化、实例闸门与额度冷却语义修复。

三处缺陷都源自「插件只活在内存里」与「错误信封不带状态码」：
签到状态与面板开关重启即丢；热重载后旧实例的常驻循环不会退出；积分耗尽被宿主当成
一次性普通失败，冷却 60 秒后又去打一次上游。

### 修复

- **签到状态持久化**：新增 `.lobster-provider-state`（无 `.json` 后缀，避免被宿主当凭据扫描），
  与凭据同目录、临时文件 + `rename` 原子写。持久化今日已签标记、上次尝试时间 / 状态 / 错误、
  上次调度时间与结果；插件 register / reconfigure 时回灌内存。
- **自动签到开关持久化**：面板 `POST /checkin/config` 的开关同时写入状态文件，重载后仍生效，
  且优先于 `config.yaml`（面板是交互入口，显式关闭不应被下一次 reconfigure 撤销）。
  后台例行保存不写开关字段，避免把「未设置」冻结成显式值反过来遮蔽配置。
- **手动签到同步调度状态**：`POST /checkin` 成功后写 guard 并落盘，后台 tick 不再对同一账号重复请求；
  签到成功会清除该账号的本地额度冷却（当日额度已补回）。
- **实例闸门**：新增 `instance_guard.go` + 平台进程探测，`checkin` 与 `credit-note` 两个常驻循环
  每轮先判所有权标记（`$TMPDIR/cpa-lobster-provider-instance`），被取代即退出并记
  `loop stopped: superseded by newer instance`。宿主热重载不调用 `plugin_shutdown`，此前旧 `.so`
  的 goroutine 会一直跑，导致多代实例并行签到与重复刷新积分。
- **额度耗尽错误分类**：新增 `pluginFault`，`insufficient_credit` 改为携带 `http_status=402`
  的错误信封（`credential_quota`）。宿主按状态码分流：402 直接把凭据停放 30 分钟，而此前的
  `plugin_error`（状态 0）只落到默认 1 分钟的普通失败冷却，等于每分钟白打一次上游。
- **本地额度冷却**：流式路径无法把状态码带回宿主（v7 的 stream 回调只承载消息文本），
  因此插件内部对 402 账号做 30 分钟本地挂起，下次请求直接返回 402 信封；签到成功后解除。
  模型级 40301（模型不可见）不参与该判定，仍走既有的模型屏蔽记录。

### 面板

- 账号卡新增「额度冷却至 HH:MM」徽章。
- 积分查询失败时回退到凭据备注里的上次值并标记 `stale`，面板显示「积分 · 缓存」，
  不再把一次失败的探测显示成 0 分；登录失效（401/403）不做该回退，避免把过期账号显示成健康。

## 0.1.3 — 2026-12-09

模型探测对推理模型的判读修复。

实测发现 `deepseek-flash` 的流里前若干帧 `delta.content` 为空串、内容全在 `delta.reasoning_content`：
探测当时只取 `content` 并把 `max_tokens` 设为 16，推理预算把额度吃光，于是健康模型被报成
「测试成功但预览为空」，无法区分「模型正常」与「上游静默返空」。

### 修复

- 探测同时采集 `delta.content` 与 `delta.reasoning_content`；`max_tokens` 提高到 128；
  结果新增 `chunks`、`reasoning_only`、`finish_reason`。仅有推理输出时预览回退到推理片段并标记
  `reasoning_only`，面板提示「仅推理输出」。
- 新增守卫：流在没有任何分片的情况下结束 → 判定失败（上游静默返空），不再当成成功的空回答。
- 预览截断按 UTF-8 字符边界收口，避免中文被切成半个字符。

## 0.1.2 — 2026-12-09

面板补三项实测反馈的能力：凭据导出、模型实测、错误帧识别加固。

### 新增

- `GET /export`：导出全部 LobsterAI 凭据为单个 JSON 备份文档。每个账号保留落盘的原始对象，
  可通过 CPA 认证文件上传直接再导入，不需要转换。
- `GET /export/zip`：导出 zip，每账号一个独立 JSON 文件，便于按账号分发或迁移；重名自动加后缀，
  不会因运行时凭据缺少文件名而丢条目。
- `POST /test-active`（`{auth_index, model}`）：对指定模型发起一次最小流式推理，返回延迟与回复片段。
  该探测**无副作用**——不刷新 token（刷新可能轮换 refreshToken，探测失败会让落盘凭据失效）、
  不打冷却标记、不写模型拒绝备注。
- 面板新增「导出凭证」「导出 ZIP」按钮；模型弹窗每行带「测试」，成功显示延迟，失败就地显示原因。

### 修复

- **流式错误信封漏判**：上游在 SSE 里会直接下发自己的 `{code,message}` 信封，而识别逻辑只认
  OpenAI 风格的 `{"error":{...}}`。漏判时错误帧被当成没有 delta 的普通分块，调用方看到的是
  「空回复」而不是失败原因。现在两者都识别（真分块必带 `choices`，不会误判）。

## 0.1.1 — 2026-12-09

生产容器部署下的 OAuth 回调可用性修复。

### 修复

- **固定回调端口被挂起会话独占**：首个登录会话会占住 `callback_port` 最长 10 分钟，之后每次
  发起登录都静默退化为随机端口，而 `redirect_uri` 指向的随机端口在远程/容器场景下浏览器无法回跳，
  表现为「登录永远失败」。现在新登录会先接管该端口的旧会话（关闭旧监听、清理 state）再重新绑定，
  固定端口部署下的每次尝试都得到同一端口。
- **监听器可能泄漏**：`http.Server.Close()` 只关闭已开始 `Serve` 的监听器，若会话在 `Serve`
  协程启动前被接管，端口不会被释放。现在会话直接持有并关闭原始 `net.Listener`，不再依赖时序。
- **客户端版本字段不一致**：`/api/auth/exchange` 与 `/api/auth/refresh` 请求体里的 `version`
  仍是迁移基线的 `0.1.0`，与 `X-LobsterAI-Client-Version` 请求头不一致。现统一取
  `client_version` 配置（默认 `2026.9.4`）。

### 文档

- 重写「添加账号」章节：明确远程部署首选**粘贴回调 URL**（不依赖端口可达），并区分 bridge /
  host 两种容器网络的端口处理方式，补充 SSH 隧道与手工改写 host 的做法。

## 0.1.0 — 2026-12-09

首个版本，从社区实现迁移并重构为本仓库的 provider 规范。

### 新增

- `lobster-provider` 插件：model / auth / executor / quota / management 五类能力。
- 浏览器 OAuth 登录：进程内回环回调 + 远程浏览器回调 URL + 宿主 `.oauth` 文件兜底。
- 容器友好：`callback_port` + `callback_bind_host: 0.0.0.0` 固定回调端口。
- 动态模型发现（`/api/models/available`）+ 静态兜底表，支持 `alias_models` 与 `exclude_models`。
- 流式 / 非流式推理，SSE 错误帧识别（`40201` 额度耗尽 → `insufficient_credit`）。
- 每日签到（+100/天）与自动调度，失败按 5 分钟起步的间隔重试。
- 管理面板：汇总卡、账号卡（积分/批次/签到/错误）、刷新 / 签到 / 模型 / 删除、
  自动签到开关，沿用 CPA 主面板的 management key 契约。

### 迁移说明

- 源码基线：`FHKKMD637/lobsterai-cliproxy`（MIT），协议来自 `xinxinshuhao-create/lobsterai2api`（MIT）。
- 与上游基线的差异：
  - provider id 由 `lobsterai` 改为 `lobster-provider`，认证文件前缀解耦为 `lobster-`。
  - 面板从服务端模板改为 workbuddy 风格的静态面板 + 管理 API。
  - 删除账号、模型查询、配置查看等管理端点补齐。
  - 认证文件过滤统一走前缀常量，避免 plugin-id 重命名导致凭据“消失”。
