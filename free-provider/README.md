# free-provider

CLIProxyAPI 动态插件，把 **OpenCode Zen 免费模型**（`opencode.ai/inference/v1`）接入为
CPA provider。**无需 API key**：插件用免费档要求的固定上游令牌完成授权，首次注册即自动生成
合成凭据，装完两行配置就能用。

插件运行在宿主进程内直接与上游通信，没有独立代理进程，也不多一跳 HTTP。

## 来源

移植自 [dingguotu/oc2cpa](https://github.com/dingguotu/oc2cpa)（MIT），再往上是
[zhuweiyou/oc2api](https://github.com/zhuweiyou/oc2api) 的 Node.js 实现 —— 免费额度与
协议逆向的原始署名归 zhuweiyou。

| 改动 | 原因 |
|---|---|
| plugin id `oc2cpa` → `free-provider` | 本仓库插件 id 统一以 `-provider` 结尾，且 id 必须与库文件名、`configs` 段键、面板路由一致 |
| 模块路径 → `github.com/luode0320/cpa-workbuddy-plugin/free-provider` | 归入本仓库，独立模块独立版本 |
| 注册元数据（Author / Repository / Logo）归位到本仓库 | 宿主 UI 的「仓库」链接指向本仓库；图标改自托管，不依赖上游域名 |
| 工具别名前缀 `oc2cpa_` → `free_provider_` | 别名要拼进 OpenAI function name，只用下划线避免个别上游对 `-` 的兼容差异 |
| 合成凭据文件名 `oc2cpa.json` → `free-provider.json` | 由 `providerName` 派生，与 id 同步 |
| 日志前缀 `[oc2cpa]` / `[oc2cpa-usage]` → `[free-provider]` / `[free-provider-usage]` | 便于在宿主日志里按插件过滤 |
| 登记进 `.github/workflows/build.yml` 四处（tag 触发、dispatch 选项、构建矩阵、id→目录映射） | 漏登记会导致 `<plugin>-v<version>` 的 tag 不被派发 |

**请求与响应处理逻辑零改动。** 上游已按 v8 SDK 开发完毕，本次只做身份与归属迁移。

## 为什么 SDK 锁在 v8

本仓库其余 14 个插件锁 `CLIProxyAPI/v7`，本插件锁 `v8`（`v8.0.32`）。

原因是宿主已经变了：`luode0320/CLIProxyAPI` fork 在 `4d8e8866 merge: 合并上游最新代码到 fork main`
之后，`go.mod` 已是 `module github.com/router-for-me/CLIProxyAPI/v8`。oc2cpa 本身就是按 v8
开发的插件，保持 v8 可避免向 v7 降级时重写 SDK 调用面。

原生 C ABI 版本两边都是 `ABIVersion = 1`，所以 v7 插件在 v8 宿主上仍能加载 —— 迁移是
模块依赖层面的事，不是 ABI 断裂。

## 能力契约

注册时声明（`registration.go`），宿主据此决定路由与翻译路径：

| 能力 | 值 | 含义 |
|---|---|---|
| `model_provider` / `auth_provider` / `executor` | true | 三合一，模型目录、凭据、执行器都归本插件 |
| `executor_input_formats` / `executor_output_formats` | `chat-completions` | 宿主会把 Claude / Gemini 协议的客户端自动翻译成 chat-completions 再进来 |
| `executor_model_scope` | `both` | 内置目录 + 动态发现共用一套 id |
| `management_api` / `usage_plugin` | true | 面板路由 + 宿主用量回推 |
| `scheduler` | false | 不做账号调度（免费档只有一个合成凭据） |

`SchemaVersion: 6` 表示管理接口响应走原始 JSON，插件不依赖分片请求体与历史分片。

## 构建

```bash
make            # 生成 build/free-provider-v<version>.{so,dylib,dll}，需要 C 工具链
make test       # go test ./...
make vet        # go vet ./...
```

本地无 C 工具链（典型 Windows）时用仓库脚本做隔离验证 —— 它会剥掉 cgo 前导、把 `C.*`
换成 Go 桩，再以 `CGO_ENABLED=0` 跑 build + vet + test：

```bash
python scripts/cgo-shim-build.py free-provider
```

版本号由 CI 以 `-ldflags "-X main.version=${VERSION}"` 注入，`VERSION` 文件是唯一真源。

## 配置

```yaml
plugins:
  enabled: true
  configs:
    free-provider:
      enabled: true
      priority: 100
      upstream_base_url: https://opencode.ai/inference/v1
      connect_timeout_ms: 60000
      dynamic_models: false
      usage_log: true
```

| 键 | 默认 | 说明 |
|---|---|---|
| `upstream_base_url` | `https://opencode.ai/inference/v1` | 上游基址，可指向本地中继 |
| `connect_timeout_ms` | `60000` | 等响应头的上限（1–600000）；**只约束建连与响应头**，一旦开始流式就不再截断生成 |
| `dynamic_models` | `false` | 除内置目录外，从上游 `/models` 额外发现以 `-free` 结尾的模型 |
| `usage_log` | `true` | 每条请求往宿主日志打一行 `[free-provider-usage]`（模型、耗时、token） |

## 凭证

首次注册后自动在宿主 auth 目录写入 `free-provider.json`（`type` / `provider` 均为
`free-provider`）。**不需要填 API key。** 想给这个凭据单独出口 IP，就在该文件里加
`proxy_url`；留空则回退宿主全局 `proxy-url`。

手工创建同样有效，内容形如：

```json
{"type":"free-provider","label":"OpenCode free (anonymous)","proxy_url":"http://user:pass@host:port"}
```

## 模型

白名单 = `big-pickle` + 所有以 `-free` 结尾的 id。内置目录（全部 200k 上下文 / 32k 输出）：

| 模型 | 图片输入 |
|---|:---:|
| `big-pickle` | ❌ |
| `mimo-v2.6-flash-free` | ✅ |
| `deepseek-v4.1-flash-free` | ✅ |
| `glm-5.3-flash-free` | ✅ |

开 `dynamic_models: true` 可自动跟进新上架的免费模型。数据源
`https://models.opencode.ai/api.json`（`limit` / `modalities` 字段）。

## 管理面板

- 页面：`/v0/resource/plugins/free-provider/panel`，宿主侧边栏菜单名 `Free Provider`
- 数据接口（需 management key）：
  - `GET /v0/management/plugins/free-provider/usage/summary`
  - `GET /v0/management/plugins/free-provider/usage/records?limit=100`
- 查询参数：`range`（`today`/`7d`/`30d`/`all`，默认 `all`）、`model`、`status`（`ok`/`failed`/`all`）

面板统计来自插件内存窗口（宿主启动以来最近 5000 条），持久化总量仍在宿主自己的用量库里，
所以宿主统计页与面板可能不一致 —— 这是预期行为。

## 行为要点

上游是**只支持流式**的 SSE 接口，插件负责把它适配成客户端要的形态：

- 客户端要非流式 → 聚合执行器把流重组为一个 JSON 响应
- 客户端要流式 → 逐帧透传，同时合并 tool-call 分片、归一化 index
- 免费档强制要求 `read` 工具 → 插件注入该工具，并把客户端工具改名为
  `free_provider_*` 上游别名，响应里再还原原名（含跨流分片被切开的名字）
- 错误语义不伪装：只有真正的上游限流是 `429`，参数问题 `400`，鉴权失败 `401`/`403`，
  插件侧流故障 `502`
- 免费档偶发裸 `5xx` / 传输错误：出现在任何内容之前时重试 3 次，避免一次抖动就把凭据
  冷却掉
- 看门狗：首事件 30s、正文静默 120s、`[DONE]` 后留 1s 尾窗以便收齐迟到的 `usage` 帧

## 许可

MIT，见 [LICENSE](LICENSE)。原始版权归 dingguotu（oc2cpa）与 zhuweiyou（oc2api）。
