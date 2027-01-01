# doubao-provider

豆包（Doubao）Provider 插件：调用官方命令行程序 `doubao`（`@bytedance/doubao-cli`），
把豆包账号的文本对话能力封装为 CPA 的 OpenAI 兼容 Provider。

2.0.0 是破坏性升级：插件从豆包网页端逆向协议与 Cookie 登录态切换为官方命令行程序的
独立登录态与子进程执行。旧版的视频生成、图片输入、配额查询、每日签到、Cookie 导入导出、
腾讯文档书签授权、msToken 续期与保活、账号调度器能力均已下线。

> 仍在依赖旧版视频等能力的部署，请停留在 `1.5.8`，不要升级到 `2.0.0`。

## 部署前置

插件**不打包、不分发**官方命令行程序。部署环境需要自行安装官方 `@bytedance/doubao-cli`
并提供可执行的 `doubao` 二进制（已用 `2.43.1` 完成真实链路验证）。官方包为专有许可，
插件只负责在运行期定位并调用它，不随发布物分发。

| 官方支持平台 | 说明 |
|---|---|
| Linux x64 | 原生二进制 |
| Linux arm64 | 原生二进制 |
| Windows x64 | 原生二进制 |
| macOS arm64 | 原生二进制 |

官方 `artifacts.json` 与 README 只提供以上四个平台；`2.0.0` 的注册表资产只保留这四个
平台，旧版六平台中的 macOS x64 与 Windows arm64 不再提供。

二进制定位顺序：

1. 配置项 `cli_path` 指定的路径；配置后不可执行会直接报错，不回落；
2. 常见数据目录：优先 `XDG_DATA_HOME/doubao_cli/app/current/doubao`（Windows 为
   `%LOCALAPPDATA%\doubao_cli\app\current\doubao.exe`），再查用户目录下的默认数据根；
3. 系统 `PATH` 中的 `doubao`（Windows 为 `doubao.exe`）。

全部找不到时，错误信息会列出检查过的路径，提示配置 `cli_path` 或安装官方命令行程序。
命令行程序缺失、版本异常或登录态失效都会在请求前给出明确错误，不会回落到任何旧网页链路。

每个账号需要单独用官方命令行程序扫码登录，登录态保存在每账号独立的 `profile_dir` 中。
部署时建议为命令行进程配置独立低权限用户或受限容器，并确保插件配置、凭据文件与其他账号
目录对它不可读（见下文「权限与隔离边界」）。

## 能力范围

- 文本对话：OpenAI Chat Completions、Anthropic Claude、OpenAI Responses 三种协议入口；
- 非流式与流式输出，思考内容按各协议字段输出；
- 多账号池：账号由宿主选号并路由，每个账号保留独立登录数据目录与模型目录缓存；
- 模型目录：从官方命令行 `model list --json` 读取，按稳定展示名生成 `doubao/` 别名；
- 扫码登录：面板启动官方 `doubao login --qr=png`，展示二维码并轮询登录结果；
- 并发闸与有界队列、总超时/空闲超时、输出字节上限、取消与超时终止进程组；
- 可选会话通道传输（`acp`）与空闲进程池；默认传输为一次性 `stream-json`；
- 管理面板：总览、账号列表、扫码登录、退出登录、启用禁用、删除、刷新模型目录与单账号测试。

不提供以下能力：

- 客户端 tools / function calling：不承接外层工具声明，也不向客户端返回 `tool_calls`；
- 视频生成、图片输入、配额查询、每日签到、邀请码等旧网页能力；
- 旧 Cookie 导入、导出、书签一键授权与旧 msToken 续期/保活；
- 宿主文件系统与终端工具注入；
- 打包官方命令行程序。

## 模型

对外模型名统一带 `doubao/` 前缀，别名由命令行模型目录中的稳定展示名生成：转小写，空格、
下划线、斜杠、冒号与中英文括号替换为连字符并压缩重复连字符。模型编号带日期后缀变化时，
稳定别名仍解析到当期编号。

常见写法：

- `doubao/deepseek-v4.1-flash`：展示名 `DeepSeek V4.1 Flash` 生成的稳定别名；
- `doubao/auto`：展示名 `Auto` 生成的稳定别名；
- 直接传当期编号（如 `person-deepseek-v4-1-flash-261017`）或展示名也可匹配；
- 请求未指定模型时使用模型目录中标记为默认的模型，没有默认模型时取第一条。

未知模型直接报错：`不支持的模型 ...：命令行模型目录中未找到`，不会静默回落默认模型。
模型目录按账号缓存（`model_cache_seconds`，默认 300 秒）；刷新失败时，如已有上次成功目录，
本次继续使用上次成功目录并记录日志。面板「刷新模型目录」会绕过缓存 TTL 逐账号强制刷新，
仍保留失败兜底。

## 登录与账号

登录采用官方命令行程序的二维码登录，**不能导入旧网页 Cookie 登录态**：

1. 面板或宿主登录入口启动 `doubao login --qr=png`，隔离到该账号的独立数据目录；
2. 插件读取 `QR_IMAGE=<路径>` 对应的 PNG，转为 data URL 返回；
3. 轮询阶段执行 `doubao auth status --verify`，登录成功后写入账号文件并返回成功；
4. 登录会话有效期 15 分钟，二维码过期或等待超时需要重新发起。

登录命令持锁切换账号期间，`auth status` 可能返回 `conflict: 正在切换账号`，插件把这种
过渡态保持为 `pending` 继续轮询，不误判为失败。

账号文件位于 `~/.antigravity_cockpit/doubao_accounts/`（或宿主凭据目录），文件名
`doubao-<8位摘要>.json`，包含以下字段：

| 字段 | 说明 |
|---|---|
| `type` / `provider` | 账号类型与 Provider 标识 |
| `auth_id` | 账号标识，登录后由用户标识摘要生成 |
| `profile_dir` | 该账号独立的命令行数据目录（Linux/macOS 通过 `XDG_DATA_HOME`，Windows 通过 `LOCALAPPDATA` 注入） |
| `user_id` | 可选的数字用户标识 |
| `auth_invalid` | 标记登录态失效、待重新扫码 |
| `label` / `disabled` | 展示标签与禁用状态 |
| `created_at` / `updated_at` | 时间戳 |

执行与登录时每账号一份独立 `profile_dir`，互不覆盖；执行还按请求创建独立空工作目录，
请求结束清理。账号缺少 `profile_dir` 或仍携带旧 `cookie_header`/`cookies` 字段时会被
拒绝（`旧 Cookie 字段不能作为命令行账号凭据` 或 `账号缺少 profile_dir，旧 Cookie 账号需重新扫码登录命令行`）。

管理动作：

- **启用 / 禁用**：禁用只影响宿主路由与插件可用账号，不删除登录数据目录；
- **退出登录**：先在该账号数据目录执行 `doubao logout`，再删除账号文件；
- **删除**：删除账号文件；不保留旧 Cookie 账号兼容路径；
- **单账号测试**：使用指定模型发起一次真实文本请求并返回结果摘要。

## 协议与请求处理

接入方式与旧版一致：调用方使用 CPA 的 base URL 与 API Key。插件声明支持三种输入与输出格式：

| 协议 | 说明 |
|---|---|
| `openai` | OpenAI Chat Completions，`POST /v1/chat/completions` |
| `claude` | Anthropic Messages 形态 |
| `openai-response` | OpenAI Responses 形态 |

- 非流式请求把消息压平为提示词写入命令行标准输入，聚合文本与思考内容后转回客户端格式；
- 流式请求把命令行事件逐行解析，文本增量与思考增量按到达顺序输出；同步收集模式在
  无宿主 `stream_id` 时返回分块列表；
- 请求状态码映射：登录失效 `401`（凭据级，账号标记待重新登录）、权限拒绝 `403`（请求级）、
  限流或容量不足 `429`（可重试，读取 `retry_after`，缺省 5 秒；队列满固定 1 秒）、
  超时 `504`、其余失败 `500`；
- 有 `reasoning_effort` 等思考配置时，插件按宿主归一档位映射到命令行 `--effort` 参数；
  `default_effort` 为空时使用模型默认档位；
- 未返回真实 token 用量时 `usage` 按字符估算。

错误与混淆边界：上述状态码按错误文本特征分类；主路径不承诺区分所有上游业务错误，
未识别形态统一映射为 `500 cli_error` 并保留原始错误文本。

## 并发、超时与资源上限

| 机制 | 默认 | 说明 |
|---|---|---|
| 单账号并发进程上限 `max_processes` | 4 | 同一账号同时运行中的命令行进程数；ACP 模式复用常驻进程，仍受同一账号上限约束 |
| 全局等待队列 `max_queue` | 16 | 并发已满时进入全局有界队列，队列满立即返回 `429` 与 `Retry-After: 1` |
| 等待被取消/超时 | 无 | 排队请求取消或超时后释放名额，不泄漏槽位 |
| 非流式超时 `timeout_seconds` | 120 秒 | 非流式总超时 |
| 流式总超时 `stream_timeout_seconds` | 600 秒 | 流式总时长上限 |
| 流式空闲超时 | 复用 `timeout_seconds` | 流式在无新事件输出时的空闲上限 |
| 输出上限 `max_output_bytes` | 4 MiB | 单次运行总输出与单行输出字节上限，超限返回 `cli_output_limit` |
| ACP 空闲回收 `idle_timeout_minutes` | 30 分钟 | 仅 `acp` 模式生效；回收闲置常驻进程 |
| ACP 预热进程数 `warm_processes` | 2 | 仅 `acp` 模式生效；不超过单账号上限 |

超时或取消时插件终止命令行程序所在进程组（先温和信号，宽限期后强制终止），并回收管道。

## 权限与隔离边界

默认 `permission_mode` 为 `ask_always`，另有 `ask_risky` 与 `always_allow` 可选。

实测边界必须如实说明：

- `ask_always` 会拒绝**工作目录之外的写入**（返回 `permission_denials`，文件未创建）；
- 它**不会拦截工作目录之外的读取**，Read 工具可读取沙箱外文件；
- ACP 权限模式 `default` 下，工作目录内 Write 工具被拒绝后，模型仍可能改用 Bash 写入；
- 因此插件不能宣称提供完整文件隔离或工作目录外读取拦截。

部署层约束：每个账号独立数据目录与独立空工作目录；不要在命令行工作目录放置敏感文件；
建议用独立低权限用户、受限容器或只读挂载隔离命令行进程，使插件配置、凭据文件与其他账号目录
对该进程不可读。出现权限拒绝请求时插件拒绝授权并映射为 `403`。

## 工具与思考内容

本版本不承接客户端外层 `tools` 声明，也不返回 `tool_calls`。实测中命令行模型会自行调用
内置文件与命令工具，插件把内部 `tool_use` / `tool_result` 事件降级为思考内容（仅保留工具名、
入参摘要不超过 200 字符、成功或失败状态），不复制工具返回内容，最终正文仍作为普通文本返回。
当前版本不支持把宿主工具通过标准输入输出协议注入命令行程序。

## 管理接口与面板

管理路由挂在 `/v0/management/plugins/doubao-provider/` 下（兼容 `/v0/resource/plugins/doubao-provider/`）：

| 方法与路径 | 说明 |
|---|---|
| `GET /overview` | 安装状态、版本、二进制路径、模型数量、传输与权限模式、账号状态汇总 |
| `GET /accounts`、`GET /status` | 账号列表与状态（`ok` / `disabled` / `expired`） |
| `POST /login/start` | 启动扫码登录，返回 `state`、登录页 `url`、二维码 `qr_image`（可选 `label`） |
| `GET /login/poll?state=` | 轮询扫码登录状态（`pending` / `success` / `error`） |
| `POST /logout` | 退出登录并删除账号（body `auth_id`） |
| `POST /delete` | 删除账号（body `auth_id`） |
| `POST /enable` / `POST /disable` | 启用或禁用账号（body `auth_id`） |
| `GET /models?auth_index=` | 列出该账号可测试的模型 |
| `POST /models/refresh` | 强制刷新全部账号模型目录，返回刷新数量与错误清单 |
| `POST /test-active` | 单账号真实文本测试（body `auth_index`、可选 `model`） |

面板资源：

- `/panel`：总览、账号卡与操作区。账号卡展示标签、用户标识、登录状态，支持启用/禁用、
  退出登录、删除与测试；操作区提供扫码登录弹窗与轮询、刷新模型目录与单账号测试；
- `/login`：扫码登录引导页；
- `/login/status`：登录页轮询状态接口（供登录桥接页免管理密钥查询）。

面板嵌在 CPA 主面板时自动读取宿主管理密钥；独立打开时支持 `?key=` 与手工输入，密钥只写入
当前标签页 `sessionStorage`。旧面板的额度积分、Cookie 导入导出、书签一键授权、续期/风控/冷却、
视频图片与签到区块及脚本入口均已删除。

## 配置项

全部配置通过宿主 `config_yaml` 下发（`PUT /v0/management/plugins/doubao-provider/config`
或宿主配置中的 `plugins.configs.doubao-provider.config_yaml`）：

| 键 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `cli_path` | 字符串 | 空 | 官方命令行程序路径；留空按常见数据目录与 `PATH` 探测 |
| `cli_workdir` | 字符串 | 空 | 一次性请求工作目录的父目录；留空使用系统临时目录，每次请求创建独立空目录并清理 |
| `permission_mode` | 枚举 | `ask_always` | `ask_always` / `ask_risky` / `always_allow` |
| `default_effort` | 字符串 | 空 | 默认推理强度；留空使用模型默认档位 |
| `max_processes` | 整数 | 4 | 单账号并发命令行进程上限 |
| `warm_processes` | 整数 | 2 | ACP 预热进程数 |
| `idle_timeout_minutes` | 整数 | 30 | ACP 进程空闲回收时长（分钟） |
| `max_queue` | 整数 | 16 | 全局等待队列上限 |
| `timeout_seconds` | 整数 | 120 | 非流式超时（秒） |
| `stream_timeout_seconds` | 整数 | 600 | 流式总超时（秒） |
| `model_cache_seconds` | 整数 | 300 | 模型目录缓存时长（秒） |
| `max_output_bytes` | 整数 | 4194304 | 单次输出字节上限 |
| `cli_transport` | 枚举 | `stream-json` | `stream-json`（默认为每次请求启动一次性进程）/ `acp`（会话通道与进程池） |

示例：

```bash
curl -X PUT https://cpa.luode.vip/v0/management/plugins/doubao-provider/config \
  -H "Authorization: Bearer YOUR_KEY" -H "Content-Type: application/json" \
  -d '{"enabled":true,"priority":20,"config_yaml":"cli_path: /usr/local/bin/doubao\nmax_processes: 4\ncli_transport: stream-json\n"}'
```

非法枚举回落默认值；`max_processes <= 0` 与 `max_queue < 0` 回落默认值并写日志。
旧版 `work_*`、`keepalive_*`、`account_*`、`rate_limit_*`、`video_*` 等配置键已删除，
存量 YAML 中保留这些键会宽松忽略，不再生效。

## 已知限制与风险

- 依赖官方命令行程序：未安装、路径错误或版本升级改变事件字段/模型编号时请求会失败；
  模型编号被隐藏为稳定别名，但事件字段变化需要按新样例补充契约；
- 官方命令行程序为专有软件，且仅支持 Linux x64/arm64、Windows x64、macOS arm64 四个平台；
- 每次请求启动一次性命令行进程有启动开销；`acp` 模式用预热进程池降低重复启动成本，
  但仍是可选灰度路径，默认 `stream-json`；
- 权限隔离不完整：`ask_always` 只拦工作目录外写入，不拦工作目录外读取，ACP 权限拒绝
  可能被 Bash 绕过，部署层必须额外隔离；
- 不承接客户端工具调用；命令行内部工具过程仅以思考摘要展示；
- 不返回真实 token 用量，使用估算值；
- 旧 Cookie 账号无法直接转为命令行登录态，需要重新扫码登录；
- 旧版 `1.5.8` 发布物与旧账号快照保留用于回滚；回滚后旧网页能力依赖旧账号文件，
  请勿在迁移验证前删除旧账号快照。

## 构建与验证

本插件为 c-shared 动态库（`import "C"`）。本地无 CGO 环境时用 shim 验证：

```bash
python3 scripts/cgo-shim-build.py doubao --timeout 900
```

局部测试示例：

```bash
cd doubao
CGO_ENABLED=1 go test -run 'TestPanel|TestACP' -count=1 ./...
CGO_ENABLED=1 go test -run 'TestCLILive|TestCLIMultiAccount' -count=1 ./...
```

真实命令行测试需设置 `DOUBAO_LIVE_TEST=1` 与 `DOUBAO_LIVE_PROFILE_DIR`，多账号测试
还需 `DOUBAO_LIVE_PROFILE_DIR_2`；未设置时按约定跳过。真实账号数据目录与凭据不得写入仓库。
