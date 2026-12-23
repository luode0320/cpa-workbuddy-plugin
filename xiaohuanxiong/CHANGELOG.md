## 0.1.9 (2026-12-24)

### 新增

- **打开面板自动签到**：首屏 `GET /credits` 完成后，对 `daily_point_claim.status == claimable`（且 `enabled != false`）的账号自动顺序触发一次「账号签到」，与手动点击共用 `runCheckinWithCaptcha`（面板内置阿里云验证码 SDK 产出真实 `captcha_param`，不伪造验证码，DEC-10 不变）。
  - 工具栏新增「自动签到」开关（`#autoCheckinToggle`），默认开启，状态存 `sessionStorage`（`shangtang-auto-checkin`，关闭写 `0`）；关闭后仅保留手动「账号签到」按钮。
  - 自动签到每个会话只执行一次（`autoCheckinDone` 防重），签到成功后统一刷新一次 `/credits` 让汇总与徽章回到最新；`/credits` 失败或无 `claimable` 账号时不发起任何签到请求。
  - 已签到（`claimed`）、验证码失败（`captcha_invalid`）等情况由既有 `showCheckinFeedback` 提示，不额外弹窗。

### 涉及文件

- 修改：`xiaohuanxiong/panel.html`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/main.go`、`xiaohuanxiong/CHANGELOG.md`、`README.md`
- 修改：`test/xiaohuanxiong/panel_accounts_repro.mjs`、`test/xiaohuanxiong/registration_test.go`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_accounts_repro.mjs`、`panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_test_model_repro.mjs` PASS（新增自动签到断言：`autoCheckinItems`、`accountNeedsAutoCheckin`、`autoCheckinToggle`）
- 真实 Chrome + 本地 mock 管理 API 验证：开关开启时打开面板自动发出 2 次 `POST /checkin`（请求体均含真实 `captcha_param` 与各自 `auth_index`），账号卡显示「签到成功，获得 300 积分」；关闭开关后重载仅 1 次 `GET /credits`、0 次 `/checkin`，开关态为 false


## 0.1.8 (2026-12-24)

### 新增

- **账号卡展示「授权到期」时间**（对齐 workbuddy 面板）：
  - 后端：`xiaohuanxiong/credits_handler.go` 的 `creditsItem` 新增 `expires_at`（RFC3339 UTC）字段，由凭据 `expires_at`（Unix 秒）经 `authExpiresAtRFC3339` 转换，未知时为 0 返回空串不下发；`/credits` 与 `/accounts` 两个接口均下发该字段。
  - 前端：`xiaohuanxiong/panel.html` 新增 `fmtCST` 按北京时间格式化，账号卡在 `user_id` 行下方新增「授权到期 YYYY-MM-DD HH:mm:ss」行（续期后自动更新），与 workbuddy 账号卡同口径。

### 涉及文件

- 修改：`xiaohuanxiong/credits_handler.go`、`xiaohuanxiong/management.go`、`xiaohuanxiong/panel.html`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/main.go`、`xiaohuanxiong/CHANGELOG.md`、`README.md`
- 修改：`test/xiaohuanxiong/credits_query_test.go`、`test/xiaohuanxiong/panel_accounts_repro.mjs`、`test/xiaohuanxiong/registration_test.go`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_accounts_repro.mjs`、`panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_test_model_repro.mjs` PASS
- `fmtCST` 动态验证：`2027-01-01T00:00:00Z` → `2027-01-01 08:00:00`（北京时间），Unix `1800548591` → `2027-01-22 00:23:11`，空串 → 空串
- 静态核验：`renderAccountCard` 含 `expires_at`「授权到期」行；`<style>` 无硬编码色值；`<script>` 恰好 2 个


## 0.1.7 (2026-12-23)

### 改进

- **面板 UI 对齐 workbuddy**：`xiaohuanxiong/panel.html` 视觉与结构对齐 `workbuddy/panel.html`，全部配色沿用既有三套主题 token（未新增 token，`<style>` 剥离 `:root` 后无硬编码色值）。
  - 工具栏：「刷新积分」按钮增加忙碌态与右上角 toast 反馈；新增过滤栏 `#filterBar`（全部 / 可用 / 耗尽 / 未知 / 已签到，各带计数）。
  - 汇总卡：重写为 `.summary` 卡片（标题随当前筛选切换口径，7 格指标：总积分 / 可用积分 / 已用积分 / 额度池 / 未知积分账号 / 消耗占比 / 更新时间）+ 可用进度条 `.pb`，保留 `total`、`unknown_count`、`updated_at` 字段消费。
  - 账号卡：标题右侧徽章区（耗尽 / 未知 / 已签到 / 每日 points 或 shangtang）、等宽单行 `.uid`、两端对齐虚线 `.row`、积分进度条；已签到账号显示 `.done[disabled]` 按钮；新增 `.toasts` 右上角提示栈与 `.spin` 忙碌态。
  - 弹窗：模型测试 / 账号登录 / 导入三个弹窗统一改为 `.modal-hd` / `.modal-bd` / `.modal-ft` 三段式，加 `role="dialog" aria-modal="true"`、右上角关闭按钮与点击遮罩关闭。

### 修复

- **补齐单账号「刷新」按钮**：每张账号卡新增 `data-action="refresh-account"` 的「刷新」按钮，调用 `GET /credits?auth_index=<auth_index>` 仅刷新该账号积分，合并回 `lastCredits.items` 后同步重绘汇总卡与账号卡并弹 toast「积分已刷新」/「刷新失败」。

### 涉及文件

- 修改：`xiaohuanxiong/panel.html`、`xiaohuanxiong/main.go`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`、`README.md`
- 修改：`test/xiaohuanxiong/registration_test.go`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_accounts_repro.mjs`、`panel_test_model_repro.mjs` PASS
- 真实浏览器（本机 Chrome + 本地 mock 管理 API）验证：首屏渲染账号卡、汇总卡与 5 个过滤标签计数；单卡「刷新」后该卡积分与汇总同步更新并弹 toast；过滤标签切换后汇总口径同步；工具栏「刷新积分」带忙碌态与 toast；三个弹窗新样式正常
- 静态核验：`<style>` 剥离 `:root` 后无硬编码色值；`<script>` 恰好 2 个


## 0.1.6 (2026-12-23)

### 修复

- **面板「账号签到」提示需要验证码**：插件在缺少 `captcha_param` 时返回 `captcha_required` 与上游真实行为一致（空/缺字段上游返回 400/100000），并非拦截逻辑错误；桌面端「无需验证码」是因为客户端内嵌阿里云验证码 2.0 SDK 无感产出 `captcha_param`。现面板内置同一套官方阿里云验证码 SDK（SceneId `1pkmy0x3`、prefix `hk1r5l`、popup 模式），点击「账号签到」时先由 SDK 产出一份真实 `captcha_param` 再随 `/checkin` 透传给上游，不伪造验证码（符合 DEC-10）；验证码被上游判为 `captcha_invalid` 时自动重取并重试一次；SDK 在成功回调后的极短窗口内会忽略连续触发，重触发间隔至少 400ms 并在总超时 15s 内循环重试。`captcha_required` 仅保留为 SDK 未产出验证码时的兜底提示。

### 涉及文件

- 修改：`xiaohuanxiong/panel.html`、`xiaohuanxiong/main.go`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`、`README.md`
- 修改：`test/xiaohuanxiong/registration_test.go`、`test/xiaohuanxiong/panel_accounts_repro.mjs`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_accounts_repro.mjs`、`panel_test_model_repro.mjs` PASS
- 真实浏览器端到端（本地 mock 管理 API + 官方 SDK）：独立页与 iframe 嵌入两种场景均取得真实 `captcha_param`（JSON 含 certifyId/deviceToken/data/sceneId）并签到成功；`captcha_invalid` 场景自动重取验证码重试成功

## 0.1.5 (2026-12-23)

### 修复

- **面板账号区空白**：shangtang 面板的 `panelApi` 与导出 ZIP 请求没有携带 `Authorization: Bearer <management key>`，浏览器中从 CPA 主面板 iframe 访问 `/v0/management/plugins/shangtang-provider/credits` 会返回 401，导致账号卡列表为空（实际凭据已成功落盘，认证文件管理里可见）。现补齐与 workbuddy 面板同源的管理密钥获取：从 CPA 主面板 `localStorage` 的 `cli-proxy-auth` 解析（兼容 v1/v2 混淆格式）、`?key=` 参数与 sessionStorage 兜底，面板内增加手工输入 management key 的 `authBox`；所有管理 API 请求与 ZIP 导出统一携带 Bearer 头，401 时自动展示密钥输入提示。

### 涉及文件

- 修改：`xiaohuanxiong/panel.html`、`xiaohuanxiong/main.go`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`
- 修改：`test/xiaohuanxiong/panel_accounts_repro.mjs`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_accounts_repro.mjs`、`panel_test_model_repro.mjs` PASS

## 0.1.4 (2026-12-22)

### 修复

- **授权页登录拿不到授权码**：官方授权页在 `login_source=desktop` 下默认只回调客户端深链 `office-raccoon://auth/callback?code=...`，浏览器地址栏不会出现可复制的回调地址，导致桥接页与面板拿不到授权码、登录无法完成。现改用官方支持的 `desktop_callback=loopback` 模式：登录 state 改为 64 位小写十六进制（满足 `^[a-f0-9]{64}$`），授权页 URL 追加 `desktop_callback=loopback`、`redirect=http://127.0.0.1:<端口>/auth/callback` 与 `state`，端口由 state 确定性派生（49152–65535，本机无需监听）；授权页点击「确认授权」后浏览器跳转到该回环地址并提示无法访问，地址栏保留含 `code` 的完整地址，用户复制粘贴回桥接页或面板即可完成登录。旧 `office-raccoon://` 深链与裸授权码仍兼容提取。
- **桥接页与面板文案同步**：提示用户点击「确认授权」并复制地址栏完整回调地址，placeholder 更新为 `http://127.0.0.1:<端口>/auth/callback?code=...&state=...`。

### 涉及文件

- 修改：`xiaohuanxiong/auth_login.go`、`xiaohuanxiong/oauth_bridge.go`、`xiaohuanxiong/management.go`、`xiaohuanxiong/panel.html`、`xiaohuanxiong/main.go`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`
- 修改：`test/xiaohuanxiong/auth_test.go`、`test/xiaohuanxiong/oauth_bridge_test.go`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 哨兵测试证实新增 loopback 断言进入编译（shim 输出 FAIL）后已恢复并重跑全绿
- 面板行为校验脚本 `panel_login_repro.mjs`、`panel_theme_repro.mjs`、`panel_accounts_repro.mjs`、`panel_test_model_repro.mjs` PASS

## 0.1.3 (2026-12-22)

### 修复

- **中文展示名统一为 shangtang**：宿主注册元数据 `metadata.name`、面板标题与提示文案、管理资源描述、登录桥接页文案全部由「小浣熊」改为 `shangtang`；上游授权页 `appname=办公小浣熊客户端` 为官方固定参数，保持不变。
- **启用后其它渠道请求 500**：宿主只要发现任一插件声明 `scheduler` 能力，就会把全站选号都交给该插件；此前本插件的 `scheduler.pick` 在候选集里没有本插件账号（请求其它 provider，例如 `deepseek-flash`）时返回 `no_available_account` 错误封包，宿主收到后直接让整条请求返回 500 `no available shangtang-provider account`，把其它渠道全部阻断。现改为：候选集里没有本插件账号时返回 `Handled:false` 交还宿主内建调度器；混合候选里本插件账号全不可用时同样返回 `Handled:false` 不阻断其它 provider；只有候选集全为本插件账号且都不可用时才返回无可用账号错误。

### 涉及文件

- 修改：`xiaohuanxiong/scheduler.go`、`xiaohuanxiong/main.go`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`
- 修改：`xiaohuanxiong/panel.html`、`xiaohuanxiong/oauth_bridge.go`、`xiaohuanxiong/management.go`、`xiaohuanxiong/auth_store.go`、`xiaohuanxiong/billing.go`、`xiaohuanxiong/checkin.go`、`xiaohuanxiong/chat.go`、`xiaohuanxiong/identity.go`、`xiaohuanxiong/keepalive.go`、`xiaohuanxiong/panel.go`
- 修改：`test/xiaohuanxiong/failover_test.go`、`test/xiaohuanxiong/registration_test.go`、`test/xiaohuanxiong/auth_test.go`、`test/xiaohuanxiong/panel_*_repro.mjs`
- 修改：`README.md`、`.github/workflows/build.yml`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 哨兵测试证实新增调度断言进入编译（shim 输出 FAIL）后已恢复并重跑全绿

## 0.1.2 (2026-12-22)

### 修复

- **授权登录补齐回调闭环**：官方授权页在 `login_source=desktop` 下只会唤起小浣熊客户端（`office-raccoon://auth/callback?code=...`），不回传网页回调；宿主 `PollLogin` 的 metadata 也不携带授权码，导致登录轮询恒为 pending。现由插件新增宿主登录入口桥接页 `/v0/resource/plugins/shangtang-provider/login/bridge?state=`：`auth.login.start` 返回的 URL 指向该引导页，页内给出官方授权页链接与回调地址粘贴框，提交后由插件写入宿主格式回调文件 `.oauth-shangtang-provider-<state>.oauth`，`auth.login.poll` 轮询时读取并一次性消费（读后即删、state 常量时间校验），宿主随即将轮询判为成功并落盘凭据。
- **面板登录兼容**：面板弹窗说明官方授权页会唤起客户端，并允许直接粘贴 `office-raccoon://auth/callback?code=...` 完整地址；`/login/poll` 在未提交授权码时按 state 自取宿主回调文件，与宿主回调入口共用同一份消费逻辑，且只对存在待授权会话的 state 读取，避免误消费遗留回调文件。
- **插件图标**：`plugin.register` 的 `metadata.logo` 指向仓库自托管图标 `assets/icons/Shangtang.png`，`registry.json` 条目同步补 `logo` 字段，管理界面不再缺图标。

### 涉及文件

- 新增：`xiaohuanxiong/oauth_bridge.go`、`test/xiaohuanxiong/oauth_bridge_test.go`、`assets/icons/Shangtang.png`
- 修改：`xiaohuanxiong/auth_login.go`、`xiaohuanxiong/management.go`、`xiaohuanxiong/main.go`、`xiaohuanxiong/panel.html`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`
- 修改：`test/xiaohuanxiong/auth_test.go`、`test/xiaohuanxiong/registration_test.go`
- 修改：`registry.json`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板行为校验脚本 `panel_login_repro.mjs`、`panel_theme_repro.mjs` PASS

## 0.1.1 (2026-12-22)

### 修复

- **管理路由与资源路由注册补上 Handler**：宿主 `normalizeManagementRoute` 与 `normalizeResourceRoute` 以 `Handler != nil` 判定路由有效，缺失时整条路由被静默跳过。此前 `managementRoute` / `resourceRoute` 未设置 Handler，导致 `/v0/management/plugins/<id>/*` 全部 404、面板资源 `/v0/resource/plugins/<id>/panel` 返回 502。现为两类路由补齐非空 Handler（本地适配器实现 `pluginapi.ManagementHandler`，仅满足有效性判定，经宿主 RPC 时仍由宿主注入真正的适配器）。
- **插件标识改名**：`providerName` 从 `xiaohuanxiong` 改为 `shangtang-provider`，与插件 ID 逐字一致，管理路由前缀、资源路由前缀、面板 API 基址、auth 文件名前缀与积分快照文件名随之统一。auth 文件名形如 `shangtang-provider-<uid>.json`，快照名为 `shangtang-provider-credits.json`。
- **发布与文档登记同步**：`build.yml` 的 tag 触发、workflow_dispatch 选项、构建矩阵与 Release 展示名，`registry.json` 的插件 id 与资产 URL，README 插件表行均已改为 `shangtang-provider`。

### 涉及文件

- 修改：`xiaohuanxiong/main.go`、`xiaohuanxiong/management.go`、`xiaohuanxiong/auth_store.go`、`xiaohuanxiong/credits_snapshot.go`、`xiaohuanxiong/scheduler.go`、`xiaohuanxiong/executor.go`、`xiaohuanxiong/panel.html`、`xiaohuanxiong/VERSION`、`xiaohuanxiong/CHANGELOG.md`
- 修改：`test/xiaohuanxiong/` 下 7 个测试与 1 个 Node 校验脚本的断言字面量
- 修改：`.github/workflows/build.yml`、`registry.json`、`README.md`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿
- 面板 4 个 Node 行为校验脚本全部 PASS

## 0.1.0 (2026-12-21)

### 新增

- **插件骨架与宿主注册**：以 `xiaohuanxiong` 为 provider 标识注册插件，提供 8 项配置字段、8 项能力键与 `panel` 资源条目，实现 `plugin.register`、`plugin.reconfigure`、`plugin.oauth.*`、`plugin.models.*`、`plugin.executor.*` 与 `plugin.management.*` 等宿主 RPC 分派。
- **上游协议层**：封装小浣熊（xiaohuanxiong.com）的登录、刷新、模型目录、对话与积分接口，统一指纹请求头与按账号稳定的设备标识。
- **鉴权与凭据刷新**：支持小浣熊账号登录与 token 刷新，凭据落盘到宿主 auth 目录，遇到 401 时按账号自动刷新后重试。
- **对话执行与流式转发**：OpenAI 兼容 chat completions 执行器，支持流式与非流式，按模型规格自适应 `max_tokens` 与推理参数。
- **模型目录与动态缓存**：拉取上游模型目录并按账号分片缓存，输出 `xiaohuanxiong/` 前缀模型。
- **积分快照与账单**：账号积分双落盘（auth 文件 + sidecar 快照），提供积分汇总与账单查询接口。
- **续期与每日签到**：8 小时主动续期与每日签到调度，支持配置续期间隔与自动续期开关。
- **失败冷却与调度**：账号级阶梯冷却与故障切换，冷却期间跳过该账号。
- **控制面板**：账号卡、积分汇总卡、续期/签到状态、选模型测试与导入导出，主题与既有插件面板对齐。
- **导入导出与文档登记**：整库导出与导入（文档结构版本 1），README 插件表登记。

### 涉及文件

- 新增：`xiaohuanxiong/`（`VERSION`、`main.go`、`executor.go`、`stream.go`、`panel.html` 等 30 个源文件）、`test/xiaohuanxiong/`
- 修改：`README.md`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿，76 用例通过、失败 0、跳过 0
- 面板 4 段内嵌脚本 Node 语法校验通过
- `code_rules_gate.py --root . --diff-only`：PASS；`scan_test_pollution.py --diff-only`：POLLUTION: PASS
