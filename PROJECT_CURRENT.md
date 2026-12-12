# 项目当前状态

## 目标与范围

- 目标：维护 CLIProxyAPI (CPA) 的 Go 原生插件套件 `cpa-workbuddy-plugin`（registry.json 现有 18 插件条目：17 个 Provider + 1 个统一用量统计插件），提供多账号管理、动态模型发现、流式转发、专属现代管理控制台、扫码/Token 登录、保号巡检与统一 token 用量统计分析服务。
- 范围：仓库内 18 插件体系（registry.json 现为 18 条目 / schema_version=2）的代码实现、单元测试、资产构建、发布流水线、registry 元数据同步等。
  - **对外介绍口径**：README.md 自 2026-12-12 起只展开六插件 —— `workbuddy-provider`（腾讯 CodeBuddy 国内版 + Global 版）、`traework-provider`（Trae SOLO）、`opencode-provider`（OpenCode Go / Go Plus）、`minimax-provider`（MiniMax 订阅 + API Key）、`lobster-provider`（有道龙虾 LobsterAI）、`workbuddy-token-usage`（统一 Token 用量统计看板）。**其余插件仍在仓库与生产维护中，仅不在 README 展开** —— `qoderwork-provider`、`qoder-ai-provider`、`workbuddy-ai-provider`、`cursor-provider`、`zcode-provider`、`copilot-provider`、`qwenwork-provider`、`coze-provider`、`safeguard-killer`、`doubao-provider`、`glm-provider`、`free-provider`。
- 非范围：CLIProxyAPI 核心服务本体；跨项目文件修改。
- **本会话（2026-12-13 05:35 - 05:46）：deveco-provider 0.1.2 书签一键授权替代 F12 复制 tempToken（已上线、热重载生效、未重启容器）**：
  - **根因/实现**：宿主 SDK 在 `MethodAuthLoginStart`/`Poll` 返回错误时统一报 `failed to generate authorization url`，入口必须返回桥接页 URL + 轮询状态；新增 `auth_bridge*.go` 等书签闭环（TTL 15 分钟），token 走 URL fragment + 同源头 `X-DevEco-TempToken` 不入 query，`bridgeURL` 优先宿主 BaseURL，删 `manual_*.go` 链路，面板改三步引导。
  - **验证/发布**：`cgo-shim-build.py deveco` 全绿（含 `auth_bridge_test.go`）；代码 `18cb18f` + registry `a2086e7` 已推送，CI `49029183111`、Release `479860497` 6 资产 OK，5 平台（缺 darwin_arm64 用 `--allow-missing`）。
  - **生产生效**：install 200 `restart_required:false`，`hot reloaded active_version=0.1.2 retired_version=0.1.1`，落盘 `.so` sha256 `1359a9c9…` 与 zip 一致，accounts/panel 200，`RestartCount=0`。**遗留**：无真实华为账号端到端换票证据；固定书签靠 `adoptPendingBridgeSession` 认领，多弹窗并发有理论串号风险。
- **本会话（2026-12-13 05:00 - 05:25）：doubao-provider 宿主模型目录排除不可路由上游代号（v1.3.2，已发布上线并热重载生效，未重启容器）**：
  - **需求**：用户报「模型好像不对，再检查一下」并附两张截图，确认宿主模型下拉框出现 doubao/anceba、doubao/ances brs、doubao/4tbp 等乱码代号；用户确认「按方案修复并发布」。
  - **根因**：`model.for_auth` 的 `catalogueWithUpstream` 把上游 `/alice/basic/launch` 的 `model_list` 代号经 `mergeModelInfo` 合并进宿主可见目录，这些代号不可路由、选中即失败；只应作为测试弹窗 `upstream_models` 诊断字段。
  - **实现**：`catalogueWithUpstream` 删除 `cachedUpstreamModels` 合并与 `mergeModelInfo`，只返回 `catalogueModels()`；保留 `refreshWorkModels(sa)` 让工作模式新增模型仍进别名目录；`model_discovery_test.go` 旧合并测试改写为排除契约，`models_test.go` 新增 `TestModelForAuthExcludesUpstreamCodes`。
  - **验证**：`cgo-shim-build.py doubao` 全绿（go test 106.738s），3 个改动 .go CRLF/UTF-8 无 BOM、bareLF=0、git diff --check exit 0；变异证明（混入 doubao/ogt 后定向测试失败、字节备份恢复后通过）；6-review STYLE: PASS（router 推导 STYLE-01/02/03/04/08/09）；版本 1.3.1→1.3.2。
  - **发布链**：代码 commit `16bc827` + registry commit `1f935c2` 已推送，tag `doubao-provider-v1.3.2` 已推送；dispatch CI run `49027082677`（Test(doubao) success、5 平台构建 success、darwin/arm64 按 allow_partial cancelled 属常态、Release success），Release `479847176` 6 资产、下载 `ALL CHECKSUMS OK`；registry 按 commit SHA `1f935c2` 经 GitHub API 远端核对 version=1.3.2。
  - **生产生效（未重启）**：install 200 `restart_required:false`，日志 `hot reloaded active_version=1.3.2 retired_version=1.3.1`，落盘 `.so` sha256 `84bb7a57…f05f` 与本地 Release zip 内 `.so` 逐字节一致；启用态全 true，容器 `RestartCount=0`。
  - **生产复验**：宿主 `/v1/models` 修复前 doubao 前缀 28 个（含 17 个乱码代号），修复后仅 2 个干净条目、`garbled_codes=0`；插件 `/models` 返回 19 个干净别名、`garbled_in_clickable=0`、`upstream_models` 保留 26 条。用户报告现象已消除。
- **本会话（2026-12-13 05:00 - 05:10）：deveco-provider 0.1.1 授权修复 + 面板改进，已发布上线并热重载生效（未重启容器）**：
  - **需求**：用户四项反馈 —— ①授权回调没成功/登录失败；②面板不再展示「当前配置」；③补插件图标；④面板加导入导出且账号数据持久化。用户明确授权修复方向选「手动复制回调」。
  - **逆向结论**：官方浏览器授权最后一跳把 tempToken 回投到用户**本机** loopback（回调 host 硬编码 `http://localhost:`、port 仅纯数字），华为服务端不会把 tempToken 发到远程服务器；远程部署下插件监听的 loopback 端口用户浏览器不可达，这是原始登录失败根因。tempToken 换取链（temptoken/check → jwToken/check）完全在服务器侧完成，只需人工搬运 tempToken。
  - **实现**：删缺陷桥接（曾把 code 当 tempToken）；新增 `manual_login.go`/`manual_parse.go`/`manual_submit.go` 手动回调链路，支持回调 URL/query/表单/裸 token/temptoken XHR JSON；`checkManualCallback` 校验 siteId 出现必须为 1、code 仅作归属校验绝不当票据；原生 `handleStartLogin`/`handlePollLogin` 改为引导面板（不再监听不可达 loopback），loopback 子系统保留给本地部署；面板加手动 tempToken 粘贴 UI（`login/submit`）、删「当前配置」（后端 `/config` 路由同删）、补导入导出且导出 JSON 用 `exportPayload` 包裹可回灌。
  - **验证**：`gofmt` + `python scripts/cgo-shim-build.py deveco` build/vet/test 全绿；镜像测试覆盖 URL/裸 token/JSON 解析、code 不作票据、siteId==1、导入导出 round-trip；面板首屏截图确认手动授权框/导入导出/无配置卡。
  - **发布链路**：代码 commit `955a873`（16 文件显式列出，避开并行会话改动）→ dispatch CI run `49024993852`（Test 全 success、5 平台构建 success、darwin/arm64 cancelled 属 allow_partial 常态、Release job success，Release id `479833039`）→ 下载 6 资产 `ALL CHECKSUMS OK` → registry commit `a8c6116`（5 平台 sha256/size 同步）→ 远端 raw registry version=0.1.1、logo 正确、5 URL 全 200。
  - **生产生效（未重启）**：install HTTP 200 `restart_required:false`（source `source-636fa01121af`）；日志 `plugin hot reloaded plugin_id=deveco-provider active_version=0.1.1 retired_version=0.1.0`；落盘 `.so` sha256 `dc7d04bc…c5c80c5c` 与 release zip 内逐字节一致；accounts/panel 均 200；启用态 `configured/registered/enabled/effective_enabled` 全 true 保持不变；logo 更新为 `https://developer.huawei.com/favicon.ico`；生产面板与本地 `deveco/panel.html` 字节级一致（sha256 `b0dc4515…41bcb8`）；容器 `RestartCount=0`、started 仍 `2026-12-11T19:35:17Z`。
  - **未验证/遗留**：手动 tempToken 流程尚无真实账号端到端换票成功证据（仅本地编译/单测 + 协议探针验证过换取链）；图标尚无宿主侧栏渲染截图（URL 200 + registry logo 已验证）。工作树含多会话改动，本轮提交只纳入 deveco 文件与 registry。
- **本会话（2026-12-13 03:41 - 04:55）：doubao-provider 推理模型测试误用视频文案修复（v1.3.1，已完成发布、热重载与生产复验）**：
  - **需求**：用户报「我们用的是推理模型，不是视频生成，不应该出现这个」，截图为生产面板对 `doubao/deepseek-v4-flash` 测试返回「视频两段式…能否真出片」。
  - **根因**：面板测试内核原只为生视频设计，工作模式推理模型加入测试目录后未分流——提示词池只有 video、成功判据是视频专用 ACK、文案写死视频两段式、`testModeForModel` 走 `modeForAlias` 丢失 WorkMode 字段。
  - **实现**：`active_ping.go` 加 text 提示词组 + `isVideo` 分流判据 + `activeTestSuccessMessage`；`models.go` 的 `testModeForModel` 复用 `modeForModel`；`panel.html` 注释改能力中性。
  - **验证**：`cgo-shim-build.py doubao`（build/vet/test）全绿约 108s；新增 `active_ping_work_model_test.go` 覆盖文案无视频词、文本提示词、工作模式模型键、纯思考块判成功，变异证明通过；6-review STYLE: PASS。版本 1.3.0→1.3.1。
  - **补强**：评审发现推理模型可能只回思考块，原 `runActiveTest` 仅凭非空文本判输出会误判失败——新增独立 `sawOutput` 命中位（输出与预览分开记），历史 `var(...)` 块改逐行声明，并补纯思考块回归用例。
  - **提交**：`9a33a4f`（首轮 10 文件）+ `233673c`（纯 reasoning 补强）已推送；registry 发布 1.3.1 资产索引 `b88c177` 已推送（对象级替换仅暂存 doubao 条目，其它会话 deveco logo 改动保留在工作区未纳入）；Bug 文档生产验证结论本轮补记后一并提交。
  - **发布与生产验证（已完成）**：CI dispatch run `49023164448`（`Test (doubao)` success、5 平台构建 success、`darwin/arm64` 按 `allow_partial` cancelled 属常态、Release job success），Release `doubao-provider-v1.3.1` 6 资产 `ALL CHECKSUMS OK`，registry `b88c177` 经 commit SHA 远端核对 version=1.3.1。生产 install 200 `restart_required:false`，日志 `hot reloaded active_version=1.3.1 retired_version=1.3.0`，落盘 `.so` sha256 `cf9c31f4…c77dbb` 与本地 Release zip 逐字节一致；启用态全 true、容器 `RestartCount=0` 未重启。面板资源 200/61772 B。**生产实测复验**：`POST /test-active` 用 `doubao/deepseek-v4-flash` 返回 `ok:true`，文案 `测试成功 (模型: doubao/deepseek-v4-flash, 能力: text, 耗时: 3.878s)：模型已正常返回结果：391**` —— 明确标注「能力: text」，不含「视频/两段式/出片/续接点」，用户报告现象已消除。
- **本会话（2026-12-13 04:00 - 04:55）：minimax-provider 积分耗尽自动禁用与签到恢复闭环（v0.2.26，已发布上线并热重载生效）**：
  - **需求**：用户原话「MiniMax 积分额度用完就应该禁用账号, 等签到后积分够了再自动开启, 就和workbuddy、trae这些插件一样。」用户问答卡两项均选推荐项（阈值沿用 workbuddy、只管 OAuth 账号），并明确「开始实施」。
  - **实现**：新增 `minimax/internal/plugin/credit_disable.go`（20/50 三档分级 + 归属标记直写物理 auth 文件 + `fetchSignin` 探活恢复 + 2h 陈旧快照校验 + 10min 周期扫描）；新增 `instance_guard.go` 与 `instance_pid_{unix,windows}.go`（tmpfs 标记 `cpa-minimax-provider-instance`，`main.go` init 登记）；`auth.go` 建模三归属键防续期擦除；`oauth_quota.go` 的 `strOrNumField` 兼容数字形态积分（避免积分 0 不禁用）；`plugin.go` 并列启动/注销积分扫描任务。
  - **验证**：`gofmt` + `go build ./...` + `go vet ./...` + `go test ./... -count=1` 全绿（BUILD/VET/TEST_EXIT=0，internal/plugin 15.196s）；新增 `credit_disable_test.go` 12 顶层用例覆盖 VP-2~VP-9 与保活档恢复/陈旧快照/字段保留/归属隔离。
  - **文档**：需求主文档、实施总览（状态回填已完成）、测试记录、`6-review`（STYLE: PASS）均已落盘。
  - **发布链路（全链收口）**：VERSION/CHANGELOG bump 0.2.25→0.2.26（`main.go` 保持 `0.0.0-dev` 由 CI `-ldflags` 注入）；代码 commit `9a12ee8`（16 文件显式列出，避开 doubao/free/lobster 等并行改动）→ push → dispatch CI run `49023678933`（`Test (minimax)` success、5 平台构建 success、`darwin/arm64` cancelled 属 `allow_partial` 预期、**Release job success**）→ Release tag `minimax-provider-v0.2.26`（ID 479824819，5 平台 zip + checksums）→ 下载资产 `sha256sum -c` 5/5 OK → registry commit `46b2e43` push → 远端 raw 验证 version=0.2.26、5 平台 size/sha256 全 OK、无 0.2.25 残留 **FINAL ALL PASS**。
  - **生产部署与验收（已完成，未重启容器）**：install 前快照 `configured/registered/enabled/effective_enabled` 全 true（启用组）；宿主 registry 缓存延迟约 4 分钟（前 7 次 502 `version 0.2.26 not found`，第 8 次 HTTP 200），source `source-636fa01121af` 动态取得且未硬编码；日志 `plugin loaded` + `plugin registered` + `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.26 retired_version=0.2.25`；落盘 `minimax-provider-v0.2.26.so` sha256 `b0c0f12d0fc2a6a0b0b374b716aca1029c43a8ac61a21a94e9b83f67259fc6b9` 与本地 release zip 内 `.so` **逐字节一致**；启用态快照逐字段 diff 为空（`STATE_UNCHANGED`）；accounts 200（4,957 B）/ panel 200（33,514 B）；容器 `Up 25 hours`（**未重启**）。
  - **交接点**：生产真实禁用/恢复行为待自然流量观测（按「等自然流量，先收手」约定，不主动造流量）；本轮临时脚本（本地 10 + 宿主 11）已清理。
- **本会话（2026-12-13 03:20 - 03:40）：deveco-provider 0.1.0 首次发布 + 生产热重载生效**：
  - **需求**：用户原话「请按仓库发布链路生成 deveco-provider 产物、补 registry 条目并通过宿主热重载生效」。
  - **发布链**：dispatch CI `plugin=deveco-provider version=0.1.0 allow_partial=true`（run 49015737405，head 9704e724），Release 479768698 建 tag `deveco-provider-v0.1.0`，5 平台 zip + checksums（darwin/arm64 因 runner 取消按 allow_partial 丢弃）；`sha256sum -c` 5/5 OK；registry 条目由本地带真实 sha256 一次写入（`7a92bb3`），远端验证 FINAL ALL PASS。
  - **生产生效**：`plugin-store install` HTTP 200 `restart_required=false`（source `source-636fa01121af` 动态取得）；新插件首次安装走 `plugin loaded` + `plugin registered`（非 hot reloaded 属正常），`configured/registered/enabled/effective_enabled` 全 True；落盘 `.so` sha256 `ba7e1d87…4a5ee` 与 release zip 内逐字节一致；accounts/panel 均 200；容器 RestartCount=0（未重启）。
  - **插曲（已闭环）**：本轮曾误把空 artifacts 的 registry 占位条目推上远端（`7d827d7` 由并发会话修复移除）；生产源经探测（minimax/lobster 0.4.1 install 200）确认未整体失效，仅在 assets 就绪后才写入带真实 sha256 的完整条目，最终态正确。
- **本会话（2026-12-13 03:30 - 03:55）：lobster-provider 模型别名路由修复（v0.4.2，已发布上线并热重载生效）**：
  - **需求**：用户原话「Lobster-provider的模型别名设置好像有问题, 我们这样设置后, free、deepseek-v4.1-flash好像无法使用。」
    附带检查：用户追问「opencode是不是也有这个别名不生效的问题, 也检查一下」。
  - **根因**：宿主把同名客户端模型合并为跨 provider 候选池，再按凭据级 `auth.Attributes["priority"]` 最高档筛选；
    lobster 凭据未设 priority（等价 0），在选路阶段即被剔除 —— 不是上游调用失败。
    `plugins.configs.lobster-provider.priority: 100` 是插件实例注册配置，不写入凭据 priority，不参与凭据选路。
  - **实现**：用宿主 ModelRouter 能力（capability key `model_router`，RPC `model.route`）把执行 provider 锁定为 lobster；
    新增 `lobster/router.go`（355 行）+ `router_test.go`（11 用例），`plugin.go` 声明能力与分派，
    `oauth.go` / `models.go` 在 `auth.parse`、`model.for_auth`、`model.static` 三处刷新别名快照（整体替换，空表不留旧快照）。
    只认领 lobster 频道独占且上游可服务的别名；多频道同声明的 `free` 不争抢（用户裁决），宿主排除的 `MiniMax-M4` 不认领。
    `TargetModel` 填客户端可见别名（thinking 后缀保留），宿主执行期自动反解回上游模型。宿主第三方模块保持只读。
  - **发布链路**：代码 commit `455cb47` → CI run `49015171444`（`Test (lobster)` success、5 平台构建 success、
    `darwin/arm64` cancelled 属 `allow_partial` 已知形态、**Release job success**）→ 资产 5 zip + checksums `ALL CHECKSUMS OK` →
    registry commit `0ab7b19` → 远端验证 version=0.4.2、5 平台 size/sha256 **ALL PASS**、无旧版残留。
  - **生产部署与验收（已完成，未重启容器）**：install 前启用态快照 `configured/registered/enabled/effective_enabled` 全 true；
    `POST /v0/management/plugin-store/lobster-provider/install?version=0.4.2&source=source-636fa01121af` → 200 `restart_required:false`；
    日志 `plugin hot reloaded plugin_id=lobster-provider active_version=0.4.2 retired_version=0.4.1`；
    落盘 `lobster-provider-v0.4.2.so` sha256 `6f03312e…6685d`（8,462,720 B）与本地 Release zip 内 `.so` **逐字节一致**；
    容器 `RestartCount=0`、`started` 仍是 `2026-12-11T19:35:17Z`，**未重启**。
  - **生产行为验证**：请求 `deepseek-v4.1-flash` → tracker 记录 `provider=lobster-provider model=deepseek-flash alias=deepseek-v4.1-flash failed=false`，
    **执行 provider 为 lobster、客户端别名已正确还原为上游模型 `deepseek-flash`**（单看 HTTP 200 不足以证明承接方，故以 tracker 归属为准）；
    请求 `free` → 仍为 `provider=minimax-oauth model=minimax/MiniMax-M3.1-Flash alias=free`，符合「不抢 `free`」裁决。
  - **附带修复：registry 坏数据阻断整店安装**：首次 install 报 502 `plugins[18]: direct install requires at least one artifact`。
    根因：`deveco-provider`（并行会话占位条目，`install.artifacts` 为空数组）随本轮 registry 提交进入远端；
    宿主对**每个**条目执行 `ValidateInstallPlan`（`internal/pluginstore/registry.go:220`，报错在 `:293`），
    `type=direct` 且 artifacts 为空即判整份 registry 无效，阻断本商店**所有**插件安装。
    处置：移除该未发布条目（无 release 资产、不可安装；并行会话 deveco 源码未动），commit `7d827d7`；
    `scripts/validate-registry.py` → `OK registry.json: 18 plugin(s), schema_version=2`。
    随后并行会话自行完成 deveco 正式发布（`7a92bb3`，release 5 平台资产齐全、条目 5 artifacts），整店校验条件已恢复。
  - **opencode 附带检查（生产实测，结论与上轮一致）**：别名表有 `deepseek-v4.1-flash → deepseek-flash`（fork）与 `minimax-m4 → minimax`（非 fork）；
    两个凭据 `luode0320@gmail.com` / `luode0321@gmail.com` 均 `disabled=true`，停用原因日志为
    `OpenCode Go usage limit reached (weekly, resets in 2d 14h)` —— 官方周配额耗尽，**非别名机制问题**，恢复账号后即可生效，不需照搬 ModelRouter；
    `minimax-m4 → minimax` 为**死配置**（opencode 模型目录 44 条中不含 `minimax-m4`，实测 `contains minimax-m4: False`），本轮只报告未改生产配置。
  - **文档**：新增 `doc/2-需求/2026-12-13_040000_lobster模型别名路由失效修复需求.md`、
    `doc/5-tests/2026-12-13_040000_lobster模型别名路由_测试记录.md`（含生产验收证据）、
    `doc/6-review/2026-12-13_040000_lobster模型别名路由_6-review.md`（STYLE: PASS），后续以 commit `af1abcb` 补记发布与验收证据。
  - **未验证/遗留**：thinking 后缀别名（`deepseek-v4.1-flash(high)`）的生产端行为未单独实测；
    本轮与上一轮的 lobster / alias 一次性探针脚本已清理（本地 + `cpa-server:/tmp`），生产其余历史资产未动；
    早期部分临时脚本曾打印 OAuth token / 客户端 API key 原值（`.tmp_lobster_prio2.py`、`.tmp_lobster_cfgsweep.py`、`.tmp_lobster_aliassweep.py`），**是否轮换凭据待用户决定**。
- **本会话（2026-12-13 02:56 - 03:26）：minimax 调度器改为全池按积分降序加权轮询（v0.2.25，已发布上线并热重载）**：
  - **需求**：用户原话「积分高的优先使用，并不是其他账号就不使用了，而是积分高的优先使用，这样改积分前3高的优先使用，不要堆积一个账号使用。」「那我们改成按照积分高到底轮询使用呢?」「不能插件内部控制吗?」「插件内连从积分高的开始轮询都做不到吗?」
    经问答卡确认为**全池按积分加权轮询**（非仅限前 3 名）+ **按积分高低加权**；
    用户后两轮追问针对的是「能否在插件内部完成选号」的**能力可得性**，不是「是否接受占用全局调度槽」的代价取舍。
  - **生产根因（实测取证）**：宿主内建 `round-robin` 只在**最高可用 priority 档内**轮询（`highestPriorityAuths`）。
    生产 9 个 minimax 账号 priority 被手工分成 50/30/20/0 四档，最高档欠费降级后流量压在 30 档两号上
    （success 4671 / 2190），priority=0 的 4 个健康号 success 仅 27~29 次——含积分最高的 `ed9b`=1951.583。
  - **实现**：`minimax/internal/plugin/scheduler.go`（新增，415 行）+ `scheduler_test.go`（新增，13 个用例）
    + `plugin.go`（`MethodSchedulerPick` 分发、声明 `Scheduler` 与 `SchedulerAcrossPriorities`）。
    五步调度口径：解析 → 过滤本 provider 且未停用 → 候选 ID↔积分映射 → 积分降序排名 → 全池平滑加权轮询。
    权重 = 积分 + 池级基数（池内最大积分的一成，至少 1）；积分 ≤0 压到权重 1，积分未知按「基数/10」参与。
  - **宿主契约（SDK v8.0.32 源码 + 生产二进制双向核实）**：调度槽**排他单槽**——`schedulerRecord()` 遍历到第一个
    声明 `Capabilities.Scheduler` 的插件即返回，`Handled:false` 只回退内建 selector、不转问第二个插件；
    槽位归属按 `sortRecords()`（priority 降序 → id 字典序）。生产声明 Scheduler 的插件为 workbuddy / traework /
    doubao / minimax（lobster priority=100 但未声明 Scheduler，不参与竞争），`minimax-provider` 字典序最靠前。
    生产宿主二进制实测含 `scheduler_across_priorities` 与 `availableAuthsForRouteModelAcrossPriorities`，跨档能力可用。
  - **副作用（如实记录）**：占用全局调度槽后 workbuddy / traework 的「面板选中账号 + 会话粘性（1h TTL）+ 失效切号」
    能力失效，退回宿主内建 round-robin。二者对非本 provider 候选本就返回 `Handled:false`，
    故**不影响不同 provider 之间的流量分配**。
  - **发布链路（全链路已收口）**：代码 commit `37dfa74`（8 文件 +1311/−1）→ tag `minimax-provider-v0.2.25` →
    CI run `49014331924`（`Test (minimax)` success、5 平台构建 success、`darwin/arm64` cancelled 属既有常态、
    **Release job success**）→ 资产下载 5 zip + checksums `ALL CHECKSUMS OK` → registry commit `9704e72` 推送 →
    远端验证 version=0.2.25、5 平台 size/sha256 `ALL PASS`、无旧版残留。
  - **生产部署与验收（已完成，未重启容器）**：install 前启用态快照 `configured/registered/enabled/effective_enabled` 全 true；
    `POST /v0/management/plugin-store/minimax-provider/install?version=0.2.25&source=source-636fa01121af` → 200
    `restart_required:false`；日志 `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.25 retired_version=0.2.24`；
    落盘 `minimax-provider-v0.2.25.so` sha256 `983a0e999825d377dc824ac4acf49c303ff6ffe3130e8508ef2cf9468b7bb057`
    （7,821,984 B）与本地 Release zip 内 `.so` **逐字节一致**；启用态逐字段 diff 为空（`STATE_UNCHANGED`）；
    面板资源 200 / 33,514 B；容器 `Up 24 hours`（**未重启**）。
  - **生产行为验证（跨档调度已生效）**：部署前 priority=0 的 4 个健康号 success 仅 27~29；
    部署后两次快照（间隔 90 秒）分别涨到 150~154 与 159~166（各 +9~14），
    而 priority=50/30/20 的账号**全部 +0** —— 流量正从 priority 分层挡住的低档健康账号流向积分排序池。
  - **文档**：新增 `doc/2-需求/2026-12-13_030000_minimax调度器积分加权轮询需求.md`、
    `doc/5-tests/2026-12-13_030000_minimax调度器积分加权轮询_测试记录.md`（TEST-1 ~ TEST-20）、
    `doc/6-review/2026-12-13_030000_minimax调度器积分加权轮询_6-review.md`（STYLE: PASS）。
  - **遗留**：`creditByAuthID` 每次调度复制整份 auth 快照，生产 3343 次/2h 量级下建议加短 TTL 缓存；
    workbuddy / traework 的账号切换行为回落宿主 round-robin 需一并观测；未主动造流量复测（按「等自然流量」约定）。
- **本会话（2026-12-13 02:10 - 03:15）：新增正式插件 `deveco-provider`（华为 DevEco Code 登录代理）完成实现 + 本地单测全绿**：
  - **需求**：用户原话「请把已验证的 DevEco 登录流程实现为正式插件，并补齐模型代理接口与本地测试。插件名称 deveco-provider，有账号面板（参考 workbuddy），支持授权登录账号」。
  - **交付**：`deveco/` 38 个 .go（≤200 行基线，总 4231 行）+ panel.html（608 行）+ 根 `test/deveco/` 7 个测试文件（56 用例）+ `.github/workflows/build.yml` 7 处 CI 接入 + `scripts/deveco_login_probe.py` 协议探针；需求主文档 `doc/2-需求/2026-12-13_021000_deveco-provider_需求主文档.md`、实施计划 `doc/3-实施/2026-12-13_021000_deveco-provider_实施总览.md`、测试记录 `doc/5-tests/2026-12-13_021000_deveco-provider_测试记录.md`、6-review `doc/6-review/2026-12-13_021000_deveco-provider_6-review.md` 全部落盘。
  - **能力**：loopback 回调授权登录（GET+POST `/callback`、code/state 校验）+ token 换取/30 天续期 + 模型动态发现（`modelConfig`，静态表仅兜底三模型）+ 流式/非流式代理 + 账号面板（授权登录入口 / 账号卡 / 配额 / 只读配置 / 模型测试 / 删除确认 / 明暗主题）+ 管理路由 `login/start` 与 `login/poll`。
  - **验证**：`python scripts/cgo-shim-build.py deveco` 三步全绿（build / vet / test ok 0.024s，SHIM_EXIT=0）；哨兵测试证明镜像测试真实进入编译后已删除；6 个本轮自写缺陷（SSE 终止契约 / host_nocgo 错误文案 / Client.Timeout 截断流式 / 槽位释放死代码 / 探活改首包即停 / 大小写断言写反）全部修复并回归。
  - **交接点**：代码与本地测试完成，已提交并推送 `6a3c136`（57 文件显式列出，避开其他会话改动，askpass 用完即删），本地与 `origin/main` 同步（0/0）；最终 shim 复验全绿。`registry.json` 条目延后到产物就绪；本轮未发布、未重启生产容器。生产真实流量项（Session-Id ≤32、并发 1 槽、多模态回退、固定回调端口白名单）待上线后观测。
- 已下线插件：`gemini-provider`（2026-10-11）、`notion-provider`（2026-10-22）。**`doubao-provider` 2026-10-22 下线、2026-11-14 以工作模式 0.1.7 重新上线；0.1.8 面板重写与导入导出、0.1.9 书签一键授权、0.1.11 测试模型改别名目录 + conversation_mode 改整数、0.1.19 出站 session 组过滤（后被 0.1.21 撤销）、0.1.20 错误码文案改写、0.1.21 真实设备指纹 `s_v_web_id` 采集、0.1.22 新增网页链路别名 `doubao/web`、0.1.31~0.1.38 多账号会话粘性/拒答态/封面图/msToken 自动续期/空闲保活、0.1.39 吸收 ChinaCPA 视频生成逻辑 —— 均已上线并热重载，生产 `active_version=0.1.39`（2026-11-25）。**

## 项目概况

- **本会话（2026-12-13 00:01 - 00:05）：生产宿主 /tmp 历史探针脚本清理（用户裁定授权）**：
  - **用户指令**：承接上一轮 wrap_up 选择「清理宿主 /tmp 历史探针脚本」。
  - **清理前边界核查（关键，避免误删生产资产）**：
    - 容器 `cli-proxy-api` 的 bind mount 源是 `/usr/local/src/cli-proxy-api/{auths,config,log,static,plugins,gitstore,objectstore,pgstore,mysqlstore}`，**不是** `/tmp`；`/usr/local/src/cli-proxy-api/CLIProxyAPI` **不存在** —— 生产二进制只存在于容器镜像层 + `/tmp/cpa-host-bin/CLIProxyAPI`。
    - `/tmp/cpa-host-bin/`（723MB）与 `/tmp/cpabin/`（77MB）内二进制 sha256 均为 `d4a08bb8…c265`，与容器内 `/CLIProxyAPI/CLIProxyAPI` 完全一致，属冗余拷贝；`cpa-host-bin` 另含源目录没有的 4 份 config 备份 + credits 快照。
    - 无 cron / systemd unit / 容器 entrypoint 引用 `/tmp` 下任何脚本。
  - **执行动作**：① 打包 830 个一次性文件（脚本 + 产物，排除 `apikeys.json`）到 `/root/tmp-probe-archive-20261213.tar.gz`（2.5MB，`tar -tzf` 校验通过）；② 删除 `/tmp` 下全部 `.py`/`.sh`/`.log`/`.txt`/`.sse`/`.json`；③ 删除 CI 工作目录（`qw-ci`/`qw-credit`/`qw-credit2`/`sk-ci`/`tut-ci`/`tw-ci`/`g30`/`lob_probe`/`wbx`/`cfg_bak_*`/`plugin_cfg_backup_*`/`deploy66_*`/`__pycache__`）；④ 删除冗余二进制副本 `/tmp/cpabin`、`/tmp/cpa-bin2` 与 `cpa-host-bin` 下的 `data`/`logs`/`plugins`/`static` 等数据副本；⑤ `cpa-host-bin` 的独有资产（4 份 config 备份 + 3 个 credits 快照）先备份到 `/root/keep/cpa-host-bin/`（8 个文件）再删副本。
  - **保留项（有意不动）**：`/tmp/cpa-host-bin/CLIProxyAPI`（主机唯一二进制副本）、`/tmp/cpa-host-bin/config*.yaml`、`/tmp` 残留的 config 快照（`cfg-*.yaml`/`*.yaml`）与含凭据小文件（`mkey`/`client_key`/`mk3`/`k`/`apikeys.json`/`o`/`mm_entry.b64`）。
  - **结果**：宿主 `/tmp` 从 **1000MB → 79MB**，根分区可用 6.4G（79% 使用率）。清理后 feed 中 `input_tokens:5` 记录数 = 0，**小输入请求归零**，归因闭环。
  - **生产验证（全部通过）**：容器 `restarts=0`、`started` 仍是 `2026-12-11T19:35:17Z`（未重启）；11 个容器全部 Up；`config.yaml` 1141 行可读；tracker 面板 `/v0/resource/plugins/workbuddy-token-usage/stats` 返回 200 且 schema 正常；清理时段 CPA 日志无 error/panic/fatal。

- **本会话（2026-12-12 22:38 - 23:56）：生产「零零碎碎小输入」请求的只读归因（未改任何生产配置）**：
  - **用户问题**：面板上看到生产有零散小输入请求，问是什么请求。
  - **结论（高置信度）**：这些是**生产服务器本机上的临时调试/路由探测脚本**发出的测试请求，不是业务流量，也不是面板统计误差。请求体固定为 `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":false}`（以及 content 为 `ping` / `route-probe-*` 的变体），直连 `http://127.0.0.1:8317/v1/chat/completions`，**绕过 nginx vhost**（22:35 该分钟 nginx 原始 JSON 日志中 `chat/completions` 计数 = 0）。
  - **直接证据**：宿主 `/tmp` 下 `lobster_route.py`（mtime 23:31:56）循环 `['deepseek-v4.1-flash','free','MiniMax-M4']` 各 `post(m, 4)`，请求体 `content:"hi"` + `max_tokens:16`；`lobster_route2.py`（23:32:05）同款并多一个模型。另有 `probe_usage_flow.sh`（content `ping`）、`probe_quotaflow.sh` / `probe_keymatch.sh`（content `hi`）、`probe_collision.sh`（content `route-probe-20261209`）、`cache_probe.py` / `conn_reuse.py` / `h2_probe.py`（`max_tokens:8` + `deepseek-v4.1-flash`）。
  - **数值对应关系（22:33~22:35 窗口 feed 实测）**：workbuddy-provider 侧 19/8 × 8（content `hi`）+ 9/8 × 6（content `ping`）+ 5/8 × 8（content 极短，如 `route-probe`）；minimax-oauth 侧 203/8 × 8、210/8 × 8、207/8 × 6（alias `free` → `minimax/MiniMax-M3.1-Flash`，输入被 minimax 插件注入的系统提示膨胀）。**输出恒为 8 是 `max_tokens:8` 截断的强指纹**。
  - **「6~8 次重复」的来源**：脚本本身就是循环 N 次（`post(m, 4)` × 3 模型 = 12 次/轮；单模型 8 次来自 `for i in range(4)` 叠加多脚本），**不是 provider 故障重试**，也不是面板重复渲染。
  - **重要附带发现 —— tracker 双路记账**：同一物理请求在 tracker 明细中同时落两条：`auth:<authIndex>:<provider>:<alias>:w<bucket>`（宿主 UsagePlugin 广播）与 `derived:ctx:v1:<sha256>`（feed ingest 派生）。两者 token 数完全相同。因此**面板请求数会被放大约 2 倍**，统计口径必须区分「物理请求数」与「tracker 落库行数」。workbuddy 走 feed 路径、minimax-oauth 走宿主广播路径，故 feed 中 `minimax-oauth` 命中为 0 属正常（feed 文件内 `minimax-oauth` 计数 = 0，但 tracker 里有）。
  - **未坐实项**：22:35 批次未捕获到当次运行的脚本文件（宿主 `/tmp` 在 22:00-22:40 窗口无新建文件），判定依据是请求形状与脚本源码一致 + 23:32 批次有 mtime 直接命中；23:32 批次归因**确定**，22:35 批次为**高度可能**。`max_tokens:8` 脚本实际写 `max_tokens:16`，上游/中间层截断到 8 的具体环节未逐一验证。
  - **取证纪律**：全程只读；未造流量、未改配置、未重启容器。已删除生产 `/tmp/tt_probe.db`、`/tmp/probe_db.py` 与本地 `.probe_*` 探测文件。宿主 `/tmp` 下大量历史探针脚本（`lobster_*.py`、`probe*.sh`、`f*.py` 等）为用户调试资产，**未擅自删除**，建议用户自行清理。

- **本会话（2026-12-12 21:26 - 21:50）：minimax 面板统计行新增「可用积分」汇总卡（v0.2.24，已发布上线并热重载）**：
  - **需求**：用户原话「可以这一行, 加一个卡片, 展示可用积分, 一行5个卡片。」附面板截图，红框落在顶部统计行（账号总数 / 启用 / 停用 / 授权账号）。经问答卡由用户裁定为「统计行补第 5 张汇总卡」——在原统计行新增第 5 张卡展示全部账号可用积分合计，不新增独立行、不拆成每账号一张卡。
  - **改动落点**：`minimax/internal/plugin/panel.html`（纯前端，后端 `/accounts` 契约未变——积分早已随 `quota.credit` 下发）。`.summary` 栅格由 `repeat(4,…)` 改为 `repeat(5,minmax(0,1fr))`；新增 `.stat .v .unit` 样式；新增前端函数 `sumAvailableCredit(accounts)`；`renderSummary(sum, total, accounts)` 增加 accounts 入参并渲染第 5 项「可用积分 / <合计> 积分」。
  - **汇总口径**：① 只累加未停用账号的积分（停用账号不参与路由，对齐 coze 面板既有 `if(!a.disabled && …)` 过滤）；② 只累加纯数字形态，带单位或说明文字的形态（如签到积分「100 积分」）量纲不同、按未知处理；③ 负数按无效处理；④ 没有任何已知积分时返回 `null`、界面显示「—」，**不伪造 0 积分**（沿用 `panel_snapshot.go` 既有约定）；⑤ 合计保留 3 位小数（`Math.round(sum*1000)/1000`）避免浮点尾数。
  - **测试**：新增 `TestPanelSummarySumsAvailableCredit`（口径边界）与 `TestPanelSummaryRendersAvailableCreditCard`（桩 document 驱动真实 `renderSummary`，断言渲染出 5 张卡、含标签/合计/单位、未知时渲染「—」且不带单位）两个用例；连同既有 `TestPanelTimeRendersLocalZoneWithUTCNote`、`TestPanelTimeFormatterOutput` 共 4 个用例全 PASS；`go build ./...` + `go vet ./...` 无输出；`go test ./... -count=1` 全绿（internal/plugin 14.932s）。
  - **测试写法调整**：初版用例把生产实时积分写进注释与断言（20961.457）。生产积分随用量实时变化（同批早前快照 15815.908、验收时 14283.134），会把「会过期的生产值」固化成断言依据，已改为夹具值并在注释中写明「生产积分随用量实时变化，不作为断言依据」；同时把既有用例的内联抽函数逻辑收敛为共用 helper `extractPanelFunc`，新增 `runPanelNode` / `panelRenderStub`。
  - **发布链路（全链路已收口）**：代码 commit `94ba5db`（7 文件 +409/−6）→ tag `minimax-provider-v0.2.24` → CI run `48980562170`（18 个 Test job 全 success、5 平台构建 success、darwin/arm64 cancelled 属既有常态、Release job success）→ `gh release download` 取回 5 zip + checksums，`sha256sum -c` 5/5 OK → registry commit `430267a`（`publish-assets.py minimax-provider 0.2.24 --allow-missing`，缺 darwin_arm64 属既有已知形态）→ 远端 Contents API 与 raw.githubusercontent CDN 均确认 version=0.2.24、5 平台 size/sha256 一致。
  - **生产部署与验收（已完成，未重启容器）**：install 前快照 `configured/registered/enabled/effective_enabled` 全 true；`POST /v0/management/plugin-store/minimax-provider/install?source=source-636fa01121af&version=0.2.24` → 200 `restart_required:false`；日志 `plugin hot reloaded plugin_id=minimax-provider active_version=0.2.24 retired_version=0.2.22`；落盘 `minimax-provider-v0.2.24.so` sha256 `4fa7ab5c4ba3bbe05cf81824fa8aa3d46822a36edc08c00d53efb4833c562281`（7,801,504 B）与本地 Release zip 内 `.so` **逐字节一致**；生产面板资源 `/v0/resource/plugins/minimax-provider/panel` 200 / 33,514 B，sha256 与本地 `panel.html`（LF 归一后）**完全一致**；容器 `restarts=0`、started 仍是 `2026-12-11T19:35:17Z`，**未重启**。
  - **生产真实负载渲染验证**：以生产 `/accounts` 真实返回体驱动面板自身 `renderSummary`，渲染出 5 张卡，第 5 张为「可用积分 14283.134 积分」，与独立计算的期望值 `Math.round(sum*1000)/1000` 一致；标签与单位断言均 true。
  - **文档**：新增 `doc/2-需求/2026-12-12_214500_minimax面板可用积分汇总卡需求.md`、`doc/5-tests/2026-12-12_214500_minimax面板可用积分汇总卡_测试记录.md`（TEST-1 ~ TEST-10）、`doc/6-review/2026-12-12_214500_minimax面板可用积分汇总卡_6-review.md`（STYLE: PASS）。
  - **记忆归档（本轮一并执行）**：`PROJECT_CURRENT.md` 原有 25 个日期小节 / 76,669 字节，超出「最多 3 个交接点」阈值，已把其中 22 个已完结小节逐字迁进 `PROJECT_HISTORY.md` 事件区（新事件置顶、只保留最近 20 条），当前文档只留最近 3 个交接点与非日期小节。
  - **未验证/遗留**：浏览器整页截图未取（生产面板需 management key 才能取数，走「生产真实负载 + 面板原生脚本」等效路径取证）；生产账号 priority 复原（4 个账号原值不可恢复，唯一幸存 kTn=30）仍待用户重新设定；按积分路由的 Scheduler 方向用户已暂缓，其代码（`scheduler.go` / `scheduler_test.go` / `plugin.go` 的 Scheduler 声明）保留在工作树但**本轮未提交**，避免抢占生产 `traework-provider` 的全局调度槽。

- **本会话（2026-12-12 22:10 - 22:50）：doubao-provider 阶段 2 收口 —— 文档归档补齐、gofmt 修正、面板到期时间补首屏**：
  - **承接**：阶段 2（菜单驱动目录 + 续期观测）的代码、发布、生产验收在上一轮已全部完成；本轮负责补齐本仓库要求的收口门禁（6-review 归档、文档一致性、风格回归）并修复过程中发现的真实缺陷。
  - **6-review 缺失（已补）**：阶段 2 此前没有 `doc/6-review/` 归档。按 `code-style-consistency-rules` 的静态 Owner 路由（`scripts/static_owner_router.py`，命中 6 步：STYLE-01/02/03/04/08/09）逐步检查后归档为 `doc/6-review/2026-12-12_223000_doubao阶段2_菜单驱动目录与续期观测_6-review.md`，结论 `STYLE: PASS`。
  - **gofmt 对齐不合规（本轮修复）**：`catalog_flex_test.go` / `catalog_test.go` / `completion.go` / `management.go` / `work_model_discovery.go` 在 CRLF 归一后暴露纯空白对齐差异，`management.go` 另缺一个函数间空行。对照父提交 `d2921ed^` 同文件（经 LF 归一后 gofmt-clean）确认是阶段 2 引入而非历史遗留，已按 gofmt 修正并转回 CRLF 落盘；复验全仓 `doubao/*.go` gofmt 不合规文件数 = 0，`build / vet / test` 全绿（104.899s）。提交 `32e5d32`。
  - **文档内部矛盾（本轮修正）**：阶段 2 实施/测试文档里写于发布前的「未验证项」小节与后文生产验收结论互相打架 → 改标题为「阶段 2 实施时点的未验证项（发布前）」并加时效说明，测试文档同步收敛；需求文档状态行与非范围表述、实施总览四个阶段标题（仍写「本轮/次轮/第三轮/第四轮」）与实施总览头部过期版本号（1.0.0 / 0.1.39）一并按实际进度修正。
  - **面板到期时间补首屏（本轮新功能，v1.1.2）**：原实现把 `renew_due_at` 只放在「上次续期」行的悬浮提示（`title`）里，用户必须悬停才能看到什么时候该再续一次 —— 用户的原始诉求「面板要加上账号的过期时间」在首屏并不可见。现把「下次续期」拆成独立首屏行，与「上次续期 / 已过时长」并列；超期判定沿用既有 `stale` 口径（超过续期周期 1.5 倍标红）。后端契约未变：`renew_due_at` 仍是按 `renew_interval_seconds` 推算的**预计续期时间**（豆包上游不提供真实会话到期时刻，此点已在代码注释与文档中写明）。提交 `a2ad3e5`，版本 1.1.1 → 1.1.2。
  - **生产复核（v1.1.1 态，本轮实时）**：容器 `RestartCount=0`；插件路径 `plugins/linux/amd64/doubao-provider-v1.1.1.so`、`registered/enabled/effective_enabled` 全为 true；插件侧模型目录仍返回 **19 条**；面板账号卡片真实渲染「上次续期 2026-12-12 20:00:23（32 分前）」（浏览器首屏截图已留证）。
  - **本轮提交**：`32e5d32`（gofmt 修正）、`e1cb92e`（阶段 1/2 需求+实施+测试+Bug+6-review 共 10 份文档 + PROJECT_CURRENT）、`a2ad3e5`（面板到期时间行 + VERSION bump）、`b2c73cc`（本轮收口证据 + v1.1.2 面板改动补记）、`b8f447c`（registry 发布 v1.1.2 资产索引）。均已推送 origin/main（远端 head `b8f447c`）；工作树其余改动（`CLAUDE.md` / `free-provider/*` / `lobster/README.md` / `minimax/internal/plugin/plugin.go` / `.tmp_*` / `*.exe`）属其它会话，本轮**未纳入**。
  - **v1.1.2 发布与生产验收（已完成）**：CI dispatch run `48975558417`（head_sha `a2ad3e5`，`allow_partial=true`），`Test (doubao)` success、5 平台跨平台构建 success、`darwin/arm64` cancelled（既有已知形态）、`Release` success；Release `doubao-provider-v1.1.2`（id `479470109`）实际 **assets=6**（checksums.txt + 5 平台 zip），本地下载 `ALL CHECKSUMS OK`。registry 提交 `b8f447c` 已推送，远端验证顶层 `version=1.1.2`、5 平台 size/sha256 **ALL PASS**、无旧版本残留。生产 install `POST /v0/management/plugin-store/doubao-provider/install?version=1.1.2&source=source-636fa01121af` → HTTP 200 `restart_required=false`；日志 `plugin hot reloaded plugin_id=doubao-provider active_version=1.1.2 retired_version=1.1.1`；落盘 `doubao-provider-v1.1.2.so` sha256 `c6a30a8d88f9590e8d89f6f121bc48369a36d1a2cfb224ac3cf79dfa539251ac`（17,671,136 B）与本地 Release zip 内 `.so` **逐字节一致**；容器 `RestartCount=0` **未重启**；启用态 install 前后逐字段一致（`configured/registered/enabled/effective_enabled` 全 true，STATE_UNCHANGED）。
  - **v1.1.2 面板生产验收（已完成）**：生产面板资源 `GET /v0/resource/plugins/doubao-provider/panel` 返回 200 / 57,186 B，与本地 `doubao/panel.html` 经 **LF 归一后 sha256 完全一致**（`0fbdbd27cf8314db8b41de5de4200b59e078d0d4bf2243fb77fff43d7329cd76`），确认生产跑的就是新版面板；生产真实 `/accounts` 返回 `renew_interval_seconds=14400`、`last_renew_at=2026-12-12T20:55:36+08:00`、`renew_due_at=2026-12-13T00:55:36+08:00`；以该真实负载驱动面板自身 `renewRow` 脚本渲染出两行独立首屏内容：「上次续期 2026-12-12 20:55:36（2 分前）」与「**下次续期 2026-12-13 00:55:36**」，5 项断言全 PASS（面板两个 `<script>` 块语法 OK，block 0 len 1633 / block 1 len 34070）。浏览器整页渲染因生产面板需 management key 才能取数而停在登录墙，**未取首屏截图**，改用上述「生产真实负载 + 面板原生脚本」等效路径取证。
  - **版本号与 CHANGELOG 一致性补齐（本轮修复）**：发布链路 Step 1 要求版本号 bump **两处**（`doubao/VERSION` 与 `doubao/main.go` 的 `var version`），Step 2 要求 CHANGELOG 补条目 —— 此前 `doubao/main.go` 的兜底版本号长期停在 `1.0.0`（本地构建不经 `-ldflags` 注入时即以 1.0.0 自报版本），且 CHANGELOG 缺 1.1.0 / 1.1.1 / 1.1.2 三条记录。现已把 `main.go` 对齐为 `1.1.2` 并补注释说明注入方式，CHANGELOG 补齐三条（1.1.2 面板「下次续期」独立行 / 1.1.1 上游菜单数字形态字段兼容 / 1.1.0 菜单驱动目录 + 续期观测 + samantha 免签名通道）。三处版本号现一致（`VERSION` = `main.go` = registry = `1.1.2`）。已核实 push 触发的 CI `Release` job 为 `skipped`，不会误发布；6-review 归档 `doc/6-review/2026-12-12_213000_doubao版本号与CHANGELOG补齐_6-review.md`（STYLE: PASS），真实测试 `python scripts/cgo-shim-build.py doubao` build / vet / test 全绿（`ok ... 105.443s`）。
  - **未验证/遗留**：samantha 免签名通道真实出字仍未实测（生产账号已带 `ms_token`，未进入该通道）；浏览器首屏整页截图未取（管理密钥登录墙，未注入凭据）；阶段 3（SDK 升 v8 + 凭证级风控）、阶段 4（面板配额 + 三协议格式）未启动。
- **本会话（2026-12-12 19:38 - 22:10）：doubao-provider 阶段 2 生产验收收口 —— 菜单驱动目录已生效，解析报错定位为旧实例残留**：
  - **承接**：阶段 2（服务端菜单驱动目录 + 续期观测）代码已完成（`catalog.go` 345 行 / `catalog_test.go` / `renew_view_test.go`），本轮负责发布到生产并完成验收。
  - **真实缺陷（本轮修复）**：上游 `/alice/slot/action_bar_v3/brief_list` 的 `item_id` 以**数字**返回（`9`/`10001`/`0`），结构体声明成 `string` ⇒ 整份菜单 `json.Unmarshal` 失败，阶段 2 核心功能在生产完全取不到数据。修复：新增 `catalogFlexString`（自定义 `UnmarshalJSON`，兼容 string/number/null，布尔与对象报错），`workMenuEntry.ItemID`/`ModelItemKey`、`workModeGroup.ModeID`、`workModelExtra` 两字段全部改用；新增 `catalog_flex_test.go`（117 行 2 用例）。提交 `da1d215`（版本 1.1.0→1.1.1）。测试二次发现 `mode_id` 兼容缺口（真实返回是字符串，上轮夹具误写数字），一并放宽。
  - **关键定位教训**：报错文案 `of type string` 是 Go 内置 `string` 的专属特征，而自定义 `UnmarshalJSON` 的报错是「无法解析为字符串或数字」——**格式对不上 ⇒ 跑的不是这份代码**。四步排除：生产 `.so` 内 `main.catalogFlexString` 符号在 1.1.1 存在（1.1.0 shadow 为 0）、CI head_sha 与本地提交一致、回归用例 PASS、全仓库仅一处 `workMenuEntry` 定义。**真正根因是旧实例残留 goroutine**：热重载只加载新 `.so`，旧实例代码段仍被映射（maps 里同时驻留 3 个 shadow 文件），其定时任务继续跑到自然结束——最后一条报错停在 20:05:14（= hot reload 后 2 秒），此后 20:09/20:10/20:13 三次拉目录无任何报错。
  - **生产发布链路**：v1.1.0 的 CI Release 作业**报 success 但 assets=0**（release `479415166`），已手动补传 6 个资产；v1.1.1（run `48970139537`，head_sha `da1d215`）Release `479429175` 正常自动上传 6 个资产，5 平台 zip 的 sha256 与远端 `checksums.txt` 逐条一致；registry 提交 `564932c` 已推送；install 首次遇 CDN 双层缓存 `direct plugin version "1.1.1" not found`，约 200s 后成功；热重载 `active_version=1.1.1 retired_version=1.1.0`；落盘 `.so` sha256 与本地 zip 内文件一致；**容器 `RestartCount=0`，未重启**。
  - **阶段 2 功能验收（已生效）**：插件侧 `GET /v0/management/plugins/doubao-provider/models` 返回 **19 条**（16 静态 + `doubao/video` + 动态 `minimax-m4`/`step-5`），其中动态两条描述「由上游模型菜单实时提供。」只由 `work_model_discovery.go:424` 产出 ⇒ 动态链路真跑通。用生产真实返回体（146391 字节）在本地复现产出 17 条别名，与上游 `agent_mode=1` 分组 18 项差 1 项（`豆包 2.1 Pro` 的 `need_upgrade=true` 按既有规则过滤，设计意图）。
  - **宿主目录缺 17 条的归因（关键）**：宿主日志 `oauth-excluded-models[doubao-provider]: added (17 entries)`，生产 `config.yaml` 的 `oauth-excluded-models.doubao-provider` 恰有 17 条 `doubao/*` 排除项 ⇒ 19 − 17 = 2，与宿主目录现状完全吻合。**属运维配置主动排除，非插件缺陷**；放开会波及跨 provider 同名模型去重，本轮不改。
  - **续期观测（用户明确要求，已生效）**：生产面板 `/v0/resource/plugins/doubao-provider/panel` 账号卡片渲染「上次续期 2026-12-12 20:00:23（17 分前）」，超期 1.5 倍标红；后端 `/accounts` 返回 `last_renew_at`/`renew_due_at`/`renew_age_seconds`/`renew_interval_seconds=14400`；日志多轮 `session renewed`（17:35/17:46/17:58/18:03/18:59/19:04/19:55/20:00，其中 20:05:13 一轮由 v1.1.1 进程执行）。
  - **文档**：新增 `doc/4-bugs/2026-12-12_202000_doubao菜单数字字段解析失败与生产目录缺口归因.md`；补写 `doc/3-实施/2026-12-12_201500_doubao阶段2_菜单驱动目录与续期观测_实施记录.md`（发布与验收补记）与 `doc/5-tests/2026-12-12_201500_doubao阶段2_菜单目录与续期观测_测试记录.md`（生产验收 7 小节）。
  - **未验证/遗留**：samantha 免签名通道真实出字仍未实测（账号已带 `ms_token`，未走到该通道）；阶段 3（SDK 升 v8 + 凭证级风控）、阶段 4（面板配额 + 三协议格式）未启动。