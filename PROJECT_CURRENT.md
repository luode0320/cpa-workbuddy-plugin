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

- **本会话（2026-12-12 12:29 - ）：workbuddy 1.1.1 / traework 1.0.6 面板新增 token 授权到期时间展示（已发布上线并热重载）**：
  - 需求：两个面板的账号卡片都要展示 token 授权过期时间（用户本轮唯一诉求）。
  - 实现（5 文件，均为「已有数据未展示」的最小三处改动）：workbuddy `panel.go` 的 `wbAccount` 加 `ExpiresAt`/`expires_at`（unix 秒 >0 才格式化 RFC3339，`buildDashboardEx` 赋值）+ `panel.html` 加「授权到期」条件行（复用 `fmtCST`）；traework `active_auth.go` 的 `traeAccountView` 加 `ExpiredAt`/`expired_at` + `management.go` 的 `handleAccounts` 赋值 `a.ExpiredAt`（RFC3339）+ `panel.html` 补入同款 `fmtCST` 并加「授权到期」条件行。
  - 验证：`python scripts/cgo-shim-build.py workbuddy` build/vet/test 全绿（46.9s，本机无 gcc 走标准 cgo-shim）；traework `go build ./...` + `go test -count=1 ./...` 全绿（4.0s）；两 panel.html 内联 JS `node --check` 均 OK；5 改动文件等价污染扫描 POLLUTION: PASS；6-review `doc/6-review/2026-12-12_123000_面板授权到期时间展示_6-review.md` STYLE: PASS。
  - 文档：`doc/2-需求/2026-12-12_123000_面板授权到期时间展示需求.md`、`doc/5-tests/2026-12-12_123000_面板授权到期时间展示测试.md`。
  - **发布上线（2026-12-12 13:01，用户当轮显式授权）**：代码 commit `ba1d735`（14 文件，含 3 份研发文档）→ 两次 push（`ba1d735` 代码 + `e15d0ac` registry，中间 `1b13dd4` 为并行会话 minimax registry 更新与本轮无关）→ dispatch run 48932831286/48932829164（Release job 均 success，run 顶层 cancelled 为 allow_partial 预期，各 5 平台 + checksums）→ 两插件 assets ALL CHECKSUMS OK → publish-assets.py 原子更新 registry → 远端验证 5 平台 size/sha256/URL 全 OK。
  - **生产热重载**：`GET /v0/management/plugin-store` 发现 source id `source-636fa01121af`（不硬编码）；cpa_management_key 经 bcrypt 离线验证 True 后 install。workbuddy `hot reloaded active_version=1.1.1 retired_version=1.1.0`，traework `active_version=1.0.6 retired_version=1.0.5`；落盘 .so sha256 与本地 release zip 逐字节一致（workbuddy `8b1ef663…`、traework `8da029b2…`，排除假发布）；两插件启用态 install 前后全 True（STATE_UNCHANGED）；accounts/panel 均 200；容器 `restarts=0` 未重启。
  - **经验吸收**：发布 skill 新增踩坑 62 并修正 Step 11 残留检查脚本口径——旧版本号出现在 `versions[]` 历史块是 publish-assets.py 供宿主回滚的标准产物，不是残留；残留检查只能扫顶层 version + install.artifacts[*].url，扫整个 entry 会误报 FAIL。本次首轮验证即因口径过宽误报，精确定位后确认实际 ALL PASS。
  - 备注：官方污染扫描脚本因仓库根历史遗留 `nul` 保留名文件 rg 报错（os error 1），改用等价正则扫描改动文件；`nul` 已恢复原始 101 字节，未改动。

- **当前会话（2026-12-12 12:35 - ）：lobster-provider 0.4.1 八小时周期 + 令牌到期展示（已发布上线并热重载）**：
  - 需求：自动签到与自动续期改为 8 小时定时触发一次，账号面板展示 token 过期时间。
  - 实现（5 文件 + CHANGELOG + 6-review）：`config.go` 续期默认 24h→8h（`defaultRefreshIntervalSecs=8*60*60`）、签到默认 30→480 分钟；`config_test.go` 断言同步；`plugin.go` 配置项描述同步；`management.go` 的 `accountCredits` 新增 `token_expiry`（`expiresAt` 回退 JWT `exp`，UTC RFC3339），`creditsForEntry` 透传；`panel.html` 新增 `fmtExpiry` 本地+UTC 对照并在卡片展示令牌到期。
  - 语义澄清：`checkin_interval_minutes` 是「当日未签到时的重试间隔」，改 480 后调度器每 8 小时跑一轮，但每账号每天仍最多签一次（成功后当日跳过）；续期 `refresh_interval_seconds` 默认 28800 秒，宿主据此调度 RefreshAuth。
  - 本地验证：修复 `host_nocgo.go` 漏 `func main()` 后 `cgo-shim-build.py lobster` build/vet/test 全绿（纯 Go seam 门禁恢复；该修复不影响 CGO_ENABLED=1 release）。6-review `doc/6-review/2026-12-12_124000_lobster八小时周期与令牌到期展示_6-review.md` STYLE: PASS。
  - **发布上线（2026-12-12 13:26，本轮）**：版本 0.4.0→0.4.1；代码 commit `6ab5cea` + registry commit `c53bd54`（均两次 push，路径限定提交）；CI run `48935350301` Release success（6 assets，darwin/arm64 被 cancel 属 allow_partial 预期，run 顶层 cancelled 不算失败）；`publish-assets.py ... --allow-missing` 更新 5 平台 registry；远端验证 version=0.4.1、5 平台 size/sha256/URL 全 OK、残留检查 PASS（踩坑 62 口径）。
  - **生产热重载**：`GET /v0/management/plugin-store` 动态发现 source id `source-636fa01121af`（不硬编码）；管理密钥经本机 `.tmp_mkey.txt` 候选 + 容器内 config.yaml bcrypt 离线校验 True 后 install（密钥不回显、用完删 `/tmp/lobster_mkey`）。install 200 `restart_required=false`；`hot reloaded active_version=0.4.1 retired_version=0.4.0`；落盘 `.so` sha256 `5c0bbf93…c0311fe` 与本地 release zip 内逐字节一致；accounts/panel 均 200；容器 RestartCount=0 未重启；启用态 STATE_UNCHANGED；面板 `fmtExpiry`/`token_expiry`/`令牌到期` 三项均已上生产。
  - 注意：生产 config.yaml 若已显式设置 `refresh_interval_seconds`/`checkin_interval_minutes`，默认值改动不覆盖显式配置，需另行同步。时间口径采用本地时间 + UTC 对照（采纳 minimax「到期时间被误读成已过期」已验证修复）。
  - 经验吸收：发布 skill 新增踩坑 63（host_nocgo.go 缺 main 打断 cgo-shim、管理密钥候选来源扩展、完整发布链实测）。

- **本会话续做（2026-12-12 02:50-03:05）：traework-provider 1.0.5 发布收尾 + 生产热重载生效**：
  - 归一化代码（role_normalize.go + executor 两条出站路径、7 用例全 PASS、6-review STYLE: PASS、代码 commit c96f1a4）为上一会话成果，已在远端；本轮完成发布链收尾与生产验证。
  - registry：publish-assets.py traework-provider 1.0.5 --allow-missing 新增 versions[1.0.5] 块（脚本标准产物，非误裁历史版本）；validate-registry OK；路径限定 commit 50ed177 + push 成功。GitHub API 确认远端 version=1.0.5、5 平台 artifact size/sha256 全 OK、versions 块一致（raw CDN 短暂缓存延迟属已知现象）。
  - 生产：cpa-server install?version=1.0.5&source=source-636fa01121af → 200 restart_required=false；落盘 .so sha256 9b155680…d94404 与本地 release zip 逐字节一致（排除假发布）；日志 hot reloaded active_version=1.0.5 retired_version=1.0.4；容器 RestartCount=0 未重启。
  - feed 复测（诚实结论）：热重载后 18:59:52Z~19:04:29Z 约 4.5 分钟无 Codex×traework 流量（风暴会话 codex:01a262dc 在 12-11 13:00Z 后已不写 traework，当前 Codex 全走 workbuddy 且成功）⇒ 无法用生产 feed 直接观测「空响应率 93.3%→0」。替代证据：单测 TestTraeOutbound_NoDeveloperSurvives 端到端证明归一化生效；热重载后日志 param is invalid=0/11128=0/unapproved=0；对照通道 workbuddy×header 115 条空响应 0。2 条 emitted=false 均为热重载前旧日志（quota/eligibility 问题，非 param invalid）。
  - 待决策：是否主动构造 developer 角色请求经生产 traework 通道做单变量端到端复测（消耗额度 + 需真实客户端密钥，属 objective 之外的主动测试）。

- **当前会话（2026-12-12 02:10 - ）：minimax-provider 0.2.12（补续期重试用例）+ 发布链两处缺陷修复**：
  - **registry 历史版本被误裁（已修）**：0.2.11 发布时自写脚本按「只保留最新」重建 `versions`，把 `minimax-provider` 原有 8 条历史版本（0.2.3~0.2.10）全部删掉，`git diff f5600a1..f56fff2` 显示 `-333` 行。宿主按 `versions` 回滚/装旧版会失败。修复 commit `8c85ebe`（恢复 0.2.3~0.2.9）+ `f7a573f`（补回 0.2.10），远端现已 10 条：0.2.12/0.2.11/0.2.10/0.2.3~0.2.9。
  - **假发布判据补齐（已验）**：本地下载 Release `minimax-provider_0.2.11_linux_amd64.zip` 解包 `.so` sha256 = `507c76ff…1eaa52d4`，与生产落盘 `.so` 完全一致 ⇒ 排除「换文件名/假发布」。0.2.12 同样验：zip 内 `.so` = 生产 `3196ee9b…dac945`。
  - **续期重试用例（0.2.12）**：0.2.11 的 401/403 续期重试此前**无任何用例覆盖**，新增 `oauth_retry_test.go` 三条用例锁定「403→续期→新令牌重发一次成功」「续期被拒不再用旧令牌重发」「续期端点与推理端点分开计数」。踩坑：续期去重缓存按凭据 ID 全局共享，续期失败用例必须用独立凭据 ID，否则命中上一条用例缓存，出现「没有真实重试」的假通过。
  - **发布**：代码 commit `c0ac45d` → tag `minimax-provider-v0.2.12` → CI run 48847600914（Test (minimax) success、Release success）→ 仅 4 平台（darwin/amd64 本次被 cancel，与 darwin/arm64 长期缺 runner 同因，无 darwin 产物）→ registry commit `3b33a7d` → 生产 install?version=0.2.12 200 `restart_required=false` → `hot reloaded active_version=0.2.12 retired_version=0.2.11`，容器 `RestartCount=0` 未重启。
  - **0.2.12 生产真机验收**：`/v1/chat/completions` 200（base_resp.status_code=0、usage 含 thinking_tokens 31）；流式 200 完整 SSE（24 条 data:）；`/v1/messages` 200（stop_reason=end_turn）；`/v1/messages/count_tokens` 200 `{"input_tokens":204}`。
  - **仍未定位**：`/v1/responses` 实测 400 `invalid params`（非 401/403，与令牌无关），未确认是插件协议转换缺陷还是该网关不支持 Responses，本轮未改。
  - **Git 推送通道异常**：`ssh://git@ssh.github.com:443` 被本地网络中断（`Connection closed by 198.18.0.30`），HTTPS 推送首包也常 `curl 52`，需重试 1~4 次才成功；临时用 `git -c url.https://github.com/.insteadOf=ssh://git@ssh.github.com:443/ push origin HEAD:refs/heads/main`。`origin` 的 SSH 地址未改动。

- **历史会话（2026-12-12 01:30 - 02:10）：Codex 走我们渠道「慢」的持续监控与根因定位（只读生产取证，未改生产、未改插件代码）**：
  - **报单**：Codex 用我们渠道（CPA 网关 `api.luode.vip/v1`，Codex 侧 `wire_api=responses`）的模型非常慢，同模型其他 agent 不慢。
  - **结论（已证伪「模型慢」）**：严格同条件（同模型 `deepseek-v4.1-flash`、同输入档 150~300k、只看成功请求）TTFT Codex p50=2465ms vs header:1 p50=2278ms，仅差 8~20%；归一化 ms/1k input 互有高低。模型/上游/prefill 假设排除。
  - **真凶**：用户感知的「慢」是 **Codex 请求被会话亲和钉到 `traework-provider` 后 93.3% 的 HTTP 200 + 0token 空响应，触发客户端 1~2 秒一次无限重试**。决定性 2x2 证据（12-11 07:00-09:00 同窗）：同 traework 通道 Codex 357 条请求空响应 333 条（93.3%）、clientreq 222 条仅 1 条（0.5%）；同 Codex 走 workbuddy 通道 164 条空响应 0 条。风暴会话 `codex:01a262dc` 07 点一小时失败 229 次。单条空响应 latency 仅 1~4s，是重试累积放大成「非常慢」。
  - **代码级根因（2026-12-12 深挖坐实）**：Codex 用 `wire_api=responses`、system prompt 以 `developer` 角色发出（一手抓包 `analysis/tmp/v_orig.json` / `codex_trace.log`）；traework `stream.go:1283 toTraeMessages` 把 role 原样透传、`policy.go:360` 把 developer 判合法，**全链路缺 workbuddy 特有的 `normalizeDeveloperRoleInPlace`**（developer→system）。12-03 一手 A/B：developer→`400/11128`、仅改 system→`response.completed` 成功（out.txt/out2.txt）。12-11 风暴错误文案换成 `We're sorry, the param is invalid`（48h 666 次、全 deepseek-v4.1-flash；精确计数 `code:11128`=0、`unapproved channel`=0），被 `isRequestShapeErrorBody` 判为不换号快速失败→客户端无限重试。决定性交叉：333 条失败全来自同一会话 `codex:01a262dc`、换遍 29 账号全败，同期另两会话同模型同通道 24 条全成功且与失败 auth_index 有交集⇒账号/模型/provider 全排除，唯一因子是请求体 developer 角色。日志口径纠错：SSE event:error 在日志里是 `err=upstream 200: <正文>`、无 event:error 字面量，上一轮 grep event:error=0 是错误口径。修复路径明确（移植 developer→system 归一化），属代码改动+发布，本轮未实施。
  - **口径陷阱**：feed 的 `source` 是 API key 来源、不能区分客户端；唯一可靠字段是 `session_key` 前缀（`codex:` / `clientreq:` / `header:`）。12-02/12-03 的 2904 次 400 为整百倍数测试探针，非真实流量。
  - **产物**：生产取证脚本与导出 feed 已全部清理（服务器 /tmp 与本地 `.tmp-*`）；知识库新增《Codex渠道慢的真实根因-traework空响应重试风暴非模型慢》并挂载「插件体系与扩展架构」MOC。
  - **仍未做**：用户本轮明确选择「深挖代码级根因」而非建定时监控，根因已坐实；把 developer→system 归一化移植到 traework 消除空响应风暴属代码改动+发布，未获实施授权，本轮仅定位未改码。持续监控（cron）机制仍未落地，按用户选择暂缓。

- **当前会话（2026-12-12 00:40 - 01:30）：minimax-provider 0.2.9/0.2.10：面板数据持久化，打开面板直读落盘快照，已发布并热重载**：
  - **需求**：用户「面板数据，例如授权时间，积分等信息都应该参考 workbuddy 一样持久化，打开面板直接从持久化数据中读取就行」。
  - **根因**：面板额度与探活结果原存在纯内存 `panelCache`（panel.go），进程重启即清空，只有用户手动点「刷新/探活」才填充；重启后打开面板积分、授权到期、签到状态全空。
  - **实现**：新增 `minimax/internal/plugin/panel_snapshot.go`——sidecar `data/minimax-panel.json`（版本化结构、载入一次、键级合并、唯一临时名+原子重命名），参照同仓库 `workbuddy/credits_snapshot.go`；新增后台刷新任务，启动时立即刷新一次、随后每小时刷新全部账号额度并落盘，随插件停止关闭；`panel.go` 的 `buildDashboard` 改为先读落盘快照（缺失才回退内存镜像），刷新/测试/删除三处写入点回写落盘；`refreshQuota` 改为接收调用方 `ctx` 使任务可取消。
  - **合并语义（重要）**：宿主热重载不调用退役实例 shutdown（旧实例后台任务会继续写盘），故合并按「取回时刻更新者胜出」取舍，避免旧实例用旧数据覆盖新实例刚取回的数据；已加 `TestPanelSnapshotMergeKeepsNewerFetchTime` 锁定。删除场景不走键级合并，直接移除条目。
  - **验证**：go build ./...、go test ./internal/plugin/ ./internal/config/ -count=1 全绿（plugin 17.2s）；go test -race 持久化用例全绿；新增 5 例单测（往返、磁盘独有条目合并、取回时刻取新、删除清理、坏文件容错）；OCR `[ocr-evidence-ok] files=7`（快照 sha256:df28de89…2ade3）、6-review STYLE: PASS、7 改动文件 CRLF。
  - **发布与生产**：代码 commit 58d8bf5（8 文件 +709/−8）→ dispatch run 48826715918（Release job success、5 平台、darwin/arm64 cancelled 常态，run 顶层 cancelled 属预期）→ ALL CHECKSUMS OK → registry 034a7df → 远端验证 ALL PASS → 生产 install?version=0.2.9&source=source-636fa01121af 200 restart_required=false → plugin hot reloaded active_version=0.2.9 retired_version=0.2.8（00:51:08）；落盘 .so sha256 8ef6d276…59bb07 与本地 Release zip 内逐字节一致；accounts version=0.2.9 HTTP 200（5 个 OAuth 账号均有 credit/fetched_at）、panel HTTP 200、sidecar 已生成 1685B（version=1、5 账号、不含任何凭据字段）、启用态 install 前后全 True 不变、容器 restarts=0 未重启。
  - **过程中修掉的两个真实缺陷**：① `ensurePanelCacheLoaded` 自带加锁而 `buildDashboard`/`handleLifecycle` 原调用点已持有 `panelCache.mu`，sync.Mutex 不可重入会死锁（测试曾挂起）→ 改为调用点在锁外；② `refreshQuota` 硬编码 `context.Background()` 使后台任务无法取消 → 改为接收调用方 ctx 并向下透传。
  - **0.2.10 边界修复（0.2.9 OCR/6-review 复审后）**：① **遍历超时后不落盘**——`runPanelSnapshotTask` 在 `ctx.Err() != nil` 时直接 `return`，本轮已取回的数据被整体丢弃（账号数增长到单轮超时后快照长期写不进磁盘）→ 改为 `break`，已取回部分仍落盘；② **已删账号被退役实例写回**——宿主热重载不调用退役实例 shutdown，旧实例内存仍持有已删账号键，合并时会被写回磁盘 → `persistPanelSnapshot(live map[string]struct{})` 新增宿主账号清单剔除（磁盘与内存两侧都剔），`panel.go` 三处调用点传 `nil`（拿不到全量清单时不剔除）；③ 新增 `TestBuildDashboardReadsQuotaFromDisk`，锁定「打开面板直读持久化数据」这条核心路径（此前无任何用例经过 `buildDashboard`）。
  - **0.2.10 验证**：go build ./...、go test ./internal/plugin/ ./internal/config/ -count=1 全绿、go test -race 持久化用例全绿；6 个新增用例全 PASS（往返、磁盘独有条目合并、取回时刻取新、删除清理、坏文件容错、面板直读磁盘）；OCR `[ocr-evidence-ok] files=7`（快照 sha256:07336d73…201643）、`doc/6-review/2026-12-12_0125_面板快照边界修复_6-review.md` 结论 STYLE: PASS、7 改动文件 CRLF。
  - **0.2.10 发布与生产**：代码 commit 847129f → dispatch run 48831473045（Release job success、5 平台）→ ALL CHECKSUMS OK → registry 5836c19 → 远端验证 ALL PASS → 生产 install?version=0.2.10&source=source-636fa01121af 200 restart_required=false → plugin loaded / plugin registered / hot reloaded active_version=0.2.10 retired_version=0.2.9（01:18:11）；落盘 .so sha256 e9472b87…dcb6cf52 与本地 Release zip 内逐字节一致；启用态 install 前后全 True 不变、容器 restarts=0 未重启。6-review 归档 commit 67a4d2b 已推送。
  - **0.2.11 已打通授权账号真实推理（2026-12-12 02:01）**：根因是 `resolveExecution` 只认 `AuthAttributes["api_key"]`，OAuth 账号没有该属性 → 一律判 `selected auth has no api key`，宿主 failover 到别的 provider（`/v1/models` 能看到模型但请求全部失败）。修复：① 无 `api_key` 时从宿主下发的 `StorageJSON`（凭据原文）读 `access_token`；② 端点固定为账号网关 `agent.minimaxi.{com,io}/mavis/api/v1/llm/v1/messages`（该网关 `/chat/completions` 实测 503 `direct_route_not_configured`）；③ 非流式/流式/count_tokens 三条路径 401/403 先续期再重发一次；④ keyless 空闲态仅对带 `access_token` 的记录用配置快照兜底目录（API Key 记录仍失败、不触达上游，`TestKeylessIdleBlocksUpstreamOperations` 保持绿）；⑤ `resolveCredential` 不再用空 key 匹配已配置键。
  - **0.2.11 生产验收（真实客户端密钥打到 8317）**：`/v1/chat/completions` MiniMax-M3.1-Flash 非流式 200（含 thinking+text、usage、base_resp.status_code=0）；流式 200 完整 SSE（message_start/ping/content_block_delta…）；`minimax/MiniMax-M3` 200；原生 `/v1/messages` 200；`/v1/messages/count_tokens` 200 `{"input_tokens":204}`。热重载 `active_version=0.2.11 retired_version=0.2.10`，落盘 .so sha256 507c76ff…1eaa52d4。5 个授权账号凭据未被追踪改动（api_key 仍为空、token 长度 60），账号列表全部 active、额度已刷新。
  - **历史待办（已随 0.2.11 关闭）**：OAuth 账号真实推理端点协议此前未接入 executor.go。
- **历史会话（2026-12-11）：minimax-provider 0.2.7/0.2.6/0.2.5/0.2.4/0.2.3 均已发布并热重载**（细节见 minimax/CHANGELOG.md 与 PROJECT_HISTORY.md）：0.2.7 拆分 model.static/model.for_auth 修复宿主原生「支持的模型」弹窗对 OAuth 账号为空（models_count=2）；0.2.6 面板「测试模型」弹窗 + 顶部汇总精简；0.2.5 access_token 自动续期 + 24h 保底（已由 0.2.8 的 8h 自动任务覆盖）；0.2.4 授权保存失败 + 积分/签到/检查；0.2.3 国内区登录失败 + OAuth 默认 cn（教训：darwin/arm64 取消是长期态、allow_partial 需 dispatch、raw CDN 有缓存延迟）。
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
