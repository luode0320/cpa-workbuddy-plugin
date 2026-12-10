# Lobster Provider

网易有道 **LobsterAI（有道龙虾）** 的 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 原生插件：
浏览器 OAuth 登录、令牌自动刷新、积分感知调度、每日签到、OpenAI 兼容推理（SSE 流式），以及一个与
`workbuddy-provider` 同款的管理面板。

- 插件 id：`lobster-provider`
- 认证文件：`lobster-<uid>.json`
- 上游：`https://lobsterai-server.youdao.com`
- 协议来源：[xinxinshuhao-create/lobsterai2api](https://github.com/xinxinshuhao-create/lobsterai2api)（MIT）、
  [FHKKMD637/lobsterai-cliproxy](https://github.com/FHKKMD637/lobsterai-cliproxy)（MIT）

## 能力

| 能力 | 说明 |
|---|---|
| `auth_provider` | 浏览器 OAuth 登录；本机回环监听自动收码，远程浏览器可粘贴回调 URL；token 自动刷新 |
| `model_provider` | `GET /api/models/available` 动态发现，失败回退静态表；支持别名与排除 |
| `executor` | 转发 `/api/proxy/v1/chat/completions`，流式/非流式；强制 `stream=true`（上游限制） |
| `quota_provider` | `GET /api/user/profile-summary` 提供剩余积分 |
| `management_api` | 账号列表、刷新、签到、模型查询、删除；侧边栏 `Lobster` 面板 |
| 每日签到 | 自动领取（+100/天，可关），手动补签；`40201` 归类为 `insufficient_credit` 冷却 |

多账号不再由插件内部池化：每份 CPA 凭据就是一路账号，由宿主调度器轮转与冷却。

## 安装

```bash
make                       # 本平台构建
make install CPA_DIR=/path/to/CLIProxyAPI
```

产物命名决定插件 id：`lobster-provider.so` / `.dylib` / `.dll`。在 `config.yaml` 启用：

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    lobster-provider:
      enabled: true
      priority: 120
      force_stream: true
```

重启宿主后日志应出现：

```
pluginhost: plugin loaded plugin_id=lobster-provider
pluginhost: plugin registered plugin_id=lobster-provider plugin_name=Lobster version=0.1.0
```

## 添加账号（OAuth）

**方式一：CPA 主面板** — 「AI 提供商 / 凭据」→ 添加 → 选择 `Lobster`，浏览器跳转有道登录页，
授权后回跳 `http://127.0.0.1:<port>/auth/callback`，插件在进程内换 token 并交给宿主落盘。

**方式二：远程浏览器粘贴回调 URL（远程服务器 / 容器部署首选，零网络配置）**

有道门户校验 `redirect_uri` 必须是回环地址，所以浏览器一定会跳向**你自己机器**的
`127.0.0.1:<port>`。CPA 不在这台机器上时，这个地址打不开是正常的：

1. 登录后地址栏停在 `http://127.0.0.1:<port>/auth/callback?code=...&state=...`（页面报错也无所谓）
2. 复制整条 URL，粘进面板的「回调 URL」框
3. 宿主校验 state → 写 `<auth-dir>/.oauth-lobster-provider-<state>.oauth` → 插件轮询时读取并消费

这条链路不依赖回调端口是否可达，已实测：宿主返回 `{"status":"ok"}`，插件读到文件并发起换 token
（假 code 得到上游 `40102 无效或已过期的授权码`，说明链路已打通到交换步骤），回调文件消费后不残留。

**方式三：固定回调端口 + 端口转发（希望浏览器直接完成回跳时）**

```yaml
    lobster-provider:
      callback_port: 18093
      callback_bind_host: "0.0.0.0"
```

- 容器 **bridge 网络**：还需要在 compose 里发布 `"18093:18093"`。
- 容器 **host 网络**：不需要发布端口，`0.0.0.0:18093` 直接就是宿主端口。
- 远程服务器：浏览器要访问的是**本机** 127.0.0.1，因此需要先建隧道
  `ssh -N -L 18093:127.0.0.1:18093 -p <ssh端口> <user>@<host>`；
  若防火墙放行该端口，也可在跳转失败后把地址栏里的 `127.0.0.1` 手工替换成服务器 IP。
- 固定端口是**单飞**的：0.1.1 起新的登录会接管仍挂在旧会话上的固定端口并关闭旧监听，
  不再静默退化为随机端口（随机端口在远程场景下浏览器无法回跳，会让登录看起来永久失败）。

**方式四：导入已有 auth 文件** — 把 `lobsterai2api` 的 `auths/lobsterai-<uid>.json` 改名为
`lobster-<uid>.json` 放进 CPA 的 `auth-dir`，插件会自动识别嵌套与扁平两种格式。

## 使用

```bash
curl http://localhost:8317/v1/models -H "Authorization: Bearer <api-key>"

curl http://localhost:8317/v1/chat/completions \
  -H "Authorization: Bearer <api-key>" -H "Content-Type: application/json" \
  -d '{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"你好"}]}'
```

Claude Code 等 Anthropic 协议客户端把 BaseURL 指到 `http://localhost:8317`（不带 `/v1`）即可。

## 面板

侧边栏菜单 `Lobster`（资源路径 `/v0/resource/plugins/lobster-provider/panel`）：

- 汇总卡：账号数、总积分、异常数、自动签到状态
- 账号卡：昵称 / uid、剩余积分、积分批次与到期日、签到状态、额度冷却、错误信息
- 操作：刷新积分、签到、查看可用模型（行内「测试」发一次真实推理并回显延迟，底部「全部测试」
  串行跑完整张列表、已通过的自动跳过；测试期间锁定列表避免并发打上游）、删除账号
- 导出：「导出凭证」单个 JSON 备份文档 / 「导出 ZIP」每账号一个文件
- 自动签到开关（POST `/checkin/config`）——开关与签到状态写入状态文件，重载后仍生效
- 管理密钥沿用 CPA 主面板 `cli-proxy-auth`（`enc::v1::` / `enc::v2::`），也支持 `?key=` 与手输

管理端点统一在 `/v0/management/plugins/lobster-provider/` 下：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/accounts` | 账号 + 积分 + 签到（`?refresh=1` 强制回源，不受后台刷新节奏影响） |
| POST | `/refresh` | 刷新全部积分并写回凭据备注 |
| GET | `/credits` | 积分快照（兼容接口） |
| POST | `/checkin` | 签到；body `{auth_index}` 可指定单账号 |
| GET | `/checkin/status` | 自动签到调度状态 |
| POST | `/checkin/config` | `{enabled:true|false}` |
| GET | `/models?auth_index=` | 该账号可用模型 |
| POST | `/test-active` | `{auth_index, model}` 最小推理探测，返回延迟与回复片段；无副作用 |
| GET | `/export` | 全部凭据导出为单个 JSON 备份文档（可再导入） |
| GET | `/export/zip` | 每账号一个 JSON 文件的 zip 包 |
| POST | `/delete` | 删除账号与认证文件 |
| GET | `/config` | 当前生效配置（脱敏） |

## 配置项

| 键 | 默认 | 说明 |
|---|---|---|
| `upstream_base` | `https://lobsterai-server.youdao.com` | 上游基址 |
| `login_portal` | `https://lobsterai.youdao.com` | 浏览器登录入口 |
| `client_version` | `2026.11.30` | 上报的桌面客户端版本，与官方最新构建同步 |
| `client_capabilities` | 官方五元组 | `X-LobsterAI-Client-Capabilities` 取值；上游改版可在此覆盖 |
| `user_agent` | 空（不发送） | 出站 UA；留空即不发送该头。抓到官方客户端的真实 UA 后可整串覆盖 |
| `proxy_url` | 空 | 插件级代理（空=直连） |
| `force_stream` | `true` | 上游拒绝非流式，保持开启 |
| `quota_refresh_minutes` | `30` | 管理端点读取积分的缓存有效期；`0` 关闭缓存（不再是「关闭后台刷新」的开关） |
| `note_refresh_minutes` | `180` | 后台积分备注刷新周期（分钟）；`0` 完全关闭后台刷新 |
| `note_refresh_jitter_percent` | `20` | 每个账号在周期内的随机错峰比例；负数关闭错峰 |
| `note_refresh_retry_minutes` | `30` | 某账号刷新失败后的首次退避（最小 5），每次连续失败翻倍，上限为刷新周期 |
| `model_refresh_minutes` | `60` | 模型目录刷新周期；`0` 只用静态表不再回源，下限 15 |
| `checkin_auto` | `true` | 自动每日签到；面板开关写入状态文件后优先于本项 |
| `checkin_interval_minutes` | `30` | 未签到时的重试间隔（最小 5） |
| `callback_port` | `0` | OAuth 回调固定端口（0=随机）；固定端口单飞，新登录接管旧会话 |
| `callback_bind_host` | `127.0.0.1` | 回调监听地址（容器改 `0.0.0.0`） |
| `alias_models` | `[]` | 需要加前缀暴露的模型 id |
| `alias_prefix` | `lobster-` | 别名前缀 |
| `exclude_models` | `[]` | 隐藏并拒绝的模型（精确或 `kimi-*`） |

### 后台积分备注刷新

后台刷新只为让管理中心的凭据备注显示当前余额。它**不再**按固定周期对每个账号强制回源：

- 每轮先读凭据文件里已保存的备注（宿主的本地读取，不打上游）。备注中的余额与上一轮观测到的余额一致时，
  该账号本轮**不发任何请求、也不重写凭据文件**；余额变了、备注被清空、或凭据无法读取时才真正回源。
- 每个账号的上游读取按 `note_refresh_minutes` 错峰（`note_refresh_jitter_percent`），
  避免整批账号在同一时刻集中请求。
- 某个账号回源失败后按 `note_refresh_retry_minutes` 退避，连续失败逐次翻倍（上限为刷新周期），
  不会每轮重新打同一个失败账号。
- `note_refresh_minutes: 0` 时后台循环完全不发请求。

面板「刷新积分」与管理端点的 `?refresh=1` / `POST /refresh` **语义不变**：仍然强制回源并写回备注。

### 上游风控停用

上游判定账号被滥用时返回一段固定文案，点名恢复时刻并警告「再次出现异常使用可能导致永久停用」。
插件把它识别成账号级终止态，而不是普通限流：

- 在该账号上**不再发出任何带凭据请求**（对话、模型目录、积分查询、签到全部跳过）；
- 请求直接返回 `credential_suspended`（`http_status=403`），文案提示等待恢复时间、勿换号重试；
- 停放截止时刻取自上游文案里的恢复时间，解析失败时保守按 24 小时；
- 停放写入状态文件，重启/热重载后继续生效，不会把惩罚窗口从头再走一遍。

> 换号重试是上游升级处罚的触发条件，因此这条路径必须阻断；普通 429/400 不会被误判为停用
> （识别要求「硬性文案」或「策略句 + 明确恢复时间」）。

### 出站用户代理

默认**不发送** `User-Agent`。早期版本按可观测值拼了一个 Electron 形态的 UA 却缺
`Electron/<version>`，这种形态浏览器与 Electron 都不会发出，属于自造的强识别特征。
如果需要复刻官方值，用 `user_agent` 整串覆盖。

积分用尽时上游返回 `40201 / 免费额度已用完`。插件把它转成携带 `http_status=402` 的
`credential_quota` 错误信封，宿主据此把该凭据停放 30 分钟；流式请求无法把状态码带回宿主，
因此插件内部另做 30 分钟本地挂起，期间请求直接返回 402 而不打上游。面板「签到」补回当日额度后
挂起立即解除。

## 运行时状态文件

`<auth-dir>/.lobster-provider-state`（与凭据同目录，故意不带 `.json` 后缀，宿主的凭据扫描只认
`*.json`）保存跨重载需要保留的运行时状态：

| 字段 | 内容 |
|---|---|
| `checkin_auto` | 面板开关的显式取值；存在时优先于 `config.yaml` |
| `checkin` | 每账号的已签日期、上次尝试时间 / 状态 / 错误 |
| `last_run` / `last_result` | 上次调度时间与结果，供面板显示 |
| `installation_uuid` / `installation_keyfrom` | 一次安装一次的安装指纹，重登不轮换 |
| `suspensions` | 被上游风控停用的账号与恢复时刻（墙钟绝对时间，重载后继续生效） |

文件用临时文件 + `rename` 原子写、权限 `0600`；损坏或缺失时按空状态启动，行为退化为
「每个账号多一次 context 查询」，不会重复领取积分——上游的 `claimedToday` 与
`idempotencyKey` 才是发奖凭据。

## 常驻循环与实例闸门

签到调度与积分备注刷新都是常驻 goroutine。宿主热重载只把旧 `.so` 记入 retired 列表、不调用
`plugin_shutdown`，旧实例的循环会继续跑，因此两个循环每轮都先检查
`$TMPDIR/cpa-lobster-provider-instance` 的所有权标记：被更新实例取代即退出，并记
`loop stopped: superseded by newer instance`。标记的所有者进程已退出时判定为孤儿并接管，
避免短命进程（如容器里跑过一次 `--version`）留下的标记永久压死循环。

## 构建与测试

```bash
go vet ./...
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o lobster-provider.so .
```

本仓库无 gcc 的 Windows 环境请用 `python scripts/cgo-shim-build.py lobster`（会先剔除 cgo 前导再
build/vet/test），真实 c-shared 产物由 CI 的 Linux/macOS/Windows runner 构建。

## 许可

MIT。协议逆向部分版权归 `xinxinshuhao-create/lobsterai2api` 与 `lobsterai-cliproxy` 贡献者。
使用本插件意味着你自行承担账号条款与上游策略风险。
