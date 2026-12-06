# opencode-go-provider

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
| auth 文件名前缀改为独立常量 `opencodeGoAuthPrefix` | 禁止由 `providerID` 派生，否则凭据会被静默过滤 |
| `model.for_auth` 不再写入空分片 | 宿主收到空列表会注销该账号全部模型 |
| 抽取 `thinking.go` / `quota_caps.go` / `catalog_fetch.go` | 单文件内聚，配额上限表变更成为单文件 diff |

## 构建

```bash
make            # 产出 build/opencode-go-provider-v1.0.0-debug.{so,dylib,dll}
make test       # go test ./...
```

本地无 C 工具链时用仓库统一入口验证：

```bash
python scripts/cgo-shim-build.py opencode-go
```

## 配置

```yaml
plugins:
  enabled: true
  configs:
    opencode-go-provider:
      enabled: true
      priority: 10
      session_id: "cpa-main"      # 缺省 x-opencode-session
      plan: "go"                  # go | go-plus，档位无法探测时使用
```

## 管理面板

| 路由 | 说明 |
|---|---|
| `GET  /v0/management/plugins/opencode-go-provider/accounts` | 账号 + 配额摘要 |
| `GET  /v0/management/plugins/opencode-go-provider/quota` | 三窗口配额明细 |
| `GET  /v0/management/plugins/opencode-go-provider/usage` | 按模型的 token / 金额汇总 |
| `GET  /v0/management/plugins/opencode-go-provider/models` | 模型目录 |
| `GET  /v0/management/plugins/opencode-go-provider/status` | 配置与目录新鲜度 |
| `POST /v0/management/plugins/opencode-go-provider/refresh` | 强制刷新目录 |
| `POST /v0/management/plugins/opencode-go-provider/plan` | 覆盖单账号档位 |
| `POST /v0/management/plugins/opencode-go-provider/test-active` | 免费模型探活 |
| `POST /v0/management/plugins/opencode-go-provider/reset-usage` | 清零计数 |
| `GET  /v0/resource/plugins/opencode-go-provider/panel` | 面板页面 |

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

## 许可

MIT，随本仓库。上游版权归 esauvisky。
