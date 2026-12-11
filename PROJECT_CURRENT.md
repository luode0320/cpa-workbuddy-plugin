# 项目当前状态

## 目标与范围

- 目标：维护 CLIProxyAPI (CPA) 的 Go 原生插件套件 `cpa-workbuddy-plugin`（涵盖 10 大 AI 服务商 Provider + 1 统一用量统计插件，共 12 插件），提供多账号管理、动态模型发现、流式转发、专属现代管理控制台、扫码/Token 登录、保号巡检与统一 token 用量统计分析服务。
- 范围：仓库内 12 大插件体系的代码实现、单元测试、资产构建、发布流水线、registry 元数据同步等：
  1. `workbuddy-provider`：腾讯 CodeBuddy（国内版与 Global 版）；
  2. `workbuddy-ai-provider`：WorkBuddy AI（独立国际版）；
  3. `traework-provider`：Trae SOLO（字节跳动海外/国内 AI IDE 客户端）；
  4. `qoderwork-provider`：QoderWork（阿里通义灵码衍生国内版）；
  5. `qoder-ai-provider`：Qoder AI（国际版 qoder.com，含 UMID 协议支持）；
  6. `cursor-provider`：Cursor（cursor.sh，Connect-RPC 协议与会话连续性）；
  7. `zcode-provider`：ZCode（BigModel Coding Plan，Anthropic 兼容与客户端真实指纹 mimic）；
  8. `copilot-provider`：GitHub Copilot（设备码 OAuth / 内部令牌保活 / VS Code Copilot Chat 指纹模拟）；
  9. `coze-provider`：扣子 Coze（claw 对话 / WS 真流式 / 生图与积分路由红线）；
  10. `qwenwork-provider`：千问办公（Device Flow + PKCE / MaaS 短票据）；
  11. `workbuddy-token-usage`：统一 Token 用量统计与实时看板服务；
  12. `doubao-provider`：豆包工作模式（agent_mode=1 PC 客户端管线）+ 网页链路兼容别名 `doubao/web`（agent_mode=2，供未投放工作模式的账号使用，无法指定具体模型）；DeepSeek V4 / Kimi K3 / GLM 5.3 直连；书签一键授权（采集 `s_v_web_id` 作真实 `fp`）/ Cookie 导入 + device_id 派生；面板测试只下发插件别名目录。
- 非范围：CLIProxyAPI 核心服务本体；跨项目文件修改。
- 已下线插件：`gemini-provider`（2026-10-11）、`notion-provider`（2026-10-22）。**`doubao-provider` 2026-10-22 下线、2026-11-14 以工作模式 0.1.7 重新上线；0.1.8 面板重写与导入导出、0.1.9 书签一键授权、0.1.11 测试模型改别名目录 + conversation_mode 改整数、0.1.19 出站 session 组过滤（后被 0.1.21 撤销）、0.1.20 错误码文案改写、0.1.21 真实设备指纹 `s_v_web_id` 采集、0.1.22 新增网页链路别名 `doubao/web`、0.1.31~0.1.38 多账号会话粘性/拒答态/封面图/msToken 自动续期/空闲保活、0.1.39 吸收 ChinaCPA 视频生成逻辑 —— 均已上线并热重载，生产 `active_version=0.1.39`（2026-11-25）。**

## 项目概况

- **当前会话（2026-12-11 16:00 - ）：minimax-provider 0.2.5：授权账号令牌自动续期 + 每日主动续期，已发布并热重载**：
  - **需求**：登录授权账号的 refresh_token 早已落盘却从未使用，access_token 过期后签到与额度查询只报「登录已过期」，只能人工重新授权；并追加要求「主动提前续期，例如每天都续期」。
  - **上游契约取证**：以 MiniMax-AI/minimax-code 源码为唯一依据 —— `packages/oauth-core/src/endpoint-config.ts` 的 tokenEndpoint = `{account}/oauth2/token`（cn=`account.minimax.cn`、io=`account.minimax.io`）；`oauth-client.ts` 的 `refreshToken()` 以 `application/x-www-form-urlencoded` 提交 `grant_type=refresh_token` + `refresh_token` + `client_id=mcode-public` + `scope=agent.default` + `audience=agent-backend`，`parseTokenGrant` 在响应缺 refresh_token 时沿用旧值。这是与设备码轮询（JSON）唯一的关键差异。
  - **实现**：新增 `minimax/internal/plugin/oauth_refresh.go`（`ensureOAuthToken`、`renewOAuthTokenForRetry`、`refreshOAuthToken`、`requestOAuthRefresh`、`saveOAuthRecord`、`oauthTokenNeedsRefresh`）；写回用宿主 `AuthSave`，Name 取 `record.ID + ".json"` 与既有登录/导入口径一致；并发以「全局串行锁 + 30 秒去重 memo」收敛为一次真实请求，避免 refresh_token 互相作废。
  - **接入三条链路**：`fetchSignin`、`fetchOAuthMembership`、`fetchOAuthRemains` 开头先 ensure；401/403 先续期再重试一次，续期失败统一返回 `errOAuthExpired`「登录已过期，请重新授权」。「每天续期」= 24h 保底条件 + 到期前 10 分钟提前量，不新增后台定时器。
  - **面板口径分离**：`panelAccount.TokenExpiresAt` 仅 oauth 账号由 `record.ExpiresAt` 填充并单独渲染「令牌到期」，`quotaSnapshot.ExpiresAt` 明确为订阅到期（`token_plan_expires_at`），两者不再混用同一字段。
  - **脱敏**：refresh_token 与新 access_token 不进日志、不进错误信息。
  - **验证**：`go build ./...`、`go vet ./internal/plugin/`、`go test ./internal/plugin/ ./internal/config/ -count=1` 全绿（plugin 16.252s / config 0.171s）；新增 `oauth_refresh_test.go` 6 例（写回+重试一次、续期失败保留原文案、缺 refresh_token 不发起续期、到期前主动续期、24h 每日续期、令牌新鲜不续期）；`doc/6-review/2026-12-11_1652_授权账号令牌自动续期_6-review.md` 结论 `STYLE: PASS`。
  - **发布与生产**：commit `7024e01`（11 文件 +640/−39）→ tag `minimax-provider-v0.2.5` → run `48743114956` Test 矩阵全绿、5 平台 success（darwin/arm64 仍 cancelled）Release success → ALL CHECKSUMS OK → `publish-assets.py --allow-missing`（5 artifacts）→ registry `22783b3` → `install?version=0.2.5` 200 `restart_required=false` → `plugin hot reloaded active_version=0.2.5 retired_version=0.2.4`；落盘 `plugins/linux/amd64/minimax-provider-v0.2.5.so` sha256 `6c0477c2…26b9`（7715616B），与 Release `minimax-provider_0.2.5_linux_amd64.zip`（sha256 `137cfdfe…87ad7`，与 registry 声明一致）内 `.so` 逐字节相同，容器未重启。
  - **运维要点**：生产插件商店安装需要管理密钥，位于宿主配置 `/usr/local/src/cli-proxy-api/config/config.yaml` 的 `workbuddy-provider.cpa_management_key`；调用必须让远端脚本自读该值并以 `curl --header @-` 从 stdin 传入，密钥不进命令行、不回显。
  - **未取证**：真实授权账号的「令牌过期 → 自动续期」仍需线上真实过期场景（或手工调早 expires_at）端到端确认；逻辑分支已由单测覆盖。
- **当前会话（2026-12-11 16:00 - ）：minimax-provider 0.2.4：授权保存失败 + 授权账号积分/签到/检查，已发布并热重载**：
  - **三个反馈**：① 授权确认后仍报「保存登录凭据失败：宿主拒绝了该凭据」；② 授权账号看不到积分余额；③ 没有单独签到按钮、没有账户模型测试。
  - **根因**：宿主 `host.auth.save` 先调插件 `ParseAuth`，报错即整次保存失败；`ParseAuth` 只认 `api_key`，OAuth 记录（只剩 `access_token`）必然失败，又被 `HostBridge.AuthSave` 脱敏成「宿主拒绝了该凭据」。`ResolveKeyType` 不认识 `oauth`，把授权账号抹成「即付即用」，`key_type === "oauth"` 才渲染的「签到」按钮因此永不显示。
  - **额度真相**：授权账号无开放平台 API Key，不能走 `/v1/token_plan/remains`；官方账号侧链路是 `POST /matrix/api/v1/commerce/get_membership_info`（`agent.minimaxi.com|io`）取 `op_credit_summary.total_remaining_amount` 与 `op_group_id`，再带 `X-Group-Id` 查 `www.minimaxi.com/v1/api/openplatform/coding_plan/remains?business=Agent&device_platform=desktop`。
  - **边界**：授权账号不走开放平台推理且官方源码未给出其推理端点 ⇒ 「探活」改名「检查授权」，用签到状态验证登录有效性，不声称可做模型推理。`POST /v0/management/auth-files` 不经过 `ParseAuth`，不能代理验证 `host.auth.save`。
  - **发布与生产**：commit `5d3bd57` → tag `v0.2.4` → run `48739957384` Release success（darwin/arm64 仍 cancelled）→ ALL CHECKSUMS OK → `publish-assets.py --allow-missing`（5 artifacts）→ registry `825b146` → `install?version=0.2.4` 200 `restart_required=false` → `hot reloaded active_version=0.2.4 retired_version=0.2.3`，落盘 `.so` sha256 `36af5dbd…b7595`（7694880B）与 Release zip 一致。
  - **未取证**：真实授权是浏览器内设备码登录，本机无法端到端复现；仍需用户点一次「登录授权」最终确认。
- **当前会话（2026-12-11 14:00 - ）：minimax-provider 0.2.3：面板国内区登录失败 + OAuth 默认国际站，已发布生产并热重载**：
  - **两个用户反馈**：① 面板「国内区」点登录报 `Failed to execute 'json' on 'Response': Unexpected end of JSON input`；② MiniMax OAuth 默认打开国际站 `account.minimax.io`。
  - **根因**：① 面板请求 `POST /v0/management/plugins/minimax-provider/auth-url?region=cn` —— 该路径既未在 `managementRegistration()` 注册，也不是宿主插件 OAuth 入口（宿主契约是 `GET /v0/management/<plugin-id>-auth-url`），宿主回空 404，前端裸 `resp.json()` 抛错；② `plugin.go` 的 `auth.login.start` 无 region 时回落 `m.cfg.Region`，而 `DefaultRegion = RegionGlobal`，覆盖了 0.2.1 承诺的默认国内版。
  - **修复**：面板改走插件自有路由 `POST /login/start` + `POST /login/poll`（`completeDeviceLogin` 内部已 `bridge.AuthSave` 落盘，不依赖宿主 metadata 行为）；`config.go` 增 `regionExplicit` + `LoginRegion()`，仅「显式配置 region」才用配置值，未配置时登录默认 cn（`DefaultRegion` 不动，保持 API Key 转发默认 global）。
  - **发布链路阻塞与解法（本轮最大收获）**：tag 触发连续 3 次 `Release` skipped —— `darwin/arm64`（`macos-14`）每次 0 秒 cancelled、`runner_name` 为空；根因是 `release.if` 要求 `build` 与 `build-cross` 双双 success，而 `allow_partial` 只在 `workflow_dispatch` 生效。**证据：仓库所有历史 Release 都只有 5 平台，从未有 `darwin_arm64`** ⇒ 该平台长期不可用，release 一直靠手动 dispatch 绕过。经用户授权改 `.github/workflows/build.yml`：tag 触发时允许「至少一个平台 success，另一个为 success 或 cancelled」，`failure`/`skipped` 仍阻断；缺失平台写入 `assemble` step output 并在 Release notes 显式列出。
  - **发布与生产**：commit `414fc43`（代码，9 文件 +250/−20）→ `c822a35`（workflow）→ tag `minimax-provider-v0.2.3` 重指 `c822a35` → run `48730277536`：darwin/arm64 仍 cancelled，其余 5 平台 success，**Release success**（新逻辑首次生效）→ `download-release-assets.py` ALL CHECKSUMS OK → `publish-assets.py --allow-missing`（5 artifacts）→ registry `4fb5b44` → `POST /v0/management/plugin-store/minimax-provider/install?version=0.2.3` 200 `restart_required=false` → `plugin hot reloaded active_version=0.2.3 retired_version=0.2.2`，落盘 `.so` sha256 `30b109b6…0b605b` 与 Release zip 逐字节一致，容器未重启。
  - **面板验证**：生产 `GET /v0/resource/plugins/minimax-provider/panel` 200 / 24484B，含 `login/start`、`login/poll` 各 1 处；`auth-url` 仅剩注释（「不依赖宿主 auth-url 入口」）。
  - **教训**：① GitHub macOS runner 0 秒 cancelled 是长期态而非偶发，`allow_partial` 不能只挂在 dispatch；② 无 GitHub token 时 `download-release-assets.py` 会被按 IP 限流 403，必须带 `GH_TOKEN`（知识库 `60-Secrets/account--github--luode0320.yaml`）；③ 生产容器内**没有 curl/wget/python**，管理 API 只能在宿主机 `127.0.0.1:8317` 调用；④ `GET plugin-store/*` 恒 404 不代表路由不存在，`POST .../install` 正常。

- **当前会话（2026-11-29 17:15 - ）：发布链路「假发布」根因 —— registry artifacts 未更新，插件字节从未真正升级**：
  - **发现过程**：token-usage 0.2.10 上线后 `.head` 文件未生成 ⇒ 怀疑新逻辑没跑 ⇒ 对比容器内 `.so` sha256：`v0.2.10` 与 `v0.2.9` **完全相同**（`d2ffba80…`），而本地 zip 内是 `46a99d19…`（与 Release checksums.txt 一致）。回查发现 **qwenwork v0.2.34 ≡ v0.2.32（`96a4fda1…`）、safeguard v0.1.16 ≡ v0.1.15（`7dcfc6f4…`）** ⇒ 三个插件的「升级」都只是换了文件名。
  - **根因链（两处叠加）**：① CI 的 `Sync registry.json version` **只改顶层 `version` 字段**，从不更新 `install.artifacts[*].{url,sha256,size}` ⇒ registry 出现「version=新、artifacts=旧」的矛盾态，宿主按 artifacts 下载旧 zip；② `scripts/publish-assets.py`（本该补这个缺口）要求 registry **凑满 6 个平台**才处理，而 `darwin/arm64`（`macos-14` runner）长期拿不到机器、按 `allow_partial` 发布时被丢弃 ⇒ registry 只有 5 个平台 ⇒ `--all-current` 对**每个**插件都 `continue`，一个都修不了。
  - **实证判据（新增，必须写进巡检）**：判断插件是否真的升级，**不能看 `hot reloaded active_version=`，要看容器内 `.so` 的 sha256 是否与本版本 Release zip 内的 `.so` 一致**。本次三个插件都出现过「日志报新版本、字节是旧版本」。
  - **修复**：`publish-assets.py` 平台校验改为「以 registry 现有平台为集合，必须是 PLATFORMS 的非空子集」；跑 `--all-current` 把 **14 个插件**的 artifacts 全部对齐到各自 version（不一致数 0）。重装后三个插件 sha256 全部变化，token-usage 与本地 zip **逐字节一致**。
  - **Go c-shared 陷阱（新增）**：磁盘 `.so` 换成新字节后，**热重载仍跑旧代码**（`store open: version=0.2.9`）——同版本路径重装时 `dlopen` 返回同一 handle，镜像不可卸载（`loader_unix.go:188-192`）。**必须 `docker restart` 才能加载新字节**；重启后 `plugin loaded version=0.2.10` 且 `.head` 文件（562 字节）立即出现，证明新逻辑生效。
  - **部署后实测（新字节）**：并发 4 个请求首字 1.8/2.3/2.8/8.7s ⇒ **无串行排队**；串行 5 次 16.5/16.3/4.9/6.0/2.8s。慢请求归因证据：`input=204 cached=0` 且 `X-Envoy-Upstream-Service-Time=15974` vs 端到端 16.03s ⇒ 该条 100% 上游侧。
  - **token-usage 0.2.10 修复**：`loadFeedOffset` 只判断 `offset <= size` 识别「同一文件继续追加」，轮转后文件重新长过旧 offset 时会从中间读、前半段新记录永久丢失（新增用例复现：修复前 9 条只得 5 条，丢 4 条）。改为首行指纹 `feedHead`（4KiB）+ `.head` 持久化，两者都对上才采信 offset；读不到指纹时保守判不匹配（宁可重复导入，store 会去重）。
  - **2026-11-29 19:00 官方客户端逆向对照（解包 asar 515MB，分析 `out/main/main.js` 21MB）**：① `x-mm-client-request-id = turnId`（L4072）⇒ 每 turn 一个 ID，0.2.34 的改法方向正确；② `x-mm-client-trace-id = Go || crypto.randomUUID()`（L5868）⇒ 每 turn 随机，非会话级恒定；③ `DESKTOP_CLIENT_REQUEST_SOURCE="qwenwork_desktop"`、`DESKTOP_DEVICE_TYPE=windows`（L2698）与我们的 `maasClientRequestSource`/`maasDeviceType()` **取值完全一致**；④ `ALLOWED_HEADERS`（L3142）含 `x-qwenwork-app-mode` + 7 个 x-mm-* 头，官方也发 `traceparent`/`x-mm-device-ua`，我们的头集合**基本一致**；⑤ 官方走 `maas-v1` 时带 `managedCliAttribution` + `systemPrompt` / `promptText` / `executionMode` / `selectedSkillNames` / `userQuerySource` 等**结构化 CLI 请求体**，而插件发的是裸 `messages` —— 这是目前唯一未对照的结构性差异。**下一步**：需抓官方客户端实际出站请求体（用户交互触发）才能确认上游是否对结构化形态有不同处理成本。

- **当前会话（2026-11-29 14:49 - ）：qwenwork 0.2.34 首字慢真根因（会话级恒定 trace ⇒ 上游串行排队）+ 失败账号控制 + safeguard-killer 0.1.16 污点头剔除失效**：
  - **用户新前提（推翻上一轮结论）**：用**官方客户端直连同一账号没有这个问题、也不排队** ⇒ 残余首字慢**不是**上游侧，而是插件侧。这否定了上一轮「残余 >10s 判定为上游侧，插件侧无可干预空间」的收口。
  - **决定性证据（用量流逐条对照）**：同一会话、同模型 `minimax-m3.1-flash`、`input=166749`、**`cached=166656`（缓存命中 99.94%）**，首字仍 **40.3s**；上游自报 `X-Envoy-Upstream-Service-Time=19919`（仅 19.9s）⇒ 差额 20s 只能是**等待**。另一条同批次 `cached=166656` 首字 **155.0s**。缓存近满 ⇒ prefill 可忽略。
  - **根因**：0.2.25 把 `x-mm-client-request-id` / `x-mm-client-trace-id` 改成**会话级恒定**（假设「上游按这些头做实例亲和，每请求随机等于每请求换实例、KV 每次都要搬回本地」）。数据否定该假设：① 命中 ≥90% 组首字 >8s 占 **33.0%**，命中 <50% 组只占 **20.4%**（若真是 KV 没搬回，高命中应更快）；② 单个 `X-Mm-Trace-Id=1ec0cbb0…` 被 **86 条**慢请求复用（次高 37/31/30）⇒ 上游把不同请求当成**同一 turn**，而同一 turn 的并发请求是**串行排队**的；③ 输入压到 50K token 内首字 >8s 仍占 **12.4%** ⇒ 输入规模不是主因。
  - **修复**：`maasAffinityHeaders` 改回官方语义 —— `request-id`/`trace-id` **每请求唯一**（每次调用即独立 turn），`request-set` 保持会话级（官方语义是「同一对话的多轮」，不参与 turn 判定）。
  - **验证（关键反证）**：部署后并发 4 个请求首字 2.0/2.1/4.8/7.6s —— **无串行排队**（若排队，后发会叠加到 20s+）。极简 prompt 首字 3.3/9.8/5.7/5.3s 波动，8 次中位数 6005ms 未达绝对阈值 ⇒ 不误伤。
  - **失败账号控制（用户「频繁失败也是一种异常」）**：① 上游权威响应 `429 {"code":"balance_insufficient","type":"insufficient_quota"}` 未命中 `hardCreditMarkers`（只有 `insufficient credit`/`quota exceeded`）⇒ 被判**软限流**只走阶梯冷却、到期复活，5 个账号 24h 各 33~37 次尝试**全 429 零成功**却持续被调度；补 `balance_insufficient`/`insufficient_quota`/`insufficient balance`/中文余额文案。② 新增 `failoverQuarantineAfter=8` + `failoverQuarantineWindow=30m`，确定性故障号退出主循环。③ `slow_account.go` 只有相对判据（全池一起慢时基线同步抬高、无人判慢，生产 p90 14~15s 却仅 9 条冷却日志）⇒ 新增绝对判据 `slow_absolute_ttft_ms`（默认 8000，与相对判据是**或**关系）。④ `context_budget.go` 条数不足以删时改走 `clampMessagesToBudget` 正文截断保底（修 `dropped_messages=0` 却仍超预算）。
  - **safeguard-killer 0.1.16**：`http.Header.Del`/`Values` 只作用于 `CanonicalMIMEHeaderKey` 那**一个** map key，而插件 headers 来自 JSON 反序列化、保留原始大小写 ⇒ 小写 `x-cc-fallback-*`/`anthropic-beta` **既删不掉也读不到**，污点头外泄上游、危险 beta 直接透传（「剔除开关开了却仍连续拒答」的根因）。新增 `deleteHeaderFold`/`headerFoldValues` 遍历所有大小写变体。
  - **发布链路踩坑（新增，重要）**：① 宿主重启把 `.git/refs/heads/main` 与 `refs/remotes/origin/main` 写成 **41 个 NUL 字节** ⇒ `fatal: your current branch appears to be broken`；提交对象完好，按 `git ls-remote` 结果回写 ref 即恢复。② **本地 shim（CGO_ENABLED=0）会掩盖真实 cgo 下的测试竞态**：`safeguard-killer` 在 CI 稳定 panic `interface conversion: hostStreamEmit not hostModelRequest`（`forwardStream` goroutine 跨用例回调全局 `hostCall`），本地 20 次全绿；必须用 `golang:1.26` 容器 `CGO_ENABLED=1` 复现。③ `traework` 同类缺陷：`publishUsage` 的 goroutine 内部才读全局 `usageFeedPath`，用例返回后立即恢复全局 ⇒ 记录写进下一个用例的文件（`feed lines = 3, want 1`）。④ **tag 触发的 Release 永远 skipped**：`build` 矩阵里 `darwin/arm64`（`macos-14`）拿不到 runner 被 cancelled ⇒ `needs.build.result != success`；只能走 `workflow_dispatch` + `allow_partial=true`（且该输入是 **boolean**，传字符串会 422）。⑤ **Release job 只改本地 `registry.json` 后即发布，没有提交步骤** ⇒ 商店读到旧版本、`plugin_manifest_invalid` 装不上，必须手工补提交。
  - **产出**：qwenwork 0.2.34 / safeguard-killer 0.1.16 已发布（`linux_amd64` 等 5 平台产物齐全，`darwin_arm64` 因 runner 缺失按 allow_partial 丢弃），生产已 `hot reloaded active_version=0.2.34` / `loaded version=0.1.16`；新增 `credit_markers_test.go`、`context_clamp_test.go`、`header_fold_test.go`、`taint_headers_test.go`、`beta_header_fold_test.go`、`routing_contract_test.go`、`scripts/safeguard_killer_sentinel.py`（9 条变异全部 FAIL-HIT）。
  - **未闭环**：绝对慢判据的**真实触发**尚未观测到（8 次采样中位数 6005ms < 8000ms，样本不足）；`balance_insufficient` 硬判据需等下一个余额耗尽账号出现才能生产验证；上游 `X-Envoy-Upstream-Service-Time` 与端到端首字的**长期差额**（即「等待」占比）待定时巡检积累。
  - **⚠️ 后续修正（0.2.35/0.2.36 真上线后推翻本条「真根因」判断）**：本节写于「0.2.34 已部署」的**错误前提**下——当时 registry artifacts 仍指向 0.2.32，插件字节从未升级（见上条）。真正加载 0.2.34 后实测首字 p50 仍 **23847ms、>8s 占 92.5%** ⇒ **会话级恒定 trace 不是首字慢的根因**。逐条归因显示 `X-Envoy-Upstream-Service-Time` 占端到端 **88%~98%**，即使 `cache_ratio=0.997` 首字仍 23s；按 input 分桶统计，把输入压到 **50K token** 时首字 >8s 仍占 **20.4%**、压到 100K 仍 16.9% ⇒ **单靠压上下文无法把 >8s 归零**。0.2.35/0.2.36 保留的改动（摘要余额耗尽即停用账号、摘要链路加冷却闸门）修正的是**频繁失败换号**，不是首字慢。

- **当前会话（2026-11-28 23:45 - 2026-11-29 02:05）：qwenwork-provider 0.2.31/0.2.32「保留摘要」上下文压缩 —— 把被裁掉的语义还回模型**：
  - **起点**：0.2.30 用纯本地裁剪把上游实收输入钳到 ~153K token（用户原话场景「45~71 万 token、首字 30s/160s」结构性消除，残余首字>10s 13.3% 判定为上游侧）。**但裁剪的代价是被裁历史语义消失 ⇒ 长会话持续「失忆」**。
  - **官方真实做法（逆向证据）**：官方桌面客户端**不是本地裁剪，而是调模型做一次锚定摘要再注回历史**——客户端内嵌 opencode harness（`resources/agent-sdk/components/flash-cli/0.47.0-26112401/runtime/chunk-*.mjs` 的 `@opencode/SessionCompaction`）的 `d1()` 提示词模板、`a9`/`Hie` 锚定 Markdown 结构（Objective / Important Details / Work State / Next Move / Relevant Files）、`<prior-summary>` 滚动合并分支、role=user 的 `<conversation-checkpoint>` 注入形态、官方交替文本序列化（`[User]:`/`[Tool result]:`…）。
  - **本轮实现**：`qwenwork/context_summary.go`（新）——摘要缓存（会话键 → 条目，容量 256）、内容签名判定失效、官方对齐的提示词与注入形态、后台异步摘要（与主请求同会话同票据、共用账号在跑计数）；`context_budget.go` 抽出 `planContextTrim`（摘要需要「裁剪点下标」定位未覆盖区段）；`payload.go` 的 `prepareUpstreamBody` 改为返回 `{Body, Origin, SessionKey, Summary}`（会话键**在裁剪前、基于客户端原文**派生）；`main.go` 两个执行入口接线；`usage_config.go` 新增 `context_summary_enabled` / `context_summary_model` / `context_summary_max_chars`。
  - **关键取舍**：**摘要绝不阻塞首字**——当前请求照旧纯裁剪，摘要后台生成，**下一轮同会话命中并注入 checkpoint**（用一轮语义缺失换首字不变）。
  - **防串味**：摘要记录「被覆盖段的内容签名」，客户端一旦回退/改写历史 ⇒ 旧摘要立即作废（既不注入也不参与滚动合并）。
  - **0.2.32（生产暴露的缺陷）**：0.2.31 上线后同一会话 3 秒内生成**两份**摘要（`covered=1169` 两次）⇒ 根因是 `enqueueContextSummary` **无会话级去重**；代价是每次摘要带整段待摘要历史（约 46 万字符 / 13 万 token）重复烧上游额度，且每个任务占住一个**账号在跑槽位**、与主请求抢同一账号 ⇒ 直接抵消「不阻塞首字」的设计目标。修法：`claimContextSummarySlot` / `releaseContextSummarySlot` 成对管理 `contextSummaryRunning`（同会话同时只允许一个在跑任务；**全局并发上限是限流不是去重**）。
  - **过程中修掉的三个实现缺陷**：① 按**字节**截断会切坏 UTF-8 ⇒ 注入回请求后模型读到乱码 ⇒ 改按 rune 截断；② `context_summary_model` 配置项被读取但未接线 ⇒ 已接入；③ **哨兵脚本三处工程缺陷**：GBK 打印崩溃（`UnicodeEncodeError` 打断整个脚本）/ 异常时源码不还原 / **宿主编译器被 OOM 杀掉（Windows 分页文件仅 26MB ⇒ 提交额度打满）被误判为 NO-HIT** ⇒ 修好并新增 `ENV-FAILED` 判定。
  - **验证**：`cgo-shim-build.py qwenwork` 全绿；新增 `context_summary_test.go`（12 条）+ `context_budget_test.go` 增补「极端预算退化分支下会话键仍基于原文」用例；哨兵扩到 **37 条**、分批跑完 **全部命中**（每批 `restore recheck === all green`）。
  - **生产验证（0.2.31）**：`hot reloaded active_version=0.2.31 retired_version=0.2.30`；容器 `.so` sha256 `9e291be7…70fa5` 与本地 zip **逐字节一致**；14 插件 `STATE_UNCHANGED`；容器 `restarts=0` 未重启；**摘要全链路日志闭环**：`pending_summary=true` → `context summary ready: covered=1169 chars=8960` → 下一轮 `summary_injected=true`。
  - **未闭环**：摘要**质量未做人工评读**（只验机制成立，未验对回答质量的增益 ⇒ 需「同会话开/关摘要」语义 A/B）；`context_summary_model`（用便宜模型做摘要）生产未配置未验证；部署后 TTFT 样本仅 31 条 ⇒ 「无回归」只是方向性结论。
  - **并行会话踩坑（新增）**：并行会话的 `ec1f399` 把本会话未暂存的 0.2.32 源码一并带入（内容完整无误），**提交信息归属错乱** ⇒ commit 后必须 `git show HEAD:<file>` 核对内容归属。


- **当前会话（2026-11-28 20:00 - 23:45）：qwenwork-provider 首字延迟收口复核 —— 0.2.30 稳态全量样本判定「残余首字>10s」属上游侧**（用户「继续」）：
  - **稳态数据**（插件用量流，0.2.30 生效后 2026-11-28T14:29:48Z~15:12:52Z，n=457）：TTFT p50 **3,136ms** / p90 11,396 / p99 18,698 / max **20,497ms**；**首字>10s 13.3%、>15s 3.9%、>30s 0 条**；input p50 **138,126** / p90 146,182 / max **153,251**（裁剪前 p50 409,518、max 927,650）；cache_ratio p50 0.992；**cache_creation_tokens>0 = 0 条**（前缀缓存从未被整体重建）；状态码 0×434 / 429×21 / 502×2（失败率 5.0%，**无 400** ⇒ 裁剪未破坏 tool 配对）。
  - **预算「真被执行」的核查（本轮新增）**：0.2.30 生效后 **49 分钟（14:29:33Z~15:18:41Z）内 515 次裁剪事件**，其中 440 次与用量流 ±6s 对齐 ⇒ 裁剪后 **440/440 条全部落在 460,000 字符预算内（超预算 0 例）**；稳态窗口内 input>200k 的 6 条全部落在热重载（14:29:32Z）前 30 秒的在途窗口 ⇒ **0.2.30 生效后无一条请求超过预算**（裁剪前 input_chars p50 1,054,762 / max 2,540,814）。
  - **残余 >10s 的四项交叉核查**：① **分段计时**（上游响应头 `X-Envoy-Upstream-Service-Time`）上游模型服务本体占 **94%~97%**、边缘 CDN ~0.4~0.5s、插件 ~0.2s；② **前缀缓存命中与否不是区分因子**（cache_ratio≥0.9 组 >10s 13.3% / p50 2,996ms，<0.9 组 13.4% / p50 3,391ms）⇒ 推翻「裁剪滑窗使头部后前缀失效 ⇒ 首字变慢」的假设，同时解释了 `cached_tokens` 恒为 17,792 / 22,540（= 头部规模）的成因；③ **首字与输入规模脱钩**（61 条慢请求 input 全部 ≤152K、p50 137,586 与全体同阶；`TTFT ≈ 3.09s + 10.20ms × input_K` 在 138K 处只剩 ~1.4s 可干预项）；④ **潮汐成簇**（相邻慢请求间隔中位 26s、p90 91s、93% ≤120s）。
  - **结论**：用户原话场景（45~71 万 token 输入、首字 30s/160s）**结构性消除**（45~71 万 token 924 条→0 条；首字>30s 0 条；max 20.5s）；插件侧 14 项缺陷已全部修复上线；**残余首字>10s 判定为上游侧，插件侧已无可干预空间**（再压预算收益 <1s 且继续丢历史 ⇒ 不动 `context_char_budget`）。
  - **产出**：文档 `doc/5-tests/2026-11-28_234000_qwenwork首字延迟_0.2.30稳态复核.md`；定时巡检任务（每 2 小时）基线与阈值更新（新增「首字>30s 率 >0.5%」「input max >250,000」「cache_creation>0 占比 >5%」三条判据，以及缓存非杠杆等已排除项）。
  - **纪律**：并行会话共享 git index ⇒ commit 前必须 `git diff --cached --name-only` 核对暂存范围，只提交自己产生的文件。

- **当前会话（2026-11-28 23:15 - ）：热更新内存基线累积根因检查（只查未改码）**（用户「插件热更新会出现内存泄漏的bug问题, 检查一下」，并给出实测：进程 30 个 .so、anon 500MB→1GB、线程 235→400）：
  - **用户判断成立**：不是请求级泄漏，是 Go c-shared 镜像不可卸载导致常驻基线被逐版抬高。代码级证据：`loader_unix.go:188-192`（"image must never be unloaded"）、`close()`（`:293-324`，`hostCtx`/`hostAPI` 注释明说故意泄漏）、`host.go:401-406` + `:999-1004`（retired 裸 append 无上限、retire 时不 shutdown 不删 `hostCallbackEntries`）。
  - **三处修正**：① shadow 是**内容寻址**（`shadow.go:576-581`），同 digest 复用同路径、`dlopen` 返回同一 handle ⇒ **只有版本变更才 +1 image，同版本重装不增**；② quiesce 协议四个插件都没实现，宿主判 unsupported 后 `proceed=true` 但既不暂停也不接管（`host.go:1158-1190`）；③ 孤儿循环并非全部常驻 —— traework/workbuddy 已铺满 `retireIfSuperseded`，**qwenwork 只铺了 2 个，漏 5 个**（`main.go:119`/`main.go:137`→`watchdog.go:100`/`accountFailover.go:62`/`session_auth.go:58`/`slow_account.go:267`，其中 `slow_account` 每 10min 走一次跨进程宿主 RPC 枚举账号）；`glm` 无常驻循环，只承担 image 驻留。
  - **量化（新结论）**：`memory_limit.go` 设计假设是 8 个 runtime × 128MiB ≈ 1GiB（容器 2GiB）；实际 30 image ⇒ **3.84GiB 软上限 >> 2GiB 硬上限**，`CPA_PLUGIN_MEMORY_LIMIT_MB` 这条防线在热更新累积后失效。按用户实测 ≈16.7MB/image，距 2GiB 只剩 12~15 次版本发布。
  - **修法三层**：插件侧补 qwenwork 5 个守卫 + 新增 qwenwork 静态接线测试（镜像 `test/traework/instance_guard_wiring_test.go`，缺这条测试正是漏铺原因）+ 四插件实现 `plugin.quiesce`；宿主侧 quiesce 后对 retired 调 `close()` + retired 上限 1 + 长期改 worker 子进程；运维侧监控 `grep -c cliproxy-plugin /proc/1/maps`（阈值 ≥15）并滚动重启清零。
  - **文档**：`doc/4-bugs/2026-11-28_231500_插件热更新Go-cshared镜像不可卸载致内存基线累积根因与修复方案.md`。
  - **未闭环**：生产实测未做（SSH 公钥未授权，`Permission denied (publickey,password)`，端口 18998）；本轮未改任何代码。

- **当前会话（2026-11-28 14:20 - 18:00）：traework-provider 0.5.63：定位并修复「推理请求很慢」根因（open 看门狗超时后重发上游请求），已上线**（用户：「有些推理请求很慢, 我们直接用trae的客户端时没有这个问题」→「几乎到了无法使用的地步了」→「也没有排队」）：
  - **现象**：TTFT 锐利集中 33~36s（台阶率 8.97%，`[30000,31000)` 桶恰好 0 命中，残差 p50=4.35s ≈ 一次直连耗时）。
  - **排除项（均实测）**：① 上游慢——绕过插件与 CPA 直测 `llm_utils_chat`（同账号同 body、每次新建连接）650KB p50=11.35s max=40.17s、1500KB max=79.98s、2400KB max=101.22s，**上游有 40~101s 随机长尾但与 body 无单调关系**；② 桥接开销——小 body(24KB) 桥/直连等价(2.10s vs 2.14s)、大 body(1500KB) 桥反而更快(0.42x)；③ 连接池——冷连接反而更快(0.61x/0.24x)；④ session 缓存——`session_id` 复用 1.09x；⑤ 上游槽位排队——台阶样本 **98.4% 在同账号完全空闲时**；⑥ 伪完成重试 0 次；⑦ 账号质量——17 账号 p90 全部 34~37s（全局机制）。
  - **根因**：宿主 `host.http.do_stream` 同步阻塞到上游响应头才返回 `stream_id`（`internal/pluginhost/http_bridge.go` 的 `doHTTP → client.Do`），宿主侧 `ResponseHeaderTimeout` 与 `client.Timeout` **双为 0**，open 可无限等。插件 `hostBridgeOpenTimeout` 是唯一兜底，**旧降级路径超时后放弃宿主侧仍在等待的 open 并重发一次完整上游请求（body 1.2~2.5MB 全量重传）**。生产 8/8 降级事件逐条满足 `ttft ≈ 预算 + 第二次直连耗时`（120000ms + 3547~8053ms）⇒ 同一逻辑请求在上游变两份。**台阶随预算移动**（30s→33~36s；120s→123~126s）是决定性判据。
  - **修复**：0.5.62 看门狗 30s→120s + 补显式降级日志（原完全静默）；0.5.63 区分两类失败——**看门狗超时如实返回错误、不重发**（交 executor 换号），**非超时桥故障仍降级直连**（只发一次不放大），默认预算 120s→180s（高于上游尾部 101s，只兜永久挂起）；新增配置项 `host_bridge_open_timeout_seconds`。
  - **验证**：`cgo-shim-build.py traework` 全绿；新增 `host_bridge_open_timeout_test.go`（4 用例）——该看门狗此前在全部 `*_test.go` **零引用**，是 30s 白等长期无人发现的根因；`test/traework/host_stream_timeout_test.go` 同步锁新语义。**生产按部署时刻 09:42:47Z 严格切分：部署前 open 异常 19 条（全为 `elapsed_ms=1200xx budget_ms=120000`），部署后 0 条**；120s 档 6.4%→3.7%，p90 83.8s→43.9s。
  - **发布链**：commit `3a032fa` → CI run 46130705234（traework 5/6 平台 + Release success）→ `publish-assets.py --allow-missing` → registry `2ba396e` → `POST /v0/management/plugin-store/traework-provider/install?version=0.5.63` → `hot reloaded active_version=0.5.63 retired_version=0.5.62`，容器未重启。
  - **教训**：① **install 路由是 `POST /v0/management/plugin-store/{id}/install`**，`/plugin-store/install?id=` 恒 404；② registry 推送后 raw CDN 有延迟，但宿主 store 可能已更新，带 `?version=` 直接装即可；③ `grep`/`awk` 在 PowerShell 双引号 ssh 里会被本地解析，复杂逻辑一律写脚本传上去执行；④ 直测上游复用连接会因 body 未读净产生 `ResponseNotReady: Request-sent`，测响应头须每次新建连接；⑤ `darwin/arm64` 矩阵常态 cancelled，需 `allow_partial=true` 才让 Release 跑起来。

- 状态：活跃维护中。12 大插件全景（11 Provider + 1 用量统计）。**2026-11-14 doubao-provider 以工作模式管线 0.1.7 重新上线，0.1.8 面板重写与账号导入导出、0.1.9 书签一键授权（替代手工粘贴 Cookie）、0.1.11 面板测试模型改插件别名目录并修 conversation_mode 整数类型均已上线并热重载**。
- **生产主机（2026-11-07 起）= 45.207.222.65（`cpa-server`，端口 18998），254（`cpa-server-new`）已弃用**：用户明示「254 已经放弃，改回 65 为主服务器」，全部域名已解析到 65，254 只剩 mysql+nginx（CPA 已停）。部署/验收一律打 65，管理密钥用插件配置 `cpa_management_key`，账号在 `auth-dir=/CLIProxyAPI/mysqlstore/mysqlstore/auths`（62 个）。
- **2026-11-07 01:27 已在 65 完成全量对齐与启用**：11 个插件全部 `configured/registered/enabled=true` —— workbuddy 0.21.9（20 号）/ coze 0.7.4（23 号）/ qoderwork 0.12.6（2 号）/ workbuddy-ai 0.1.35（6 号）/ token-usage 0.2.8 / traework 0.5.7 / qoder-ai 0.1.35 / zcode 0.3.5 / copilot 0.1.12 / qwenwork 0.2.13 / cursor 0.1.7（首次安装）。install 前 5 个显示 `registered=false` 是「该版本 .so 从未加载」（config 里 enabled 本为 true），install 后日志为 `plugin loaded + plugin registered`，非 hot reload 形态。
- **2026-11-07 19:40 生产版本（max_tokens 最小干预批次）**：workbuddy-ai **0.1.37** / qoder-ai **0.1.37** / qoderwork **0.13.5** / traework **0.5.13** / zcode **0.3.7** / qwenwork **0.2.15** —— 上述插件四项状态全 true，`.so` sha256 与 release zip 逐字节一致。**管理 API 端口是 8317（18998 是 sshd）**。
- **2026-11-07 20:33 workbuddy 已升级 0.21.12 → 0.21.13**（失败禁用与手动启用联动，`hot reloaded active_version=0.21.13 retired 0.21.12`，落盘 sha256 `574f6921…` 与本地 zip 一致）。
- **2026-11-07 21:25 三插件同步升级**：workbuddy-ai **0.1.38** / traework **0.5.14** / qoderwork **0.13.7**（同型缺陷整改），三者 `hot reloaded` 且 `.so` sha256 与 release zip 一致。
- **2026-11-08 14:51 traework 升级 0.5.18 → 0.5.19**（下行 usage 帧缺失修复，落盘 sha256 与 zip 一致；容器未重启）。同刻 workbuddy 0.21.15 / qoderwork 0.13.12 由并行会话上线。
- 2026-10-25 历史发布批（已过期，仅存档）：zcode 0.3.1 / qoderwork 0.12.1 / traework 0.5.1 / workbuddy 0.21.2 / cursor 0.1.6 / qoder-ai 0.1.31 / coze 0.6.2 / qwenwork 0.2.9 / copilot 0.1.11 / workbuddy-ai 0.1.30。
- 活动工作区：F:\cpa-plugin
- 当前时间：2026-11-26 (GMT+8)

## 活动会话进展摘要

- **当前会话（2026-11-29 02:40 - 03:35）：GLM 每日积分机制取证 + access_token 缺失修复**（用户两问：每日积分是否自动发放、为何导出只有 refresh_token）：
- **当前会话（2026-11-29 02:45 - 04:00）：glm-provider 0.3.0/0.3.1/0.3.2：模型名全部虚构导致与网页对不上**：
  - **根因**：0.2.x 暴露的 `glm-4-plus`/`glm-5.1`/`glm/zero` 等**全是编造的**，网页模型菜单一个都没有。把上游内部 `chat_mode` 取值误当模型标识。字段注入取证：17 个 `meta_data` + 5 个顶层候选里只有 `chat_mode`/`if_plus_model` 被读取，其余（含 `model`/`subscribe_id`）全忽略且传垃圾不报错——这正是长期未被识破的原因。
  - **0.3.0**：`modelCatalog` 只留两个真实模型，`if_plus_model` 区分 GLM-5.3 / Flash；模式与模型正交；未知名回落 GLM-5.3；`is_networking` 硬编码 true→false。
  - **0.3.1（我自己造成的二次污染）**：用历史 `chat_mode` 拼后缀做「动态发现」，把我协议探测时塞的 `zzz-bogus` 等垃圾当成模式收录，线上目录从 7 项炸到 27 项。修复：`isKnownChatMode` 白名单 + 发现只告警不扩目录 + 严格等于网页两项。
  - **0.3.2**：非流式回答重复三遍。上游每帧 `parts` 是全量快照，流式有增量去重、`convertNonStream` 却逐帧拼接；改为复用增量算法。
  - **生产验证**：目录恰好 2 项、两模型 × 流式/非流式均只返回一份 `收到`、单测 41 全 PASS。
  - **教训**：三轮迭代同一个病根——**用「调用成功」代替「行为正确」**。必须断言具体值（模型名等于网页那两项、回答等于 `收到` 而非包含）。
  - **每日 200 积分全自动，无签到端点**：26 条候选路径（`user/sign`、`user/checkin`、`task/list`、`reward`、`score/record`、`activity` 等）GET/POST 全 404。`user/info` 的 `result` 仅 17 键，无任何 sign/task/reward 字段。`member_info.score_rule` 原文「免费用户，登录赠送200积分/天」。实证：02:10 读 199.01 → 02:44 读 **399.01**（+200），期间只做只读操作。**面板不应设签到按钮**，workbuddy 的「全部签到」无法平移。
  - **access_token 缺失是我们自己的 bug，非 GLM 限制**：`StoredAuth` 早有 `access_token`/`expires_at` 字段，但 `acquireToken` 刷新成功后**只写内存 `globalTokenCache`，从不回写账号对象**；加 `omitempty` 后空值不进文件 → 磁盘永远只有 refresh_token。
  - **0.2.15 修复**：`persistAccessToken`（刷新成功后按 refresh_token 反查账号并落盘 access_token/expires_at/轮换 refresh_token/updated_at，失败只记日志不阻断）；`findAuthByRefreshToken`（推理路径上只有 refresh_token，需反查）；`handleMgmtExport` 导出前对缺 token 或过期的补刷一次。新增 `persist_test.go` 3 个测试。
  - **生产验证**：`/export` 现返回 `access_token` + `expires_at`(1795896626) + `updated_at`，问题闭环。
  - **registry 校验和踩坑**：CI 多轮 dispatch 会**用同名资产覆盖**上一轮产物（Go 构建非比特级可复现），导致本地下载的 zip 与 GitHub 上现有资产 sha256 不一致（大小相同、内容不同）→ 宿主 install 报 `artifact checksum mismatch`。**解法**：删 `release-assets/<plugin>-<ver>/` 重跑 `download-release-assets.py`（会按 release 的 checksums.txt 校验，输出 ALL CHECKSUMS OK），再 `publish-assets.py` 重同步；用 GitHub API `releases/tags/<tag>` 的 `assets[].digest` 作权威值比对。
  - **并行会话**：同期把模型目录重写为「2 真实模型（GLM-5.3 / GLM-5.3 Flash，由 `if_plus_model` 切换）× 4 模式」，并在 0.3.1 加白名单过滤历史 `chat_mode` 垃圾取值。生产当前 0.3.0，registry 0.3.0，代码 0.3.1 未发。

- **当前会话（2026-11-29 02:15 - 02:40）：glm-provider 0.2.14：面板按 workbuddy 规格重构**（用户「账号面板的功能和 workbuddy 的面板功能还是差距很大，继续调整参考 workbuddy 的面板功能」）：
  - **差距量化**：workbuddy 面板 87KB / 17 接口，glm 原 30KB / 10 接口。缺：积分进度条、排序、批量操作、低积分筛选、概览积分合计、增量刷新。
  - **实现**：① `progressHTML` 按 workbuddy 同构渲染「可用 N 分 · 已用 X% · 额度池 · 快照时刻」，>60% 黄 >85% 红，未拉到显示 spinner；额度池按百分比反推（上游只给 percent 不给总额）。② `toggleSort` 四态轮转（创建↓/创建↑/积分↑/积分↓）。③ `testAll` 全部测试 + `refreshAllCredits` 刷新积分，顶部 `#refreshProgress` 显示 n/m。④ 「低积分」筛选，`LOW_CREDIT_THRESHOLD=20` 单一来源供计数与卡片警示共用。⑤ `patchCardProgress` 只替换单卡进度条，不整表重绘。⑥ 单卡「刷积分」`manualRefreshCredits`。
  - **后端配套**：`accountSummary` 补 `created_at` / `updated_at` —— 否则排序无据（`""` 与 `""` 比较恒等）。
  - **未移植（有理由）**：`/checkin` 签到、`/trial` 专家试用、`/growth` 成长值（WorkBuddy 平台特有，GLM 无对应端点）、`/keepalive`（GLM refresh_token 长期有效无需保活）、`/select`（无当前账号概念）、`/export/zip`（账号量少暂不需要）。
  - **验证**：build/vet/test 全绿（34 测试），gofmt 23 文件 PASS，面板 2 script 块 node --check OK；面板 30752→41166 B。生产 `hot reloaded active=0.2.14`，面板 12 个新元素全部在返回 HTML 中出现，`/accounts` 已含 `created_at`。四层版本一致 0.2.14。
  - **部署**：本次 `plugin-store install` 第 1 次即成功（registry 缓存已刷新），无需手动 docker cp。

- **当前会话（2026-11-29 00:54 - 02:15）：glm-provider 0.2.12/0.2.13：模型档位改为从历史会话动态发现，补 chat_agent**（用户「模型还是对不上...我们希望的是可以动态获取到准确的模型，未来新增模型不用改插件」）：
  - **`model` 字段是死路**：九组实验（`meta.model` / 顶层 `model` / 真实名 / `glm-4-air` / `glm-5.1` / `totally-bogus-model`）上游全部回报同一内部路由名 `moe_53f`，**传任何值都被忽略**，含不存在的模型名也不报错。
  - **真开关是 `chat_mode`**：实测 `""` / `zero` / `chat_agent` / `deep_research` 改变 `think` / `tool_call_name` / `answer_type` 形态。
  - **发现遗漏档位 `chat_agent`**：`GET /chatglm/backend-api/assistant/conversation/list?assistant_id=...&page=1&page_size=50` 每条会话带 `meta_data.chat_mode`；该账号 46 条历史取值 `chat_agent` / `normal` / `zero`。`chat_agent` 旧代码完全没有（只认 zero 与 deep_research），用户网页用智能体档、插件按默认档发 —— 「对不上」的直接原因。
  - **动态方案**：`discoverChatModes` 扫历史会话（默认 + 自建智能体，各 3 页）收集 `chat_mode` 去重，缓存 10 分钟；`effectiveChatModes` 与基线求并集；**未知取值原样透传**，上游新增档位无需改码。模型名改为 `glm/<chat_mode>`；`resolveAssistantID` 未知名字不再丢弃。
  - **0.2.13 补丁**：历史把默认档记成 `normal`、请求侧传 `""`，二者同档导致目录重复；新增 `normalizeChatMode` 把 `normal` 归一到 `""`。
  - **生产实测**：目录 `glm-4-plus`(标准) / `glm/zero`(思考) / `glm/chat_agent`(智能体) / `glm/deep_research`(深度研究) + 两同档别名；四档端到端均 200。单测 29→34 全 PASS。
  - **部署踩坑**：① `plugin-store install` 因**源缓存**命中旧 registry 报 `direct plugin version not found`，该缓存不在磁盘；② `PUT /plugins/<id>/config` **只卸载不加载**（`metadata` 变 null），**必须带 `"enabled": true` 才触发加载**；③ body 形状 `{"config_yaml":"<yaml>","enabled":true}`；④ 兜底：curl release zip → `python3 zipfile` 解包 → `docker cp` → `PUT config(enabled:true)`。

- **当前会话（2026-11-29 00:30 - 00:55）：glm-provider 0.2.11：模型目录改为接口动态获取 + 档位核实**（用户「好像模型获取得也不对, 我们现在是通过接口动态获取模型的吗?」）：
  - **答**：此前**不是**动态的，`/models` 只回放 `glm/models.go` 的硬编码数组，从不回源。workbuddy 才是「缓存 → `callModelsAPI` 回源 → 落缓存」。
  - **更严重**：`resolveAssistantID` 对非 ID 的模型名一律返回 `defaultAssistantID`，所以 `glm-5.1` / `glm-4.7` / `glm-4-plus` 打到**同一智能体同一 chat_mode**，行为完全一致；只有 `think`(`zero`) 与 `deepresearch`(`deep_research`) 有真实差异 —— 五个名字其实三档。
  - **上游探测**：18 个候选路径只有两条有效 —— `POST /chatglm/backend-api/assistant/list`（用户自建智能体，需 `page`/`page_size`，缺省 400）与 `GET /assistant/info?assistant_id=`。GLM **没有官方模型列表接口**，官方模型由预置智能体承载。
  - **维度实验**：`(if_plus_model, chat_mode)` 六组合实测 —— `if_plus_model` 取 true/false 对响应形态无影响（均 `text`），真正区分档位的只有 `chat_mode`，故不虚构「Plus/普通」两版。
  - **实现**：`modelCatalog` 结构化（DisplayName 如实标注「glm-4-plus 同档」）；新增 `assistants.go`（`listUpstreamAssistants` / `dynamicModelInfos` 追加 `glm/<assistant_id>` / 失败降级带 warning）；`resolveAssistantID` 支持 `glm/<id>` 前缀；`Config` 加 `assistant_list_endpoint`；面板下拉显示 DisplayName、value 用 ID、title 挂档位说明。
  - **验证**：单测 24→29 全 PASS，gofmt 23 文件 PASS，面板 2 script 块 node --check OK；生产 `hot reloaded active=0.2.11`，`/models` 返回 5 条且 DisplayName 已标明同档别名，`warnings` 为空（回源成功，该账号无自建智能体）。
  - **遗留**：官方模型版本由上游按账号决定、插件无法选择；当前账号自建智能体为空，动态链路已通但无真实数据体现。

- **当前会话（2026-11-28 23:45 - 00:25)：glm-provider 0.2.9/0.2.10：面板测试可选模型 + 积分展示**：
  - 积分端点只有 `GET /chatglm/user-api/user/info` 命中（`result.member_info.left_score`），GLM 无 workbuddy 那套 billing API，只能照搬「懒加载 + 卡片形态」。`/credits?auth_id=` 恒报 `auth_id required`：`normalizeMgmtSubPath` 只从 `url.Parse(req.Path)` 取查询串，宿主可能只下发纯路径、查询在 `req.Query`；0.2.10 加 `mergeRequestQuery` 合并两源。
  - 后端 `handleMgmtTest` 早已支持 `model` 字段，只是面板没传（恒用默认）；加 `.modelsel` 下拉（来自 `/models`）随 `/test-active` 提交。
  - 验证：真实账号返回 `left_score:"199.01"`；带 `glm/glm-4-plus`/`glm/glm-think` 的 test-active 均 ok 并回显模型；单测 19→24 全 PASS。两版 CI 均 Release success → `hot reloaded active=0.2.10`。
  - 注意：积分实时回源未缓存，账号多时会并发请求，量大需加短 TTL。

- **当前会话（2026-11-28 23:45 - 2026-11-29 00:10）：safeguard-killer 0.1.15：状态契约审计 + 死字段清理 + 用例补强（已发布生产）**（同一目标第 3 轮）：
  - **审计结论**：配置项 11 个全部有生效点且在面板可见可改；CSS 变量 28 定义 / 25 引用，差集 3 个都是「两套主题各定义 + 一处引用」的活变量；JS 51 个函数全部被调用；`data-action` 6 个值与处理分支完全对称；面板按**响应形状**（`output`/`content`/`choices`）而非格式名注入提示，未知形状原样返回属设计。
  - **唯一死字段**：`sessionBinding.Provider` 只被赋常量 `groupProvider`，`ui.go` 全文检索 `provider` 0 次。已删字段 + 两处赋值 + 注释说明为何不放。生产验证：`/state` 的会话字段变为 `session,auth_id,model,bound_at,last_seen,idle_expires_at`。
  - **覆盖率基线**：`go test -coverprofile` 显示 102 函数 / 26 个 0 覆盖 / 语句 64.8%。`configurePlugin`、`validateConfig`（热更新唯一入口与守门）此前完全没测。
  - **补测 7 条**：`config_test.go` 4 条（合法 YAML 落盘含 notice_prefix、空下发回落默认、8 类非法配置逐条被挡**且不污染生效配置**、信封非 JSON 报错）+ `inspect_test.go` 3 条（Claude 内容三形态、Gemini 六安全/四非拒答 finishReason、流中拒答后绑定推进含三种 no-op）。覆盖率 64.8% → 67.2%，0 覆盖 26 → 23（剩下多为 cgo ABI 与 `main`）。
  - **发布**：`eafe557`（代码）→ 内置 token dispatch run `46162188990` → Release success → registry `59bade4` → 宿主可见版本轮询 6 轮（约 6 分钟）到位 → install 200 → `hot reloaded active_version=0.1.15 retired_version=0.1.14`（00:07:45）→ sha256 `7dcfc6f4…2d9b` 一致 → 分组对话 200。门禁 `PASS=68 FAIL=0`。
  - **观察**：darwin/arm64 连续两个版本（0.1.14、0.1.15）都被 cancelled，其余 5 平台正常；`allow_partial=true` 让 Release 照常产出，registry 继续 5 平台。macOS runner 的取消不是偶发一次，后续可按「5 平台为常态」处理。

- **当前会话（2026-11-28 23:20 - 23:40）：safeguard-killer 0.1.14：流式加固**（已发布生产）：
  - 巡检：配置项逐字段反查**无死配置**；生产 108 决策/114 attempt 全部 served；排除三处假缺陷（`prefetchStream` 各错误路径已关源流、`intercept_before/after` 共用 handler 是宿主语义、`ChunkIndex == -1` 是流头初始化非流结束）。
  - **BUG-4（P1）**：`forwardStream`/`emitExhaustedNoticeStream` 由 `go` 启动且经 cgo 写客户端流，全包 `recover()` 出现 0 次 ⇒ goroutine panic 会终止整个 CPA 进程（宿主 fuse 只包「宿主→插件」方向）；两处各加 `defer recover()`。
  - BUG-5（P2）：`normalizeClaudeStream` 缺 `requestID` 时整条流失败 ⇒ 改原样透传；`claudeStreamState` 加 `created` + `maxClaudeStreamStates=512` 淘汰最早一条，兜住宿主漏发 `request.complete` 的无界泄漏。
  - 验证：门禁 61 PASS / 3 条哨兵全部 KILLED；发布 commit `e91a242` → dispatch（`allow_partial=true`）→ run `46159257774` Release success → `hot reloaded active_version=0.1.14`。
  - **教训**：宿主 install 前 `FetchRegistry` 每次实拉，但 raw.githubusercontent CDN 约 5 分钟缓存；刚 push registry 就 install 会 `plugin_manifest_invalid`（8-30ms 快速失败、无网络请求特征）⇒ 先 `GET /v0/management/plugin-store` 看宿主实际拉到的版本再 install。另：`Split-Path (Split-Path $shim)` 会落到仓库根，删临时目录前必须断言路径匹配 `\\cpa-shim-[a-z0-9_]+$`。

- **当前会话（2026-11-28 22:54 - 23:40）：glm-provider 0.2.7/0.2.8：修授权 40004 与提交白屏**：
  - **白屏根因**：表单 `POST` 打 `/v0/resource/plugins/glm-provider/login/callback`，而 resource 路由只注册 GET → 404 空体 → 前端 `document.open();document.write("")` 覆盖成空文档（**不是没渲染，是被空体覆盖**）。
  - **40004 根因**：`X-Device-Id` 发随机串，上游要求等于令牌 JWT 载荷里的 `device_id`（六组单变量探针定死：随机→40004、载荷值→200；去签名头→40011）。修完刷新后**对话仍 40004** ⇒ `device_id` 一致性是整站级要求。
  - 修复：`deviceIDFromToken` 从 JWT 载荷取 `device_id`，刷新与对话链路共用；授权页改 `GET` + `X-GLM-RefreshToken` 头（同源无预检、令牌不进 URL），加 `!res.ok||!res.body` 兜底。
  - 单测 15→19 全 PASS；两版各走一轮 CI 均 Release success → 生产 `hot reloaded active=0.2.7` 再 `0.2.8`；真实端到端（授权→账号导入→非流式/流式→`glm-think`/`glm-5.1` 均 200）关闭 TASK-007。
  - **教训**：「提交后白屏」第一嫌疑是回调响应为空；curl 用 GET 拿到完整页面会误判「接口通」，**方法本身**必须核对；能与实物对上的伪装头（如 `X-Device-Id`）不能伪造，要从凭据派生；同类校验常被多端点共享，修完一处必须扫全部调用方。


> 更早的会话明细（2026-11-20 及之前）已归档，见 doc/ 目录与 git 历史。
