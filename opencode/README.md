# opencode-provider

CLIProxyAPI 动态插件，把 **OpenCode Go / Go Plus**（`opencode.ai`）接入为 cliproxy
provider。支持 OAuth 设备码登录、44 模型目录、四协议原生路由、滚动配额遥测，
并提供一个管理面板。

## 来源

移植自 [esauvisky/CLIProxyAPI-OpenCode-Go-Plugin](https://github.com/esauvisky/CLIProxyAPI-OpenCode-Go-Plugin)
（MIT）。相对上游的改动：

| 改动 | 原因 |
|---|---|
| 新增 `management.go` / `panel.go` / `panel.html` / `panel_accounts.go` | 上游无面板；本仓库其余插件均有管理面板 |
| `enabledModelsForAuth` 在无分片时回退到完整目录 | 上游直接返回 error，导致 `quota.fetch` 400、配额面板空白 |
| auth 文件名前缀改为独立常量 `opencodeAuthPrefix`（`opencode-provider-`） | 禁止由 `providerID` 派生；也不能复用上游的 `opencode-go-`，否则两个插件为同一账号算出同一个文件名，后登录的会覆盖前一个插件的凭据 |
| 插件显示名改为 `opencode-provider` | 与第三方 `opencode-go-oauth`（显示名 `OpenCode Go`）同名时，宿主 OAuth 页会出现两个一模一样的「OpenCode Go」卡片，点谁都像进了对方。用 provider id 作显示名可彻底区分；侧边栏菜单单独叫 `OpenCode`（短名便于扫读）。OAuth 卡片与菜单由宿主两条不同渲染路径生成，**两处都要改**，只改一处仍会剩一个同名入口 |
| 面板按 WorkBuddy 的版式词汇重写 | 两个插件同属一个产品：共用同一套主题 token、`.summary` 概览卡、`.grid` 账号卡、`.badge` 药丸、`.modal` 弹窗与右上角滑入 toast。早期版本自成一套 `.tiles/.tabs/.card .head`，视觉上与 WorkBuddy 明显割裂 |
| 新增「测试模型」：按账号列模型并发一次真实推理 | 只看凭据能否解析不足以证明可用。测试走与客户端完全相同的执行器链路（`executeNonStream`），因此会计入真实用量；`/models?auth_index=` 只列该账号已启用的模型，避免测到未开通模型而误判为插件故障 |
| 拒绝 `type: opencode-go` 的凭据 | 那是第三方插件的凭据类型，接受它等于抢别人的账号归属 |
| `model.for_auth` 不再写入空分片 | 宿主收到空列表会注销该账号全部模型 |
| 面板自取管理密钥（`deobfuscate` + 三级回退） | `/v0/management/*` 全部要求 `Authorization: Bearer <management key>`；面板不带密钥时每个请求 401，界面渲染正常但账号列表恒为空 —— 这是「插件识别不到授权账号」的头号假象 |
| `host.auth.list` 按 `files` 键解码，并探测未知信封 | 宿主返回 `{"files":[...]}`，此前按 `auths` 解码：`encoding/json` 把缺失键当零值而不报错，于是解码"成功"、列表恒空，控制台明明有凭据而面板显示 0 个账号。未知键现在直接报错，不再静默 |
| 凭据正文走 `host.auth.get` 补取，`JSON` 用 `json.RawMessage` | `host.auth.list` 只返回元数据（无 `json` 字段），正文必须按 `auth_index` 单取；且正文是 JSON 对象，`[]byte` 只接受 base64 字符串会整段解码失败。补取失败时保留账号并记 warn，不让账号凭空消失 |
| 抽取 `thinking.go` / `quota_caps.go` / `catalog_fetch.go` | 单文件内聚，配额上限表变更成为单文件 diff |

### 为什么 id 是 `opencode-provider` 而不是 `opencode-go-provider`

插件 id 初版定为 `opencode-go-provider`，与生产宿主上已存在的同名第三方插件
（`xspeed1989/opencode-go-cliproxyapi`）撞号。宿主以 id 作为唯一键，加载时会把
对方的 `configs` / `store` 段喂给本插件，`plugin.reconfigure` 直接失败
（`api-keys: at least one key is required`），随后日志报
`returned invalid metadata or no capabilities`，整个注册被丢弃 —— 表现为
插件已安装、`restart_required:false`，但所有面板路由 404。

因此改用 `opencode-provider`。**不要改回**，也不要与宿主已有的 `opencode-go-*`
系列插件共用 id。

## 为什么 SDK 锁在 v7.3.20

插件编译时声明的 `pluginabi.SchemaVersion` 必须 ≤ 宿主支持的版本，否则
`plugin.register` 直接被拒：

```
plugin.register failed: plugin schema version 12 is not supported
plugin returned invalid metadata or no capabilities
```

各版本的 schema 号：

| SDK | SchemaVersion | 生产可用 |
|---|---|---|
| v7.2.30 | 1 | 是 |
| v7.2.129 | 3 | 是（本仓库多数插件） |
| **v7.3.20** | **6** | **是（本插件锁定）** |
| v8.1.17 | 12 | 否（宿主拒绝） |

v8.1.17 是 `go mod tidy` 会解析到的版本，看起来最新，但生产镜像构建于
2026-11-27，只接受到 6。**升级前必须先确认生产宿主的 schema 上限**，
否则表现为「安装成功、重启后注册失败、面板全 404」。

v7 与 v8 的 API 差异（已在本插件内适配）：

- `pluginapi.ConfigField` 无 `Default` 字段 → 默认值由 `defaultPluginConfig`
  兜底，并在 `Description` 里写明
- `sdktranslator.RequestEnvelope` 无 `Err` 字段、`TranslateRequestEnvelope`
  不返回 error → 翻译失败表现为 `Body` 为空，此时保留原始请求体继续转发

## 注册契约：能力字段的 JSON 名不可臆造

`plugin.register` 返回的 `capabilities` 由**宿主**反序列化，字段名必须与宿主
读取的键逐字符一致。本插件曾把管理能力写成：

```go
Management bool `json:"management"`   // 错：宿主忽略这个键
```

结果是插件 `registered=true`、作为模型提供方完全正常，但面板资源与全部
management 路由返回 404，`menus` 为空数组。宿主真正读取的键是：

```go
ManagementAPI bool `json:"management_api"`   // 对
```

`management_test.go` 里的 `TestRegistrationCapabilitiesWireTags` 断言序列化后
必须出现 `"management_api":true` 且不得出现裸 `"management":`，改错即测试失败。
同类风险字段还有 `quota_provider`、`executor_model_scope`——凡宿主消费的键，
都以生产插件列表接口（`GET /v0/management/plugins`）里的实际字段名为准。

## 构建

```bash
make            # 产出 build/opencode-provider-v<version>-debug.{so,dylib,dll}
make test       # go test ./...
```

本地无 C 工具链时用仓库统一入口验证：

```bash
python scripts/cgo-shim-build.py opencode
```

## 配置

```yaml
plugins:
  enabled: true
  configs:
    opencode-provider:
      enabled: true
      priority: 10
      session_id: "cpa-main"      # 缺省 x-opencode-session
      plan: "go"                  # go | go-plus，档位无法探测时使用
```

## 管理面板

| 路由 | 说明 |
|---|---|
| `GET  /v0/management/plugins/opencode-provider/accounts` | 账号 + 配额摘要 |
| `GET  /v0/management/plugins/opencode-provider/quota` | 三窗口配额明细 |
| `GET  /v0/management/plugins/opencode-provider/usage` | 按模型的 token / 金额汇总 |
| `GET  /v0/management/plugins/opencode-provider/models` | 模型目录；`?auth_index=` 只返回该账号已启用的模型（`auth_scoped` 标明是否真的收窄） |
| `GET  /v0/management/plugins/opencode-provider/status` | 配置与目录新鲜度 |
| `POST /v0/management/plugins/opencode-provider/refresh` | 强制刷新目录 |
| `POST /v0/management/plugins/opencode-provider/plan` | 覆盖单账号档位 |
| `POST /v0/management/plugins/opencode-provider/test-active` | 传 `{auth_index, model}` 走执行器发一次真实推理（计入用量，返回 `success/elapsed/message`）；不传 `model` 时退化为免费模型探活并刷新档位 |
| `POST /v0/management/plugins/opencode-provider/reset-usage` | 清零计数 |
| `GET  /v0/resource/plugins/opencode-provider/panel` | 面板页面 |

## 配额模型

上游每个响应携带 `usage.opencode`：

```json
{ "billing_source": "go", "list_cost": 0.5, "allowance": 0.25,
  "tokens": { "input": 10, "output": 20, "reasoning": 5, "cache_read": 3 } }
```

`allowance` 计入对应模型的月度上限。三个滚动窗口各占上限的 20% / 50% / 100%：

| 窗口 | 时长 | 占比 |
|---|---|---|
| 5h | 5 小时 | 20% |
| weekly | 7 天 | 50% |
| monthly | 30 天 | 100% |

上限表见 `quota_caps.go`，来源是 OpenCode 官方 Usage limits 文档。表中没有的模型
不产生配额分组；免费模型显示为无限。

**上限是「每模型」的，不能相加。** 把整张表求和当账号上限会得到 $1110 这种数字
（$10/月 套餐），任何进度条都贴近 0%，看起来像"额度没统计"。控制台与面板都按
模型分组展示，每条一行 5h / weekly / monthly。

**用量与账号的关联键有两套拼写。** 执行器拿到的 `AuthID` 是凭据**文件名**
（`opencode-provider-me@example.com.json`），而管理视图按下发的 `auth_index`
（`7ee9d09062d15b19`）查询。只按后者匹配会永不为 0 —— 事件确实在累加，面板却全是
0。`usageKeysForAuth` 用 30 秒 TTL 的 `host.auth.list` 缓存把两套拼写展开成别名集，
查询任一侧都能命中；缓存让请求路径不必做宿主往返。

用量计数落盘到 `/CLIProxyAPI/plugins/.opencode-provider-usage.json`（可用
`OPENCODE_PROVIDER_STATE_FILE` 覆盖），否则每次热重载都会把面板清零。不要写进
auth 目录：宿主会把那里的 `*.json` 当凭据扫出来。

## 许可

MIT，随本仓库。上游版权归 esauvisky。
