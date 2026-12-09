# Changelog

## 0.1.3 — 2026-12-09

模型探测对推理模型的判读修复。

实测发现 `deepseek-flash` 的流里前若干帧 `delta.content` 为空串、内容全在 `delta.reasoning_content`：
探测当时只取 `content` 并把 `max_tokens` 设为 16，推理预算把额度吃光，于是健康模型被报成
「测试成功但预览为空」，无法区分「模型正常」与「上游静默返空」。

### 修复

- 探测同时采集 `delta.content` 与 `delta.reasoning_content`；`max_tokens` 提高到 128；
  结果新增 `chunks`、`reasoning_only`、`finish_reason`。仅有推理输出时预览回退到推理片段并标记
  `reasoning_only`，面板提示「仅推理输出」。
- 新增守卫：流在没有任何分片的情况下结束 → 判定失败（上游静默返空），不再当成成功的空回答。
- 预览截断按 UTF-8 字符边界收口，避免中文被切成半个字符。

## 0.1.2 — 2026-12-09

面板补三项实测反馈的能力：凭据导出、模型实测、错误帧识别加固。

### 新增

- `GET /export`：导出全部 LobsterAI 凭据为单个 JSON 备份文档。每个账号保留落盘的原始对象，
  可通过 CPA 认证文件上传直接再导入，不需要转换。
- `GET /export/zip`：导出 zip，每账号一个独立 JSON 文件，便于按账号分发或迁移；重名自动加后缀，
  不会因运行时凭据缺少文件名而丢条目。
- `POST /test-active`（`{auth_index, model}`）：对指定模型发起一次最小流式推理，返回延迟与回复片段。
  该探测**无副作用**——不刷新 token（刷新可能轮换 refreshToken，探测失败会让落盘凭据失效）、
  不打冷却标记、不写模型拒绝备注。
- 面板新增「导出凭证」「导出 ZIP」按钮；模型弹窗每行带「测试」，成功显示延迟，失败就地显示原因。

### 修复

- **流式错误信封漏判**：上游在 SSE 里会直接下发自己的 `{code,message}` 信封，而识别逻辑只认
  OpenAI 风格的 `{"error":{...}}`。漏判时错误帧被当成没有 delta 的普通分块，调用方看到的是
  「空回复」而不是失败原因。现在两者都识别（真分块必带 `choices`，不会误判）。

## 0.1.1 — 2026-12-09

生产容器部署下的 OAuth 回调可用性修复。

### 修复

- **固定回调端口被挂起会话独占**：首个登录会话会占住 `callback_port` 最长 10 分钟，之后每次
  发起登录都静默退化为随机端口，而 `redirect_uri` 指向的随机端口在远程/容器场景下浏览器无法回跳，
  表现为「登录永远失败」。现在新登录会先接管该端口的旧会话（关闭旧监听、清理 state）再重新绑定，
  固定端口部署下的每次尝试都得到同一端口。
- **监听器可能泄漏**：`http.Server.Close()` 只关闭已开始 `Serve` 的监听器，若会话在 `Serve`
  协程启动前被接管，端口不会被释放。现在会话直接持有并关闭原始 `net.Listener`，不再依赖时序。
- **客户端版本字段不一致**：`/api/auth/exchange` 与 `/api/auth/refresh` 请求体里的 `version`
  仍是迁移基线的 `0.1.0`，与 `X-LobsterAI-Client-Version` 请求头不一致。现统一取
  `client_version` 配置（默认 `2026.9.4`）。

### 文档

- 重写「添加账号」章节：明确远程部署首选**粘贴回调 URL**（不依赖端口可达），并区分 bridge /
  host 两种容器网络的端口处理方式，补充 SSH 隧道与手工改写 host 的做法。

## 0.1.0 — 2026-12-09

首个版本，从社区实现迁移并重构为本仓库的 provider 规范。

### 新增

- `lobster-provider` 插件：model / auth / executor / quota / management 五类能力。
- 浏览器 OAuth 登录：进程内回环回调 + 远程浏览器回调 URL + 宿主 `.oauth` 文件兜底。
- 容器友好：`callback_port` + `callback_bind_host: 0.0.0.0` 固定回调端口。
- 动态模型发现（`/api/models/available`）+ 静态兜底表，支持 `alias_models` 与 `exclude_models`。
- 流式 / 非流式推理，SSE 错误帧识别（`40201` 额度耗尽 → `insufficient_credit`）。
- 每日签到（+100/天）与自动调度，失败按 5 分钟起步的间隔重试。
- 管理面板：汇总卡、账号卡（积分/批次/签到/错误）、刷新 / 签到 / 模型 / 删除、
  自动签到开关，沿用 CPA 主面板的 management key 契约。

### 迁移说明

- 源码基线：`FHKKMD637/lobsterai-cliproxy`（MIT），协议来自 `xinxinshuhao-create/lobsterai2api`（MIT）。
- 与上游基线的差异：
  - provider id 由 `lobsterai` 改为 `lobster-provider`，认证文件前缀解耦为 `lobster-`。
  - 面板从服务端模板改为 workbuddy 风格的静态面板 + 管理 API。
  - 删除账号、模型查询、配置查看等管理端点补齐。
  - 认证文件过滤统一走前缀常量，避免 plugin-id 重命名导致凭据“消失”。
