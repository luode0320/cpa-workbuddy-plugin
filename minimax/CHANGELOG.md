# Changelog

## 0.1.2 (2026-12-11)

### Fix - 面板自动获取管理密钥 + 补齐插件图标

- **面板鉴权（关键修复）**：0.1.1 面板打开后顶部出现红条 `missing management key`，所有数字为 `undefined`、
  账号列表为空。根因是面板请求 `/v0/management/*` 未携带 `Authorization` 头，宿主直接返回 401
  `{"error":"missing management key"}`。按仓库内 doubao / lobster 等兄弟面板的同一套方案补齐三路兜底：
  宿主主面板 `localStorage "cli-proxy-auth"`（XOR+base64，兼容 v1/v2 两种编码）→ `?key=` 参数（读后从历史抹除并落 sessionStorage）
  → 手工输入框；401 时自动弹出密钥输入框而非静默失败。
- 汇总数字兜底：接口未取到数据时按 0 渲染，不再显示 `undefined`。
- **插件图标**：注册元数据补上 `Metadata.Logo`，并改为本仓库自托管的
  `assets/icons/MiniMax.png`（取自上游 `assets/logo.png`），不依赖第三方图床；同步更新 `registry.json` 的 `logo`。
- 影响面：仅面板前端与注册元数据，执行器 / 协议转换 / 配额解析逻辑零改动。

## 0.1.1 (2026-12-10)

### Fix - 管理接口按宿主注入的 BasePath 分派，修复账号路由 404

- 现象（生产 0.1.0 首次部署实测）：`/v0/resource/plugins/minimax-provider/panel` 返回 200 可正常打开，
  但 `/v0/management/plugins/minimax-provider/accounts` 恒为 404，面板拿不到数据。
- 根因：宿主透传给插件的 `ManagementRequest.Path` 是**带管理前缀的完整路径**
  （`/v0/management/plugins/<id>/accounts`），而分派仅按 `/plugins/<id>/` 前缀匹配；
  同时 `management.register` 下发的 `BasePath` 未被接收，导致所有管理请求落到 404 分支。
- 修复：新增 `setManagementBasePath` / `loadedManagementBasePath` 接收并缓存宿主下发的前缀
  （缺省回落 `/v0/management`），分派前先剥离该前缀再匹配相对路径。
- 回归：新增 `TestManagementHandlesHostPrefixedPath`，用生产形态的完整路径覆盖
  `accounts`（200）、`refresh`（200）与未知路径（404）。

## 0.1.0 (2026-12-10)

### Feat - 新增 minimax-provider：MiniMax 订阅 / 按量密钥统一接入 + 账号面板

- 来源: 移植自 [dillonzq/cpa-minimax](https://github.com/dillonzq/cpa-minimax) v0.2.3（MIT）。上游协议实现、配额解析与协议转换的全部署名归 dillonzq。
- 改名口径: 插件 ID `cpa-minimax` → `minimax-provider`；**provider 与模型前缀保持 `minimax` 不变**（`minimax/MiniMax-M3` 等调用方式不受影响）；模块路径归入 `github.com/luode0320/cpa-workbuddy-plugin/minimax`；注册元数据（Author / Repository）归位本仓库。
- 版本号: 本仓库新插件统一从 0.1.0 起步（不沿用上游 0.2.x 谱系）；版本注入点从 `internal/plugin.pluginVersion` 改为 `main.version`（CI 统一用 `-ldflags -X main.version`），由 `main.init` 转交给 `plugin.SetVersion`。
- 新增能力: 账号管理面板（workbuddy 风格）。注册 `management_api` 能力，声明 `/plugins/minimax-provider` 下的 `accounts` / `refresh` / `test` / `delete` / `priority` 五个管理路由与 `/panel` 浏览器资源；面板以卡片展示区域（国际 / 中国）、套餐类型（订阅 / 按量）、优先级、滚动与每周额度窗口进度、最近探活结果，并支持单账号或全量刷新额度、探活、调优先级、删除插件自建账号。面板 HTML 通过 `go:embed` 内嵌进插件二进制。
- 安全约束: 面板永不返回完整 API key（仅展示末 4 位）；删除与改优先级只作用于「ID 由密钥摘要派生且自洽」的插件自建账号，人工维护的凭据一律拒绝改写或删除。
- 未改动: 执行器、协议转换（chat-completions / messages / responses / gemini）、模型发现、配额解析、错误分类、凭据清理逻辑零改动，上游全部测试随迁。
- 依赖: 锁 `github.com/dillonzq/apix v0.4.0`、`github.com/router-for-me/CLIProxyAPI/v8 v8.0.32`、`gopkg.in/yaml.v3 v3.0.1`；模块要求 Go 1.26.10+（低于该版本时 Go 工具链自动切换）。
- 工程: 新增 `Makefile` / `VERSION`，登记进 `.github/workflows/build.yml` 五处（测试矩阵、tag 触发清单、dispatch 选项、id→目录映射、Release job 的解析与显示名）。
- 验证: `go build ./...` / `go vet ./...` 通过；`go test ./...` 全绿（含新增面板用例：路由命名空间、面板 HTML、账号过滤与密钥不泄露、未知路径 404、外部凭据删除拒绝）。Windows 本机因普通用户无符号链接权限，`TestCleanupOwnershipAndDiskOnlyRecords` 自动跳过，CI 的 linux runner 正常执行。
