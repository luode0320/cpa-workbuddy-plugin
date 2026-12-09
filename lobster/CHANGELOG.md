# Changelog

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
