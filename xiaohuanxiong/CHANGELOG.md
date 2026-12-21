## 0.1.0 (2026-12-21)

### 新增

- **插件骨架与宿主注册**：以 `xiaohuanxiong` 为 provider 标识注册插件，提供 8 项配置字段、8 项能力键与 `panel` 资源条目，实现 `plugin.register`、`plugin.reconfigure`、`plugin.oauth.*`、`plugin.models.*`、`plugin.executor.*` 与 `plugin.management.*` 等宿主 RPC 分派。
- **上游协议层**：封装小浣熊（xiaohuanxiong.com）的登录、刷新、模型目录、对话与积分接口，统一指纹请求头与按账号稳定的设备标识。
- **鉴权与凭据刷新**：支持小浣熊账号登录与 token 刷新，凭据落盘到宿主 auth 目录，遇到 401 时按账号自动刷新后重试。
- **对话执行与流式转发**：OpenAI 兼容 chat completions 执行器，支持流式与非流式，按模型规格自适应 `max_tokens` 与推理参数。
- **模型目录与动态缓存**：拉取上游模型目录并按账号分片缓存，输出 `xiaohuanxiong/` 前缀模型。
- **积分快照与账单**：账号积分双落盘（auth 文件 + sidecar 快照），提供积分汇总与账单查询接口。
- **续期与每日签到**：8 小时主动续期与每日签到调度，支持配置续期间隔与自动续期开关。
- **失败冷却与调度**：账号级阶梯冷却与故障切换，冷却期间跳过该账号。
- **控制面板**：账号卡、积分汇总卡、续期/签到状态、选模型测试与导入导出，主题与既有插件面板对齐。
- **导入导出与文档登记**：整库导出与导入（文档结构版本 1），README 插件表登记。

### 涉及文件

- 新增：`xiaohuanxiong/`（`VERSION`、`main.go`、`executor.go`、`stream.go`、`panel.html` 等 30 个源文件）、`test/xiaohuanxiong/`
- 修改：`README.md`

### 验证

- `python scripts/cgo-shim-build.py xiaohuanxiong`：go build / vet / test 全绿，76 用例通过、失败 0、跳过 0
- 面板 4 段内嵌脚本 Node 语法校验通过
- `code_rules_gate.py --root . --diff-only`：PASS；`scan_test_pollution.py --diff-only`：POLLUTION: PASS
