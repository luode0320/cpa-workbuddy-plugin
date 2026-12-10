# Changelog

## 0.1.1 (2026-12-10)

### Fix - 面板从管理界面打开时免输密钥

- 现象: 从 CPA 管理面板侧边栏进入 Free Provider，页面停在「需要管理密钥」表单。
- 根因: 主面板 localStorage `cli-proxy-auth` 现用 `enc::v2::` 加密，密钥派生为 `SALT|host`；本面板只认 `enc::v1::`，且 `_keyBytes` 恒把 `navigator.userAgent` 混入派生。即使前缀对上也会解出乱码，`JSON.parse` 失败后 `readPanelKey()` 返回 null，直接落到手输。
- 修复: 新增 `ENC_PREFIX_V2`；`_keyBytes(v2)` 区分派生方式（v2 = `SALT|host`，v1 保留 `SALT|host|UA`）；`deobfuscate` 按前缀分别解密。与 lobster / workbuddy / traework / opencode 四个面板保持一致。
## 0.1.0 (2026-12-08)

### Feat - 新增 free-provider：OpenCode Zen 免费模型接入为 CPA provider

- 来源: 移植自 [dingguotu/oc2cpa](https://github.com/dingguotu/oc2cpa)（MIT），上游再往上是 zhuweiyou/oc2api 的 Node.js 实现。免费额度与协议逆向的原始署名归 zhuweiyou。
- 定位: 匿名接入，**无需 API key**。首次注册自动写合成凭据 `free-provider.json`，宿主侧边栏出现 `Free Provider` 菜单。免费模型白名单为 `big-pickle` + 所有 `-free` 结尾的 id（内置 `mimo-v2.6-flash-free` / `deepseek-v4.1-flash-free` / `glm-5.3-flash-free`，均 200k 上下文、支持图片输入）。
- 改动: plugin id `oc2cpa` → `free-provider`；模块路径归入 `github.com/luode0320/cpa-workbuddy-plugin/free-provider`；注册元数据（Author / Repository / Logo）归位本仓库，图标改自托管；工具别名前缀 `oc2cpa_` → `free_provider_`（别名要拼进 OpenAI function name，只用下划线避免个别上游对 `-` 的兼容差异）；日志前缀改为 `[free-provider]` / `[free-provider-usage]`。
- 未改动: 请求/响应处理逻辑零改动——上游已按 v8 SDK 开发完毕。执行器仍为 `chat-completions` 双向，宿主负责把 Claude/Gemini 协议翻译进来；上游只支持流式，非流式请求由聚合执行器重组；免费档强制的 `read` 门控工具注入、工具改名与回名、跨流分片合并、会话粘性（30 分钟）、错误语义（仅真限流为 429）、裸 5xx 前置重试 3 次、看门狗（首事件 30s / 静默 120s / `[DONE]` 后 1s 尾窗）全部保持上游实现。
- 依赖: 锁 `github.com/router-for-me/CLIProxyAPI/v8 v8.0.32`。宿主 fork 已合并上游至 v8（`module .../v8`），本插件是套件内第一个 v8 插件，其余 14 个仍锁 v7；原生 C ABI 同为 `ABIVersion = 1`，故 v7 插件在 v8 宿主上仍可加载。
- 工程: 新增 `Makefile`（`make` / `make test` / `make vet`）与 `VERSION`（0.1.0，CI 以 `-ldflags -X main.version` 注入）；登记进 `.github/workflows/build.yml` 四处（tag 触发清单、dispatch 选项、构建矩阵、id→目录映射），避免 `<plugin>-v<version>` tag 不被派发。
- 验证: `python scripts/cgo-shim-build.py free-provider` → build / vet / test 全绿（`ok .../free-provider`）。上游自带的 `plugin_test.go` / `management_test.go` / `usage_test.go` / `filter_test.go` 在改名后全部通过，覆盖工具别名与回名、SSE 聚合、错误映射、用量入库与面板路由。
