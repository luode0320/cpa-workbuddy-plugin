## 0.1.8 (2026-12-21)

### 修复

- **严格均匀随机路由修正生效**：0.1.7 首次构建（`671588d`）在 17:53 已热重载上线，但其调度取号仍是「轮转游标 + 随机偏移取模」的带偏置版本；`e9dd5d1` 把 `schedulerPickIndex` 改为每次独立 `rand.Intn(n)` 严格 1/n 均匀随机、`failoverCandidates` 保留首选置首并打散备选，但同版本 `overwritten=true` 的 `plugin-store install` 宿主只覆盖落盘文件、不重新 `dlopen`，18:13 重建的 0.1.7 构建从未被进程加载。本版以新版本号 0.1.8 交付，使严格均匀随机修正真正生效。

### 涉及文件

- 修改：`loomy/VERSION`、`loomy/config.go`、`loomy/panel.html`、`loomy/CHANGELOG.md`

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿
- `code_rules_gate.py --root . --diff-only`：PASS；`scan_test_pollution.py --diff-only`：POLLUTION: PASS
- 生产 install 后以 `docker logs cli-proxy-api | grep "hot reloaded"` 确认 `active_version=0.1.8`，并核对落盘 `.so` sha256 与 release zip 内 `.so` 一致

## 0.1.7 (2026-12-21)

### 新增

- **停用账号也可测试**：`loomy/selftest.go` 的 `runSelfTest` 删除 `rec.Disabled` 跳过分支，停用只影响调度与定时任务；用户点「测试」即对停用账号发起真实探测，结果按 `pass`/`fail` 计数，不再记 `skipped`。
- **测试耗时展示**：`loomy/panel.html` 新增 `costText(ms)`（`>=1000` 显示 `x.xx s`，否则 `Nms`），`runTestModel` 结果头与成功/失败 toast 统一展示「耗时 <cost>」。
- **路由随机打散均匀分配**：`loomy/scheduler.go` 新增 `schedulerPickIndex`（每次在候选集内均匀随机取号，每账号被选概率 1/n）；`loomy/failover.go` 的 `failoverCandidates` 保留宿主首选账号置首，其余备选随机打散，换号起点不再固定压在同一条备选上。

### 修复

- **面板版本号滞后**：`loomy/panel.html` 底部版本显示由 `v0.1.5` 改为与 `VERSION` / `pluginVersion` 对齐。

### 涉及文件

- 修改：`loomy/selftest.go`、`loomy/panel.html`、`loomy/scheduler.go`、`loomy/failover.go`、`loomy/config.go`、`loomy/VERSION`、`loomy/CHANGELOG.md`
- 测试：`test/loomy/loomy_test.go`、`test/loomy/scheduler_015_test.go`

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿（连续 10 轮运行稳定；哨兵 `t.Fatal` 证实新断言真实执行）
- `code_rules_gate.py --root . --diff-only`：PASS；`scan_test_pollution.py --diff-only`：POLLUTION: PASS
- panel.html 两个内联脚本 node `new Function()` 语法校验通过

## 0.1.6 (2026-12-21)

### 新增

- **面板数据落盘快照（sidecar）**：新增 `loomy/panel_snapshot.go`，把积分概览与活动概览写入 `<CLIProxyAPI root>/data/loomy-panel-snapshot.json`（版本 1，原子重命名替换）；面板进入页面时 `/points` 与 `/activities`（非强制模式）优先返回快照，不触发任何上游调用，只有 `refresh=1` 才回源并在成功后更新快照。
- **面板测试选模型弹窗**：新增 `GET /v0/management/plugins/loomy-provider/models?auth_id=...`（`loomy/models.go` 的 `handleModelsForPanel`），按账号拉取可用模型并回落 `staticCatalog`；`loomy/panel.html` 的账号卡片「测试」改为先选模型再调 `POST /selftest`（带 `model`）。
- **面板精简与卡片「刷新」按钮**：删除签到说明、新手任务·邀请码、积分护栏与风控、客户端接入、消耗进度条与同步刷新等区块，保留汇总、筛选标签、账号卡片（刷新 / 签到 / 领任务 / 填邀请码 / 测试）与顶部操作栏。

### 修复

- **冷却短路**：首选账号处于冷却时跳过并把冷却原因回传调用方；全池冷却时本地直接返回 429 信封（`all_accounts_cooling` / `account_cooling`），流式路径补 `streamCooldownBlock` 与换号记账。
- **自测/探活模型前缀**：`handleSelfTest` 与 `handlePingRequest` 接收面板传来的带 `loomy/` 路由前缀的完整模型 id 时，先 `stripModelPrefix` 再发给上游；响应 `model` 仍回显带前缀的展示 id。

### 涉及文件

- 新增：`loomy/panel_snapshot.go`
- 修改：`loomy/activities.go`、`loomy/active_ping.go`、`loomy/management.go`、`loomy/models.go`、`loomy/panel.html`、`loomy/points.go`、`loomy/selftest.go`、`loomy/config.go`、`loomy/VERSION`
- 测试：`test/loomy/loomy_test.go`、`test/loomy/loomy_short_test.go`

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿（哨兵 `t.Fatal` 证实新断言真实执行）
- `code_rules_gate.py --root . --diff-only`：全 PASS；`scan_test_pollution.py --diff-only`：POLLUTION: PASS
- panel.html 两个内联脚本 node `new Function()` 语法校验通过

## 0.1.5 (2026-12-21)

### 新增

- **定时自动签到与新手任务领取**：新增 `loomy/scheduler_loop.go`，参照 workbuddy 调度原语实现 `ensureScheduler` / `schedulerLoop` / `nextCheckinTime` / `nextCheckinFireTime` / `runScheduledCheckin`。每 4 小时槽位（北京时间 00/04/08/12/16/20）叠加 [0, 5m) 抖动触发；挂点在 `handleMethod` 的 `plugin.register` / `plugin.reconfigure` 分支，调用 `ensureScheduler()` 幂等启动；tick 先 `ensurePool()` 再 `checkinAll("", true)` 与 `claimTasks("")`。`checkinAll` 的 `auto` 参数不再丢弃（自动路径记录日志，手动语义不变）。新手任务每账号只自动完成一次由上游 `tasks_done` 判重保证（失败不入 Done，下一槽位重试），不新增本地标记。
- **面板对齐 workbuddy 样式**：`loomy/panel.html` 引入三套主题令牌（`:root` / `[data-theme=white]` / `[data-theme=dark]`）与 `<head>` 早期主题同步脚本（兼容 `loomy.theme` 旧值）；账号区由表格改为三列卡片网格（`.acc-card`），每张卡片底部直接提供「签到 / 领任务 / 填邀请码 / 测试」四个按钮（分别 POST `/checkin`、`/tasks/claim`、`/invite/bind`、`/selftest`）；活动页保留全部签到 / 领取全部任务批量入口并更新定时文案。

### 修复

- 并入 0.1.5 后端修复：`scheduler.pick` 500（`loomy/scheduler.go` 新增处理器与轮转选号）、探活/自测首帧即返回（思考模型 `reasoning_content` 也算有效输出）与 HTTP 200 `event: error` 拦截、`/guard/settings` 回包补风控状态字段（`paused` / `pause_reason` / `paused_left`）、热重载后 `ensurePool` 按需补齐账号池。

### 涉及文件

- `loomy/scheduler_loop.go`（新增）
- `loomy/registration.go`、`loomy/activities.go`、`loomy/panel.html`
- `test/loomy/scheduler_loop_015_test.go`（新增）、`test/loomy/scheduler_015_test.go`、`test/loomy/loomy_test.go`

## 0.1.4 (2026-12-21)

### 修复

- **生产登录落盘必败（`host.auth.save: invalid auth file: unknown method: auth.parse`）**：宿主 `host.auth.save` 在写文件前会调用 `auth.parse` 把凭据文件认领成 provider 账号；loomy 此前未实现该方法，宿主收到 `unknown_method` 后直接拒绝保存（生产真实书签端到端复现，账号数恒为 0）。新增 `loomy/auth_parse.go` 实现 `handleParseAuth` 并在 `handleMethod` 接入 `auth.parse`：
  - 归属判定：顶层 `type` 只认 `loomy-provider`；缺 `type` 时只认文件名前缀 `loomy-`（宿主在 `req.Provider` 为空时会改写成插件 portalIdentifier，不能用它判定归属）；
  - 返回 `AuthData`：`Provider=loomy-provider`、`ID` 留空由宿主按物理路径回填（防重复注册）、`FileName` 回显、`Label=Loomy (<脱敏uid>)`、`StorageJSON` 复用 `buildAuthFileJSON`、`Disabled` 透传凭据文件标志。
- **同补 `auth.refresh`**：`handleRefreshAuth` 原样交回现有凭据并把 `NextRefreshAfter` 推远 24 小时（上游不发 refresh token，无法自助续期），`Metadata` 原样回显再补 `type`，防止 `note`/`priority`/`disabled` 在刷新后丢失；`ID`/`FileName` 留空由宿主回填。
- **统一 `AuthData` 构造**：`authDataForLogin` 改走 `authDataFromStored`（与 `auth.parse` 同一份 `buildAuthFileJSON` 正文），登录轮询落盘形态与凭据文件一致。

### 涉及文件

- 新增：`loomy/auth_parse.go`、`test/loomy/auth_parse_test.go`
- 修改：`loomy/registration.go`、`loomy/login.go`、`loomy/config.go`、`loomy/VERSION`、`loomy/CHANGELOG.md`

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿（哨兵 `t.Fatal` 证实新测试真实执行）
- `code_rules_gate.py --root . --diff-only`：全 PASS
- 生产 0.1.4 热重载后真实书签端到端：回调页 `ok:true`，`/accounts` count=1，落盘 `loomy-*.json` 存在且可解析

## 0.1.3 (2026-12-21)

### 新增

- **豆包式书签回调登录**：用户在 Loomy 网页版用手机号 + 验证码登录后，点一下书签栏里的「Loomy 一键授权」，书签在 `loomy.xunfei.cn` 页面上下文内同源 `fetch` 调换票接口 `/api/workspace/auth/model-session`（HttpOnly Cookie 自动携带），拿到 `session` 与 `userId` 后跳回插件回调页 `/v0/resource/plugins/loomy-provider/login/callback` 完成落盘。
  - 新增 `/login/callback` resource 路由（`loomy/management.go` 登记 + `handleManagement` 分派）与 `handleLoginCallback` / `loginCallbackShell` 接收页；
  - 书签为**固定书签**（不带 state，装一次长期复用）；带 state 的宿主弹窗通过 `adoptPendingLoginSession` 认领结果自动关闭；
  - session 与 userId 走 `X-Loomy-Session` / `X-Loomy-User` 请求头回传（fragment 不经服务端、不进访问日志）；落盘前 `verifySession` 做一次轻量 `GET /models` 探活（401/403、非 200、200+鉴权业务码均拒绝）；
  - 书签 origin 用 `__CPA_ORIGIN__` 占位符 + 页面 `location.origin` 替换（反代/端口自然生效），经 `jsLiteral` 注入避免引号破坏；
  - cookie 粘贴兜底保留（仅带 state 的桥接页渲染；固定书签入口隐藏，避免提交必 400）。

### 修复

- **`expiresAt` 数字解析导致换票必败**：上游 `/api/workspace/auth/model-session` 真实返回的 `expiresAt` 是毫秒数字（如 `1798962717796`），原 `string` 声明让 `json.Unmarshal` 直接报 `cannot unmarshal number ... of type string`。新增 `flexString` 自定义类型同时接受 JSON 数字与字符串，并由 `normalizeExpiresAt` 把毫秒数字归一成 RFC3339。
- 轮询等待文案从「等待在桥接页粘贴 cookie」改为书签授权引导。

### 涉及文件

- 修改：`loomy/login.go`、`loomy/management.go`、`loomy/workspace.go`、`loomy/config.go`、`loomy/VERSION`
- 新增：`test/loomy/login_callback_test.go`

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿（哨兵验证新测试确进编译）
- `code_rules_gate.py --root . --diff-only`：HEADER / HARDCODE / TEST-COMPANION 全 PASS
- 真实浏览器验证：桥接页书签 href 的 `__CPA_ORIGIN__` 已替换为实际 origin、无残留占位符、`new Function` 语法可解析；回调页读 hash + 请求头回传 + `replaceState` 清 fragment 链路可用

## 0.1.2 (2026-12-21)

### 修复

- **生产 `/v0/resource/plugins/loomy-provider/login` 404（登录入口打不开）**：宿主的 resource 路由只放行 `managementRegistration().Resources` 里显式登记过的路径，`/panel` 之外一律在宿主层直接 404（同机 `doubao-provider` 的 `/login`、`/login/callback` 因已登记而 200，未登记的 `/callback` 同样 404）。loomy 的 `Resources` 此前只登记了 `/panel`，导致宿主登录弹窗打开的桥接页 URL 拿不到页面。
  - `loomy/management.go` 的 `Resources` 补登记 `/login` 与 `/login/submit`；
  - `test/loomy/loomy_test.go` 增加资源登记断言（`/panel` + `/login` + `/login/submit` 必须在 `Resources` 里），防回归。

### 涉及文件

- 修改：`loomy/management.go`、`loomy/VERSION`、`loomy/config.go`、`test/loomy/loomy_test.go`
- 新增：无

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿
- `code_rules_gate.py --root . --diff-only`：HEADER / HARDCODE / TEST-COMPANION 全 PASS

## 0.1.1 (2026-12-20)

### 修复

- **管理中心插件图标缺失**：`pluginRegistration()` 的 `pluginapi.Metadata` 未填 `Logo`，CPA 管理中心与登录弹窗都取不到图标。新增 `pluginLogoURL` 常量指向仓库自托管 `assets/icons/Loomy.png`，`Metadata.Logo` 与 `handleStartLogin` 的 `Metadata["logo"]` 同时补上（对齐 doubao / workbuddy 惯例）；图标取自 Loomy 官方 favicon `https://loomy.xunfei.cn/icon.png`（512×512）并缩放到 256×256。
- **管理面板每次都要手输管理密钥**：面板只读自己的 `loomy.mgmt.key`，既不读 CPA 主面板的 `cli-proxy-auth`，也不读 `?key=` 参数。按 `workbuddy/panel.html` 的三层回退重做密钥获取：`sessionStorage` → CPA 主面板 localStorage（`enc::v2::` / `enc::v1::` XOR+base64 解密取 `state.managementKey`，仅 iframe 嵌入时启用）→ `?key=`（读后 `history.replaceState` 抹掉）→ 手工输入；进入面板前用 `/accounts` 做一次探测，失败才回落到输入框。

### 涉及文件

- 新增：`assets/icons/Loomy.png`、`loomy/CHANGELOG.md`
- 修改：`loomy/config.go`（`pluginVersion` 0.1.1、新增 `pluginLogoURL`）、`loomy/plugin.go`（`Metadata.Logo`）、`loomy/login.go`（登录元数据 `logo`）、`loomy/panel.html`（三层密钥获取 + `probeStoredKey`）、`loomy/VERSION`

### 验证

- `node --check` 面板 `<script>`：`JS_SYNTAX_OK`
- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿
- `code_rules_gate.py --root . --diff-only`：HEADER / HARDCODE / TEST-COMPANION 全 PASS

### 已知限制

- `scan_test_pollution.py --root . --diff-only` 在本机因仓库根遗留 0 字节 `nul` 文件导致 ripgrep 退出码 2（既有限制 `BLK-02`），与本版改动无关。
