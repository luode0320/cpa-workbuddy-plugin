# Changelog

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
