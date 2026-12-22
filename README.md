# cpa-workbuddy-plugin — CLIProxyAPI 插件集合

[CLIProxyAPI (CPA)](https://github.com/router-for-me/CLIProxyAPI) 的 Go 原生插件集合，将主流 AI 服务与私有逆向协议封装为 **OpenAI / Anthropic 兼容 Provider**，供 CPA 网关统一调度。套件支持多账号运维管理、账号故障禁用与探活自愈、40x 同请求换号重试、会话粘性路由、动态模型发现与别名映射、流式长推理稳定性加固（首包即停与 liveBody 实时流）、每日自动签到与积分生命周期管理，以及统一 Token 用量统计与实时看板。

本文档只介绍以下六个插件。每个插件采用独立模块、独立版本与独立 Release 生命周期管理：

| 插件 ID | 源码目录 | 服务商 / 目标服务 | 当前版本 |
|---|---|---|:---:|
| [`workbuddy-provider`](#workbuddy-provider--腾讯-codebuddy-provider) | [`workbuddy/`](workbuddy/) | 腾讯 CodeBuddy（CN + Global） | `v1.1.1` |
| [`traework-provider`](#traework-provider--trae-solo-provider) | [`traework/`](traework/) | TRAE SOLO（字节跳动 AI IDE） | `v1.0.6` |
| [`opencode-provider`](#opencode-provider--opencode-go--go-plus-provider) | [`opencode/`](opencode/) | OpenCode Go / Go Plus（opencode.ai） | `v1.0.15` |
| [`minimax-provider`](#minimax-provider--minimax-provider) | [`minimax/`](minimax/) | MiniMax（M Plan 订阅 + 按量 API Key） | `v0.2.17` |
| [`lobster-provider`](#lobster-provider--有道龙虾-lobsterai-provider) | [`lobster/`](lobster/) | 网易有道 LobsterAI（有道龙虾） | `v0.4.1` |
| [`workbuddy-token-usage`](#workbuddy-token-usage--用量统计-dashboard) | [`token-usage-tracker/`](token-usage-tracker/) | 统一 Token 用量统计与实时看板 | `v1.0.0` |
| `shangtang-provider` | [`xiaohuanxiong/`](xiaohuanxiong/) | shangtang（xiaohuanxiong.com） | `v0.1.3` |

> 注：版本以 [registry.json](registry.json)（CPA 插件商店官方可直接安装版本）为准；源码目录内 `VERSION` 可能包含已开发完毕的更高版本。

---

## 插件深度总览

### workbuddy-provider — 腾讯 CodeBuddy Provider

覆盖国内版 `copilot.tencent.com` 与国际版 `workbuddy.ai`（统一基线架构）：

- **OAuth 登录** — 多账号 `workbuddy-<uid>.json` 写入宿主 auth 目录；面板登录轮询按文件路径严格去重。
- **动态模型发现** — 上游 models API 实时拉取 + 5 分钟缓存 + 静态兜底；支持宿主 `oauth-model-alias` 与 `oauth-excluded-models` 治理；兼容宿主 YAML block sequence 与多行 JSON 两种 models 落库形态。
- **模型缓存按账号分片** — 缓存与负缓存均以宿主 `req.AuthID` 为键，单账号 Token 失效不再污染整池；发现失败时回退该账号**最近一次成功**的模型列表（stale-while-error），绝不返回空列表——宿主收到空列表会注销该账号全部模型，进而 `400 unknown provider for model`。
- **执行器** — OpenAI 兼容 chat completions，流式（真 SSE 走 `host.stream.emit`）与非流式；内置 `tool_choice` 归一与 Claude Code 模板清洗。
- **出站请求体加固** — ① 上游内容风控命中 `DeepSeek Harness` 字面量即回 400 / code 11128，插件在出站前改写为可见连字符形式（零宽字符会被上游归一化剥离，无效）；匹配前后紧邻 `/` 或 `\\` 时跳过以保护真实路径。② 上游拒收 `role: developer`，所有执行路径在公共入口把 `messages[].role` 的 `developer` 归一化为 `system`，使 codex（`wire_api="responses"`）可用。
- **上下文预算** — **默认关闭**（`context_char_budget` 缺省为 0，messages 全量透传）；填正数才启用头尾裁剪，头部保留 2 条并 clamp 到首个工具调用之前，杜绝切出「声明 N 个调用、只有 1 个结果」的残缺配对；退化分支仍保留 system 与首轮需求。推荐启用值 290000 字符（约 512KB 请求体）。
- **账号故障处置** — 一次上游失败同时写内存阶梯冷却（60s 起、每档 +60s、上限 10 分钟）与盘上 `disabled: true`；后台每 10 分钟串行探活，**只回放当初失败的那一个模型**，探通才写回 `disabled: false`，没有记录失败模型则跳过该账号。写盘后轮询 `host.auth.list` 确认宿主内存已吸收，避免「写了就算禁了」。
- **统一调度内核** — 三类硬排除（`test_failed` 标签、故障禁用、低额）后，存活候选按**高积分优先**排序并平摊负载；全灭时 `Handled: false` defer 交还宿主跨 Provider 容灾；`session_auth` 支持会话粘性绑定。
- **积分充裕度分档（1.1.0）** — `scheduler_mode=session` 时，新会话不再只按「是否已有绑定」分配，而是先锁定可用账号中的最高积分档位（充裕 / 中等 / 偏低 / 未测，阈值 `credit_abundance_high`=70、`credit_abundance_medium`=30 可配），档内按未绑定会话数平摊，该档满载再依次降档；粘性命中路径不变。
- **模型冷却不牵连同账号其它模型（1.1.0）** — 模型维度的冷却判定只认该模型自身记录，某个模型命中 11128 后，同账号的其它模型仍可正常路由。
- **积分生命周期** — 账号耗尽自动禁用、额度回血自动恢复（CN 与 Global 一致，只写盘禁用并保留凭据，不自动删除）；执行器硬积分错误即时触发 reconcile。三档分级：低于硬禁用线 `low_credit_disable_below`（默认 20 点）写盘停用；介于禁用线与保活线 `min_routable_credits`（默认 50 点）之间的打「保活」标，仍可路由但排在正常号之后；两个阈值均可在配置文件修改（显式 `0` 关闭对应机制）。
- **每日签到** — 每 4 小时（00/04/08/12/16/20）定时自动签到，面板可手动批量签；per-account 互斥锁防止并发冲突。Token 保活使用独立时刻表。
- **计数持久化** — 内存为主 + 跟随定时任务落盘 auth 文件顶层 `success_count` / `failed_count`，容器重启不归零。
- **控制面板** — `/v0/resource/plugins/workbuddy-provider/panel`（菜单名「WorkBuddy」）：积分进度条、CN/Global 筛选、账号删除（二次确认 + 归属校验）、故障禁用与冷却倒计时、**token 授权到期时间**（1.1.1）、选模型测试弹窗。
- **用量 Feed** — 每条请求的 token 消耗以 NDJSON 追加写入共享 feed，供用量插件消费。

---

### traework-provider — TRAE SOLO Provider

基于对字节跳动 TRAE SOLO CN 桌面客户端的逆向封装与工程加固，对外提供 OpenAI 与 Anthropic 兼容的反向代理（`llm_utils_chat` 通道，含 `tc-header` 解密）：

- **面板浏览器授权免 IDE 登录** — PKCE S256 + 16 位设备指纹复刻 SOLO 客户端，无需安装桌面 IDE 即可在面板中一键拉起浏览器授权并完成 OAuth 导入。
- **IDE 凭据解析导入** — 支持解析读取本地 IDE `storage.json`（`iCubeAuthInfo://cube.cloudide` 键）快速同步已有账号（整个文件或单个凭据值均可）；`tc-header` 加密头在本插件内解密还原。
- **每日签到与防风控** — 每 4 小时（00/04/08/12/16/20）定时 + 面板手动批量签到；采用 SHA-256 确定性派生首位 1~3、末位 1~9 的 16 位纯数字设备号，遇到 9074（「当前参与用户太多」）自动轮换重试，杜绝风控拦截。
- **账号故障处置** — 失败双写（内存阶梯冷却 + 盘上 `disabled: true`）；每 10 分钟串行探活，只回放失败模型，探通才解禁；已删除旧冷却探活通道，恢复路径唯一。401/403/404/405/429 走换号重试预算与 1 / 3 / 10 分钟阶梯冷却，异常账号隔离。
- **模型缓存兜底** — 动态发现失败时回退该账号最近一次成功的模型列表（stale-while-error），`model.static` 路径同样保留上次成功值，避免宿主因空列表注销模型目录。
- **长推理流式稳定性** — 宿主流桥 open/read 超时竞速降级直连（30s/90s）；伪完成检测（content + reasoning 双轴健康度）；上游断流兜底收尾（`finish_reason=length`）。
- **实时流与闲置断开** — 实施 `liveBody: resp.Body` 实时直推，遇上游 `event: done` 立即返回哨兵退出大循环并主动切断连接，彻底根除 HTTP Keep-Alive 闲置挂起数十秒的问题。
- **developer 角色归一化（1.0.5）** — 新增 `role_normalize.go`，在流式 / 非流式两条出站路径构造请求体前把 `developer` 归一为 `system`，消除 Codex 客户端的 HTTP 200 空响应重试风暴。
- **探活提速与模型治理** — `/test-active` 改为流式首包即停 + Keep-Alive TLS 预热，消除思考模型整段思维链等待；支持 `oauth-excluded-models` 模型过滤与会话粘性路由。
- **上下文预算** — **默认关闭**（`context_char_budget` 缺省为 0，messages 全量透传）；填正数才启用头尾裁剪，头部保留 2 条并 clamp 到首个工具调用之前；退化分支保留 system 与首轮需求。推荐启用值 290000 字符（约 512KB 请求体）。
- **真实 Token 用量** — 深入解析上游 `event:token_usage`，将真实 token、首字延迟（TTFT）与会话 Key 写入共享 feed。
- **控制面板** — `/v0/resource/plugins/traework-provider/panel`（菜单名「TraeWork」）：积分与签到状态、启用/停用、故障禁用徽章与失败筛选口径、**token 授权到期时间**（1.0.6）。

---

### opencode-provider — OpenCode Go / Go Plus Provider

把 OpenCode Go / Go Plus（`opencode.ai`）接入为 CPA Provider，移植自 [esauvisky/CLIProxyAPI-OpenCode-Go-Plugin](https://github.com/esauvisky/CLIProxyAPI-OpenCode-Go-Plugin)（MIT），并补齐本仓库统一的管理面板与工程加固：

- **OAuth 设备码登录** — 多账号登录 + 自动 Token 刷新；凭据文件名前缀使用独立常量 `opencode-provider-`，不复用第三方插件的 `opencode-go-`，避免两个插件为同一账号算出同名文件而互相覆盖。
- **44 模型目录** — 内建 44 条模型表与实时发现结果合并，10 分钟级刷新（`catalogRefreshInterval`，`model.for_auth` 每次加载凭据都会触发，因此用节流避免反复打上游）；支持按账号收窄已启用模型（`/models?auth_index=` 只返回该账号实际可用的模型）。
- **四协议原生路由** — 按模型粒度选择上游线路：OpenAI Chat Completions、OpenAI Responses、Anthropic Messages、Gemini，不做协议二次翻译。
- **三窗口滚动配额遥测** — 解析上游 `usage.opencode` 的 `allowance`，按模型分组展示 5 小时 / 7 天 / 30 天三个滚动窗口（各占模型上限的 20% / 50% / 100%）。**上限是「每模型」的，不能相加**，控制台与面板均按模型逐行展示。
- **配额守卫自动停用与恢复（1.0.15）** — 任一滚动窗口 `used_pct >= 100` 即写盘 `disabled: true`，释放后自动恢复；**官方表计优先**（`/v1/usage` 有 meter 时完全按官方百分比判定，不与本地估算混用），多窗口同时打满时取释放最晚的一根；恢复只认自己写下的 `opencode-quota-guard:` 前缀，运维手工停用的账号不会被误恢复。
- **用量关联双拼写** — 执行器拿到的是凭据文件名（`opencode-provider-<uid>.json`），管理视图按下发的 `auth_index` 查询；`usageKeysForAuth` 用 30 秒 TTL 的 `host.auth.list` 缓存把两套拼写展开为别名集，任一侧查询都能命中。计数落盘到 `plugins/.opencode-provider-usage.json`（可用 `OPENCODE_PROVIDER_STATE_FILE` 覆盖），热重载不清零。
- **管理面板** — `/v0/resource/plugins/opencode-provider/panel`（菜单名「OpenCode」）：账号与配额摘要、三窗口配额明细、目录强制刷新、单账号档位覆盖（`go` / `go-plus`）、真实推理测试（走与客户端完全相同的执行器链路，会计入真实用量）。

---

### minimax-provider — MiniMax Provider

MiniMax 的 CPA 原生 Go 插件：把 **M Plan 订阅密钥**、**按量付费 API Key** 与**登录授权账号**放进同一个账号池，统一对外提供模型，并提供与仓库内其它插件同风格的账号管理面板。移植自 [dillonzq/cpa-minimax](https://github.com/dillonzq/cpa-minimax)（MIT）。

- **插件 ID 与模型前缀** — 插件 ID 为 `minimax-provider`，provider 与模型前缀保持 `minimax` 不变（例如 `minimax/MiniMax-M3`），调用方式不受迁移影响。
- **四类协议双向转换（含流式）** — Chat Completions / Messages / Responses / Google GenerateContent 之间互转，并支持 Claude / Google / Responses 请求的 token 计数。
- **两类密钥同池** — 订阅（`type: subscription`，别名 `plan` / `m-plan` / `token-plan` / `coding-plan`）与按量（`type: api`，别名 `pay-as-you-go` / `payg`）可混配；缺省按 `sk-cp-` 前缀猜测类型。国际区（`global`）与国内区（`cn`）密钥同池，支持全局与单密钥级别的 `base-url` 覆盖。
- **模型目录** — 内建 `MiniMax-M3.1-Flash` / `MiniMax-M3` 始终可路由；`catalog.discover`（默认开启）额外拉取上游 `/v1/models`，`catalog.refresh-interval` 默认 15m，发现失败时按 `stale-while-unavailable` 保留上一份目录。
- **订阅优先调度** — 按 CPA priority 排队（订阅默认高于按量），错误驱动冷却，并提供原生配额上报（`quota.usage-count` 选 `remaining` / `used`，端点顺序可配）。
- **登录授权账号** — 面板可发起设备码登录（`/login/start` + `/login/poll`）、导入 / 导出凭据、按区域签到；**授权账号无法做推理测试**——授权令牌请求推理端点恒返回 401（1004），只有额度与签到接口接受它，插件对此如实标注 `inference=false` 而非返回空列表。
- **凭据自清理** — 配置中移除某个密钥后，插件只删除自己创建的凭据（`type=minimax` 且 `id=minimax-key-<sha256>`），人工记录、异源文件与符号链接一律不动；删除前先写 `disabled: true` 并等待宿主文件监视器确认，再删除。
- **账号面板** — `/v0/resource/plugins/minimax-provider/panel`（菜单名「MiniMax」）：区域与套餐、滚动 / 每周额度窗口、单账号探活、额度刷新、优先级调整、删除插件自建账号、签到、导入导出。
- **后台自动任务** — 每 8 小时一轮自动续期与签到；401 / 403 时先续期一次再重发原请求（签到、会员信息、额度查询三条路径均覆盖）。

---

### lobster-provider — 有道龙虾 LobsterAI Provider

网易有道 **LobsterAI（有道龙虾）** 的 CPA 原生插件：浏览器 OAuth 登录、令牌自动刷新、积分感知调度、每日签到、OpenAI 兼容推理（SSE 流式），以及一个与 `workbuddy-provider` 同款的管理面板。协议来源：[xinxinshuhao-create/lobsterai2api](https://github.com/xinxinshuhao-create/lobsterai2api)（MIT）、[FHKKMD637/lobsterai-cliproxy](https://github.com/FHKKMD637/lobsterai-cliproxy)（MIT）。

- **插件 ID 与凭据** — 插件 ID `lobster-provider`，认证文件 `lobster-<uid>.json`，上游 `https://lobsterai-server.youdao.com`。
- **浏览器 OAuth 登录** — 本机回环监听自动收码；远程部署可粘贴回调 URL（零网络配置）；也可用 `callback_port` / `callback_bind_host` 固定回调端口（单飞，新登录接管旧会话）。凭据正文支持导入已有 `lobsterai-<uid>.json`（嵌套与扁平两种格式）。
- **动态模型目录** — `GET /api/models/available` 实时发现，失败回退静态表；支持 `alias_models` / `alias_prefix`（默认前缀 `lobster-`）与 `exclude_models` 过滤；`model_refresh_minutes` 默认 60，`0` 表示只用静态表。
- **执行器** — 转发 `/api/proxy/v1/chat/completions`，流式 / 非流式；上游拒绝非流式请求，因此 `force_stream` 默认保持开启。
- **积分配额** — `GET /api/user/profile-summary` 提供剩余积分；`quota_refresh_minutes`（默认 30）只是管理端点的读取缓存有效期，不再驱动上游请求。
- **后台积分备注刷新** — `note_refresh_minutes` 默认 180，每轮先读凭据里已保存的备注：余额与上一轮一致时**不发任何请求、也不重写凭据文件**；余额变化、备注被清空或读取失败才真正回源。账号间按 `note_refresh_jitter_percent`（默认 20）错峰，单账号失败按 `note_refresh_retry_minutes`（默认 30）退避并逐次翻倍。
- **每日签到** — 自动领取（可关，`checkin_auto` 默认 true），手动补签；`checkin_interval_minutes` 默认 480，是「当日未签到时的重试间隔」，不是调度周期；每账号每天最多签一次。
- **上游风控停用** — 上游判定账号被滥用时返回固定文案（含恢复时刻与「永久停用」警告）。插件把它识别为账号级终止态：在该账号上不再发出任何带凭据请求（对话、模型目录、积分、签到全部跳过），请求直接返回 `credential_suspended`（403）并提示等待恢复时间，**不换号重试**——换号正是上游升级处罚的触发条件。停放写入状态文件，重启 / 热重载后继续生效。
- **积分耗尽挂起** — 上游返回 `40201`（免费额度已用完）时转成携带 402 的 `credential_quota` 错误信封，宿主据此停放该凭据 30 分钟；流式请求无法回传状态码，插件内部另做 30 分钟本地挂起，期间直接返回 402 不打上游；面板签到补回额度后立即解除。
- **出站 User-Agent** — **默认不发送**。早期版本拼过一个缺 `Electron/<version>` 的 UA，这种形态在真实环境不存在，反而成了自造识别特征；需要复刻官方值时用 `user_agent` 整串覆盖。
- **多账号不由插件池化** — 每份 CPA 凭据就是一路账号，由宿主调度器轮转与冷却。
- **控制面板** — `/v0/resource/plugins/lobster-provider/panel`（菜单名「Lobster」）：账号数 / 总积分 / 异常数汇总、账号卡（昵称、剩余积分、积分批次与到期日、签到状态、额度冷却、**令牌到期**）、刷新积分、签到、查看可用模型、行内「测试」与「全部测试」、删除账号、导出凭证（单 JSON / ZIP）、自动签到开关。
- **实例闸门** — 宿主热重载只把旧 `.so` 记入 retired 列表、不调用 `plugin_shutdown`，旧实例的常驻循环会继续跑。两个循环每轮都检查 `$TMPDIR/cpa-lobster-provider-instance` 所有权标记：被更新实例取代即退出，标记所有者进程已退出时判定为孤儿并接管，避免短命进程留下的标记永久压死循环。

---

### workbuddy-token-usage — 用量统计 Dashboard

记录、统计并可视化各 Provider 插件的真实 Token 消耗：

```text
workbuddy-provider / traework-provider        workbuddy-token-usage 插件
┌───────────────────────────────────────────────┐   NDJSON   ┌─────────────────────────────────────┐
│ 每次推理请求完成                               │ append ▶  │ 轮询读取（默认 5s，增量同步）         │
│ publishUsage 汇聚点 ──────────────────────────┼──────────▶│ 导入自身专用数据库                   │
│ 异步追加单行记录至共享 feed 文件                │  O_APPEND │ Web Dashboard（"Token 用量"）看板      │
└───────────────────────────────────────────────┘           └─────────────────────────────────────┘
```

- **无锁共享 Feed 通道** — 基于 `<CLIProxyAPI root>/data/token-usage-feed.ndjson` 文件追加写入，彻底规避 bbolt 跨进程排它锁冲突；生产端超过 128MB 自动安全截断，消费端按偏移量识别截断并续读。当前写入方为 **workbuddy-provider** 与 **traework-provider**（feed 行的 `provider` 字段区分来源）。
- **请求明细表** — 完整展示请求时间、使用模型、调用来源、会话 Key、首字延迟（TTFT）、Tokens 明细与缓存命中，并按模型 / 服务商 / 账号等维度汇总结算请求量与 token 占比。
- **CSV 导出** — 明细页支持导出 CSV（请求维度多语言表头）；该导出入口属于 full-mode 看板变体，公开构建已剥离。
- **轻量化架构** — 移除冗余前端图表、Canvas 导出与趋势聚合计算接口；移除高频定时轮询，默认展示最近 1 小时明细（`last_1_hour`）并提供手动刷新，节省宿主算力与网络负载。
- **可靠性** — 宿主配置重载期间不丢用量记录；feed 导入协程在存储关闭后退出，不泄漏。
- **面板** — `/v0/resource/plugins/token-usage-tracker/usage`，菜单名「Token 用量」。

---

## 核心架构与工程规范

以下规范适用于上述六个插件；个别条目的适用插件已就地标注。

### 1. 统一调度与账号健康隔离

1. **硬排除不可用账号**：带 `test_failed` 标签、处于故障禁用（盘上 `disabled: true`）、或剩余积分低于 `low_credit_disable_below` 硬禁用线的账号，调度器无条件硬排除，绝不分配流量；低于保活线 `min_routable_credits` 的账号打「保活」标，正常档存在时整体让位。
2. **存活账号按积分排序**：workbuddy / traework 按剩余积分降序取号（未测 -1 排最后），并在同一健康阶梯内平摊负载；session 模式再叠加积分充裕度分档，高分号优先承接新会话。opencode 按账号已启用模型与三窗口配额余量筛选；minimax 按 CPA priority 排队（订阅优先）；lobster 不在插件内池化，由宿主调度器轮转。
3. **全灭 Defer 跨 Provider 容灾**：当该 Provider 下所有账号均被排除时，执行全灭 defer（`Handled: false`），将请求交还 CPA 宿主调度其他 Provider，严禁死锁在故障 Provider 上。
4. **会话粘性绑定**：开启 `session` 模式时，同一会话的后续请求绑定到同一账号；换号重试前主动解绑失效会话。

### 2. 账号故障处置与探活自愈

- **失败双写（workbuddy / traework）**：一次上游失败同时写内存阶梯冷却（60s 起、线性递增、上限 10 分钟）与盘上 `disabled: true`；冷却只负责写盘生效前的毫秒窗口与写盘失败兜底。
- **只探失败模型**：每个账号的每个模型额度彼此独立，在别的模型上探通不能证明失败模型已恢复。workbuddy / traework 后台每 10 分钟串行探活，只回放当初失败的那一个模型；没有记录失败模型则跳过，保持禁用比盲目放回安全。模型维度的冷却判定只认该模型自身记录，不牵连同账号其它模型。
- **刷新路径保留禁用态**：宿主挑刷新候选不看 `Disabled`，插件若在回传里固定 `disabled: false`，禁用中的号会被一次后台刷新静默解封、完全绕开探活，因此 token 刷新与保活路径必须原样带回 `disabled` 与本机制标记。
- **配额遥测不代替健康判定（opencode）**：三窗口配额按模型分组统计并落盘，账号可用性仍以真实请求结果与凭据有效性为准，避免把「额度未统计」误判为「账号不可用」。
- **额度窗口自动停用（opencode）**：配额守卫的停用与恢复只认自己写下的原因标记，人工停用的账号不归守卫管，避免恢复逻辑越权解封。
- **终止态不可换号重试（lobster）**：上游风控停用与积分耗尽是账号级终止态，必须阻断换号路径；换号重试正是上游升级处罚的触发条件。
- **订阅优先 + 续期重试（minimax）**：订阅账号优先排队，401 / 403 先续期一次再重发，续期按凭据收敛为一次请求。

### 3. 流式终止与测试探活提速规范

- **SSE 扫描即刻退出**：流式扫描器遇到 `[DONE]` 或 `event: done` 时必须立即 `break` 退出并主动关闭连接，严禁死等 Keep-Alive 闲置连接导致客户端无限转圈。
- **`liveBody` 实时直推**：流式转发必须直连 `resp.Body` 实时推流，严禁全量预缓冲。
- **探活流式首包即停**：面板「测试」按钮与后台活跃探活请求采用 `stream: true, max_tokens: 1`，收到首个有效数据帧即判定成功并异步关闭流，消除思考模型生成整段思维链带来的数秒等待。

### 4. 上游请求体加固（workbuddy / traework）

- **内容风控词中和**：上游对 `chat/messages` 做子串匹配，命中 `DeepSeek Harness` 即 400 / 11128（请求体超过约 1KB 才稳定触发，短 prompt 会放过，最易误判为抖动）。零宽字符方案已被证伪，只有**可见连字符**形式能通过；实现位于 `keyword_neutralize.go`，命中真实路径（前后紧邻 `/` 或 `\\`）时跳过。
- **`developer` 角色归一化**：上游拒收 `role: developer` 本身，与内容无关；codex（`wire_api="responses"`）系统提示走该角色，故在生产必然失败。`role_normalize.go` 在所有执行路径公共入口把 `messages[].role` 归一化为 `system`（`EqualFold` 比较），`developer` 仍保留在指纹扫描角色集合中。

### 5. 生产配置与热重载红线

- **插件安装/更新热重载**：生产环境下插件的新增与更新一律调用管理 API `POST /v0/management/plugin-store/<id>/install?version=<ver>`（该路由只收 POST），CPA 自动写入配置并热重载生效（`restart_required: false`）。判生效以接口自报版本与 `hot reloaded active_version` 日志为准，不以 install 返回 200 为准。**批量并发 install 会让宿主的异步 config reload 被折叠**——只有第一轮真正执行，其余插件的新 `.so` 已落盘但运行时仍是旧版，日志里 `hot reloaded` 一条都没有；此时**再 install 任意一个已安装插件**即可触发完整一轮 reload，多个插件会在同一秒一起 `hot reloaded`。**非必要绝不重启生产 CPA 容器**，避免引发数十秒冷启动与流量中断。
- **`plugins.store` 固化清单优先于远端 registry**：宿主首次 install 时会把解析到的 `version` 与 `artifacts` 写回 `config.yaml` 的 `plugins.store` 段，之后的 install **先认这份本地清单**，远端 registry 更新不再被采用。升级报 `version not found` 时先分清是「本地 store 块过期」还是「远端 CDN 缓存未刷新」，前者需手工替换 store 段（连同全部 artifacts 的 url / sha256 / size），后者等待后重试即可。store 段是启动期加载的，同步它必须重启容器——**重启容器不在默认授权范围内**，须取得用户当轮明确确认后才执行。
- **数据库配置表只读不写**：生产 CPA 的配置表 `cli_proxy_api.config_store`（单条 `id='config'`）由管理系统自动维护为多行 YAML；严禁手工读取后进行 JSON 二次序列化写回（二次转义会导致真实换行塌缩为单行，导致 YAML 解析为空配置、端口漂移与 502 故障）。

---

## 仓库结构

```text
cpa-workbuddy-plugin/
├── workbuddy/                  # 腾讯 CodeBuddy Provider（国内版与 Global 版）
├── traework/                   # TRAE SOLO Provider（浏览器授权 / 签到防风控 / 流式加固）
├── opencode/                   # OpenCode Go / Go Plus Provider（四协议路由 / 配额遥测 / 配额守卫）
├── minimax/                    # MiniMax Provider（订阅与按量同池 / 设备码登录 / 配额上报）
├── lobster/                    # 有道龙虾 LobsterAI Provider（浏览器 OAuth / 积分生命周期 / 风控停用）
├── token-usage-tracker/        # 统一 Token 用量看板（共享 NDJSON / 明细表 / 维度分析）
├── registry.json               # 插件商店自定义源元数据（schema v2，direct install，包含 sha256 与 size）
├── release-assets/             # 本地资产缓存（.gitignore 忽略；二进制托管在 GitHub Release）
├── assets/                     # 共享资源（官方高清图标 icons/ 等）
├── scripts/                    # 运维与发布脚本
│   ├── cgo-shim-build.py       # 本地跨平台 cgo 验证 shim（Windows 无 C 工具链专用验证工具）
│   ├── download-release-assets.py # 从 GitHub Release 下载资产到本地缓存并校验
│   ├── publish-assets.py       # 扫描 release-assets 并回填 registry.json（URL 指向 Release）
│   └── validate-registry.py    # registry.json 格式与 SHA-256 完整性自检
├── doc/                        # 研发文档库
│   ├── 2-需求/                 # 历史需求与功能迭代文档
│   ├── 3-实施/                 # 实施总览与实施计划文档
│   ├── 4-bugs/                 # 生产故障与缺陷根因诊断文档
│   ├── 5-tests/                # 自动化测试与验证记录
│   └── 6-review/               # 代码风格与回归审查文档
└── .github/workflows/          # GitHub Actions 自动化 CI/CD 构建与 Release 流水线
```

---

## 多平台 Release 规范

每个插件发布时均通过 GitHub Actions 构建动态链接库发布包，并附带权威的 `checksums.txt`：

```text
<id>_<version>_linux_amd64.zip      # 包含 <id>.so
<id>_<version>_linux_arm64.zip      # 包含 <id>.so
<id>_<version>_darwin_amd64.zip     # 包含 <id>.dylib
<id>_<version>_darwin_arm64.zip     # 包含 <id>.dylib
<id>_<version>_windows_amd64.zip    # 包含 <id>.dll
<id>_<version>_windows_arm64.zip    # 包含 <id>.dll
checksums.txt                       # 各平台产物的 SHA-256 校验清单
```

CI 矩阵的目标平台为上述 6 个，但**实际发布的平台数按插件而定**：发布走 `allow_partial`，缺失平台的 runner 会长期被 cancel，被取消的平台直接不出现在 Release 与 `registry.json` 中。当前六个插件的实际产物如下（以 `registry.json` 为准，不要手补不存在的平台）：

| 插件 | 实际平台数 | 缺失平台 |
|---|:---:|---|
| `workbuddy-provider` / `traework-provider` / `workbuddy-token-usage` / `lobster-provider` | 5 | `darwin/arm64` |
| `opencode-provider` | 4 | `darwin/arm64`、`windows/arm64` |
| `minimax-provider` | 4 | `darwin/amd64`、`darwin/arm64` |

**CI/CD 构建与发布触发模式：**

| 触发条件 | 执行动作 |
|---|---|
| `push` / `pull_request` | 触发全量矩阵编译、单元测试（`go test`）、静态检查（`go vet`）与 `validate-registry.py` 校验（仅验证不发 Release）。 |
| 插件专属 tag | 形式为 `<插件 tag 前缀>-v<version>`。tag 推送会触发该插件的构建与测试，但**只有登记在 Release job tag 白名单里的插件才会真正创建 GitHub Release**；`workbuddy-token-usage` 的前缀是 `workbuddy-token-usage`（无 `-provider` 段），而 `opencode-provider` 目前不在该白名单内，其 Release 需由下面的 `workflow_dispatch` 触发。**新增插件时必须同步登记 `on.push.tags` 与 Release job 白名单**，否则 tag 不会被派发、或只构建不发 Release。 |
| `workflow_dispatch` | 手动在 Actions 界面输入 `plugin=<id>` 与 `version=<ver>`（并传 `allow_partial=true`，darwin/arm64 runner 常缺失），编译并自动创建该插件的独立 GitHub Release。 |

---

## 安装与配置

### 方式一：CPA 插件商店一键安装（推荐）

在 CPA Manager Plus 或 CPA 管理后台的「插件商店」中添加自定义源：

```text
https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/registry.json
```

随后在商店列表中按插件 ID 搜索并一键安装（完整清单与版本以 [registry.json](registry.json) 为准）。

> 提示：服务器生产环境可通过管理 API 热重载安装指定版本：
> ```bash
> curl -X POST "http://localhost:8317/v0/management/plugin-store/<plugin-id>/install?version=<version>" \
>      -H "Authorization: Bearer <your-secret-key>"
> ```

### 方式二：手动部署

从 [Releases](https://github.com/luode0320/cpa-workbuddy-plugin/releases) 下载对应平台的 ZIP 压缩包并解压，将编译产物拷贝到 CPA 宿主的 `plugins/` 目录：

```bash
# 以 traework-provider 为例（Linux amd64）
unzip traework-provider_1.0.6_linux_amd64.zip
cp traework-provider.so /path/to/cliproxyapi/plugins/
```

### `config.yaml` 配置示例

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    opencode-provider:
      enabled: true
      priority: 10
      session_id: "cpa-main"        # 缺省 x-opencode-session
      plan: "go"                    # go | go-plus，档位无法探测时使用
    workbuddy-provider:
      enabled: true
      scheduler_mode: "session"     # session | credits | off
      retry_on_4xx: 3
    traework-provider:
      enabled: true
      scheduler_mode: "session"
      retry_on_4xx: 3
    minimax-provider:
      enabled: true
      region: global               # global（api.minimax.io）| cn（api.minimax.cn）
      api-keys:
        - value: "${MINIMAX_API_KEY}"
          type: subscription       # subscription（M Plan）| api（按量）；缺省按 sk-cp- 前缀猜测
    lobster-provider:
      enabled: true
      force_stream: true           # 上游拒绝非流式，默认保持开启
      checkin_auto: true
      callback_port: 0             # 0 = 随机端口；远程部署建议固定并发布同名端口
    workbuddy-token-usage:
      enabled: true
```

---

## 本地开发与测试

由于各插件依赖 CGO 导出 C ABI 供 CPA 动态加载，在 Windows 或缺乏 C 工具链的环境中直接执行 `go test` 会由于忽略 `import "C"` 文件而报错。

仓库内置了跨平台测试 Shim 工具（六个插件均已验证 build / vet / test 全绿）：

```bash
# 验证指定插件的编译、vet 与单元测试
python scripts/cgo-shim-build.py traework
python scripts/cgo-shim-build.py opencode
python scripts/cgo-shim-build.py workbuddy
python scripts/cgo-shim-build.py minimax
python scripts/cgo-shim-build.py lobster
python scripts/cgo-shim-build.py token-usage-tracker

# 校验 registry.json 格式与哈希合法性
python scripts/validate-registry.py registry.json
```

---

## 核心文档导航

| 文档路径 | 说明 |
|---|---|
| [workbuddy/README.md](workbuddy/README.md) | CodeBuddy Provider 能力说明（[中文版](workbuddy/README_CN.md)） |
| [workbuddy/CHANGELOG.md](workbuddy/CHANGELOG.md) | CodeBuddy Provider 版本变更与生产故障根因记录 |
| [traework/CHANGELOG.md](traework/CHANGELOG.md) | TRAE SOLO Provider 版本变更与流式/模型目录修复记录 |
| [opencode/README.md](opencode/README.md) | OpenCode Provider 移植说明、SDK schema 版本锁定与注册契约踩坑 |
| [opencode/CHANGELOG.md](opencode/CHANGELOG.md) | OpenCode Provider 版本变更（含配额守卫） |
| [minimax/README.md](minimax/README.md) | MiniMax Provider 能力、配置与面板说明 |
| [minimax/docs/configuration.md](minimax/docs/configuration.md) | MiniMax 完整配置参考与别名表 |
| [minimax/CHANGELOG.md](minimax/CHANGELOG.md) | MiniMax Provider 版本变更与生产验收记录 |
| [lobster/README.md](lobster/README.md) | LobsterAI Provider 登录方式、配置项、状态文件与升级排障 |
| [lobster/CHANGELOG.md](lobster/CHANGELOG.md) | LobsterAI Provider 版本变更记录 |
| [token-usage-tracker/README.md](token-usage-tracker/README.md) | 用量看板数据链路与配置说明 |
| [doc/3-实施/](doc/3-实施/) | 各插件核心功能与历史重构实施总览报告 |
| [doc/4-bugs/](doc/4-bugs/) | 生产环境疑难故障诊断（同名模型冲突治理、配置存储转义损坏恢复等） |
| [doc/5-tests/](doc/5-tests/) | 测试设计、验证脚本与自动化执行报告 |
| [doc/6-review/](doc/6-review/) | 提交前 6-review 风格与结构审查记录 |

## 改动日志

2026-12-12 15:48:23 docs: [说明文档] 介绍范围收敛为六个插件
2026-12-12 21:45:00 ci: [构建流程] opencode-provider 标签可触发 Release
2026-12-12 22:05:00 chore: [项目记忆] 记录 build.yml 标签触发链修复收口
2026-12-12 22:20:00 docs: [项目记忆] 修正 glm-provider 登记缺口的错误表述
2026-12-12 22:40:00 ci: [构建流程] 补齐 glm 与 free-provider 的发布登记
2026-12-15 03:30:00 docs: [诊断文档] 修正四处口径表述并补齐第四轮校正记录
2026-12-15 03:36:40 docs: [诊断文档] 消除压缩点与回合数单位混淆并收敛熔断断言
2026-12-15 04:06:42 docs: [诊断文档] 统一压缩口径并修正跨快照矛盾
2026-12-15 04:14:20 docs: [诊断文档] 收窄口径表述并消歧候选窗口表
2026-12-15 04:27:37 docs: [诊断文档] 补齐 Goal 熔断器端到端活体验证
2026-12-15 04:58:12 docs: [诊断文档] 修正熔断结论口径并修复章节编号错位
2026-12-16 16:52:00 docs: [诊断文档] 落盘 doubao 会话锚点与降职观测四阶段重构方案
2026-12-16 17:05:00 docs: [诊断文档] 修正方案中会话键复用表述与 P0 运行时口径
2026-12-17 00:50:00 docs: [实施计划] 落盘 doubao 会话锚点与降职观测重构实施总览
2026-12-17 01:01:15 docs: [实施计划] 修正实施总览禁用字面量并补风格回归结论常量
2026-12-17 01:22:00 docs: [实施计划] 统一实施总览测试层级口径并对齐文件交叉引用
2026-12-17 01:28:00 docs: [项目记忆] 对齐交接档案标题格式
2026-12-17 01:29:30 docs: [实施计划] 更正实施总览基线提交表述并刷新更新时间
2026-12-17 01:52:00 fix(workbuddy-ai): [角色归一化] 1.0.2 出站前 developer 归一化为 system，修复 11128 全量失败
2026-12-17 02:39:07 chore(registry): publish workbuddy-ai-provider 1.0.2 (developer 角色归一化修复 11128)
2026-12-17 02:44:55 docs: [诊断文档] 回写 workbuddy-ai 1.0.2 生产验证证据与 darwin 平台缺口说明
2026-12-17 02:48:00 chore(registry): 补回 workbuddy-ai-provider 1.0.2 darwin_amd64 平台资产
2026-12-17 02:50:00 docs: [诊断文档] 更新 workbuddy-ai 1.0.2 平台覆盖说明为 5 平台最终态
2026-12-17 14:40:00 feat: [会话锚点与降职观测] 新增会话锚点、上游会话增量续接与降职观测，目录改按账号分桶
2026-12-17 14:52:00 docs: [实施计划] 对齐实施总览测试资产落点与全量测试耗时口径
2026-12-17 15:15:00 docs: [收口补齐] 补写测试证据文档并修正改动文件数与格式检查口径
2026-12-17 15:25:00 docs: [测试记录] 精确化全量用例计数与构建证据来源
