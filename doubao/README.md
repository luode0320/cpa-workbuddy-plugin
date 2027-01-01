# doubao-provider

豆包（Doubao）Provider 插件：插件内置 Passport 扫码登录并直连豆包 CLI 账号模型接口，
把豆包账号的文本对话能力封装为 CPA 的 OpenAI 兼容 Provider，不依赖部署环境安装官方命令行程序。

3.0.0 是破坏性升级：2.0.0 的命令行子进程方案在生产容器缺少官方 `doubao` 可执行文件时无法完成
扫码登录与推理，现改为插件进程内直接调用豆包 passport 与 `/chat/completion` 接口。旧版的视频生成、
图片输入、配额查询、每日签到、Cookie 导入导出、腾讯文档书签授权、msToken 续期与保活、账号调度器
能力保持下线。

> 仍在依赖旧版视频等能力的部署，请停留在 `1.5.8`，不要升级到 `3.0.0`。

## 能力范围

- 文本对话：OpenAI Chat Completions、Anthropic Claude、OpenAI Responses 三种协议入口；
- 非流式与流式输出，思考内容按各协议字段输出；
- 多账号池：账号由宿主选号并路由，每个账号保留独立设备参数与模型目录缓存；
- 模型目录：调用 `brief_list` 并按 `menu_conf_v2` 解析模式、默认模型与推理档位，按稳定展示名生成 `doubao/` 别名；
- 扫码登录：插件直接调用 passport 获取二维码并轮询，支持 `2046` 短信二次验证、二维码过期与取消状态；
- 超时与输出字节上限；
- 管理面板：总览、账号列表、扫码登录（含二次验证）、启用禁用、删除、退出登录、刷新模型目录与单账号测试。

不提供以下能力：

- 客户端 tools / function calling：不承接外层工具声明，也不向客户端返回 `tool_calls`；
- 视频生成、图片输入、配额查询、每日签到、邀请码等旧网页能力；
- 旧 Cookie 导入、导出、书签一键授权与旧 msToken 续期/保活；
- 宿主文件系统与终端工具注入；
- 打包或要求部署官方命令行程序。

## 协议与请求处理

接入方式与旧版一致：调用方使用 CPA 的 base URL 与 API Key。插件声明支持三种输入与输出格式：

| 协议 | 说明 |
|---|---|
| `openai` | OpenAI Chat Completions，`POST /v1/chat/completions` |
| `claude` | Anthropic Messages 形态 |
| `openai-response` | OpenAI Responses 形态 |

- 请求参数对齐官方豆包 CLI 2.42.1：`aid=1072024`、`pkg_type=inhouse_version`、`device_platform=web`、
  `doubao_device_platform=desktop`、`pc_version=2.42.1`、`runtime_version=3.51.0`、`fp=verify_<device_id>`、
  `agent_mode=2`（Chat 模式，避免服务端启用云沙箱工具循环）；请求头带 `Agw-Js-Conv: str` 与 CLI UA；
- 非流式请求聚合 SSE 文本与思考内容后转回客户端格式；流式请求按到达顺序输出文本增量与思考增量，
  终止帧携带 `usage` 估算值，无宿主 `stream_id` 时返回分块列表；
- SSE 解析支持 `SSE_ACK`、`STREAM_CHUNK` 的 `patch_op`、`block_type` `10000` 正文、`10040` 思考切换、
  `10101` loading、`10024` 工具、`10025` 搜索、`STREAM_ERROR`、`gateway-error`、`SSE_REPLY_END`；
- 请求状态码映射：登录失效 `401`（凭据级，账号落盘待重新登录标记）、权限或风控验证 `403`（请求级）、
  限流或容量不足 `429`（可重试，读取上游 `Retry-After`，缺省 5 秒）、超时 `504`、其余失败 `5xx`
  并保留上游错误文本；
- 识别登录失效业务码（`710012001`、`710012006`、`710012020`、`712012001`、`710022013`、`710022022`）、
  限流业务码（`710022004`、`710012007`）、权限拒绝业务码、响应头 `x-tt-flow-login` / `x-tt-agw-login` 为 `0`、
  以及 `STREAM_ERROR` 中 `shark_admin` 风控验证；
- 推理档位：优先取客户端 `reasoning_effort`，其次配置 `default_effort`，再回落到模型默认档位，
  最终映射为接口数字档位（`none` 至 `max` 对应 `1` 至 `7`）。

## 模型

对外模型名统一带 `doubao/` 前缀，别名由模型目录的稳定展示名生成：转小写，空格、下划线、斜杠、
冒号与中英文括号替换为连字符并压缩重复连字符，保留点号。模型编号带日期后缀变化时，稳定别名仍解析到当期编号。

常见写法：

- `doubao/deepseek-v4.1-flash`：展示名 `DeepSeek V4.1 Flash` 生成的稳定别名；
- `doubao/auto`：展示名 `Auto` 生成的稳定别名；
- 直接传当期编号（如 `person-deepseek-v4-1-flash-261017`）或展示名也可匹配；
- 请求未指定模型时使用目录中标记为默认的模型，没有默认模型时取第一条。

未知模型直接报错：`不支持的模型 ...：豆包模型目录中未找到`，不会静默回落默认模型。
模型目录按账号缓存（`model_cache_seconds`，默认 300 秒）；刷新失败时，如已有上次成功目录，
本次继续使用上次成功目录并记录日志。面板「刷新模型目录」会绕过缓存逐账号强制刷新。

## 登录与账号

登录采用插件内置的官方 CLI 风格 passport 扫码流程，不启动任何子进程：

1. 面板或宿主登录入口请求 `/passport/web/get_qrcode/`，参数为 `aid=1072024`、`device_platform=desktop`、
   `passport_jssdk_version=5.4.1`、`passport_jssdk_type=lite`、`did`/`device_id`/`iid`、`version_code=2.42.1`、
   `next` 以及 `ts`/`sign`/`qs` 签名；请求头带 `x-tt-passport-aid-sign`、`x-tt-passport-trace-id` 与 CLI UA，
   获取二维码与 `token`；
2. 轮询 `/passport/web/check_qrconnect/` 返回 `new`、`scanned`、`expired`、`confirmed` 或错误码；获取二维码与轮询阶段
   不携带 Cookie（回传 `passport_csrf_token` 会被判非法请求 `2035`）；
3. 账号触发 `2046` 风控二次验证时，面板或登录页展示脱敏手机号与验证方式，调用 `/passport/web/send_code/`
   发送验证码、`/passport/web/validate_code/` 校验后复用已签名参数重发轮询；
4. 确认登录后跟随 `redirect_url` 收集 `sessionid` 等 Set-Cookie，跳过 `passport_csrf_token`，
   通过 `/passport/account/info/v2/` 补充身份信息，写入账号文件；
5. 登录会话在内存中保留 15 分钟，二维码按服务端 `expire_time` 判定过期，过期或错误后需要重新发起。

账号文件位于 `~/.antigravity_cockpit/doubao_accounts/`（或宿主凭据目录），文件名
`doubao-<8位摘要>.json`。账号标识优先由 `sec_user_id` 的 SHA-256 前 8 字节生成，无法获取时回落到
`sessionid` 哈希；同一豆包账号重新扫码会更新原账号文件。

| 字段 | 说明 |
|---|---|
| `type` / `provider` | 账号类型与 Provider 标识 |
| `auth_id` | 账号标识 |
| `cookie_header` | 主站业务接口与身份探测使用的登录 Cookie |
| `sec_user_id` / `user_id` / `screen_name` / `mobile` | 账号身份信息 |
| `device_id` / `web_id` / `fp` / `iid` | 请求指纹与登录设备参数 |
| `bot_id` | 默认助手 ID |
| `auth_invalid` | 标记登录态失效、待重新扫码 |
| `label` / `disabled` | 展示标签与禁用状态 |
| `created_at` / `updated_at` | 时间戳 |

旧版 `1.5.8` 与 `2.0.0` 的账号文件只要包含带 `sessionid` 的 `cookie_header` 即可被直接读取；
旧字段 `cookies`、`ms_token`、`s_v_web_id` 等保留在结构里以便回滚旧版本时不破坏账号文件。
账号缺少有效 `sessionid` 时会在请求前或账号解析时返回明确错误。

管理动作：

- **启用 / 禁用**：禁用只影响宿主路由与插件可用账号，不删除账号文件；
- **退出登录**：删除该账号文件；
- **删除**：删除账号文件；
- **单账号测试**：使用指定模型发起一次真实文本请求并返回结果摘要。

## 管理接口与面板

管理路由挂在 `/v0/management/plugins/doubao-provider/` 下（兼容 `/v0/resource/plugins/doubao-provider/`）：

| 方法与路径 | 说明 |
|---|---|
| `GET /overview` | 运行模式、版本、默认推理强度、模型数量与账号状态汇总 |
| `GET /accounts`、`GET /status` | 账号列表与状态（`ok` / `disabled` / `expired`） |
| `POST /login/start` | 启动插件内置扫码登录，返回 `state`、登录页 `url`、二维码 `qr_image`（可选 `label`） |
| `GET /login/poll?state=` | 轮询扫码登录状态（`pending` / `verification_required` / `success` / `error`） |
| `POST /login/send-code` | 发送二次验证短信验证码（body `state`） |
| `POST /login/verify-code` | 提交二次验证短信验证码（body `state`、`code`） |
| `POST /logout` | 删除账号文件（body `auth_id`） |
| `POST /delete` | 删除账号（body `auth_id`） |
| `POST /enable` / `POST /disable` | 启用或禁用账号（body `auth_id`） |
| `GET /models?auth_index=` | 刷新并列出该账号可测试的模型 |
| `POST /models/refresh` | 强制刷新全部账号模型目录，返回刷新数量与错误清单 |
| `POST /test-active` | 单账号真实文本测试（body `auth_index`、可选 `model`） |

面板资源：

- `/panel`：总览、账号卡与操作区。账号卡展示标签、用户标识、登录状态，支持启用/禁用、
  退出登录、删除与测试；操作区提供扫码登录弹窗（含二次验证）、刷新模型目录与单账号测试；
- `/login`：扫码登录引导页，支持二维码展示、状态轮询与短信二次验证；
- `/login/status`、`/login/send-code`、`/login/verify-code`：登录页使用的免管理密钥接口。

面板嵌在 CPA 主面板时自动读取宿主管理密钥；独立打开时支持 `?key=` 与手工输入，密钥只写入
当前标签页 `sessionStorage`。旧面板的额度积分、Cookie 导入导出、书签一键授权、续期/风控/冷却、
视频图片与签到区块及脚本入口均已删除。

## 配置项

全部配置通过宿主 `config_yaml` 下发（`PUT /v0/management/plugins/doubao-provider/config`
或宿主配置中的 `plugins.configs.doubao-provider.config_yaml`）：

| 键 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `default_effort` | 字符串 | 空 | 默认推理强度（none/minimal/low/medium/high/xhigh/max）；留空使用模型默认档位 |
| `timeout_seconds` | 整数 | 120 | 非流式请求超时（秒） |
| `stream_timeout_seconds` | 整数 | 600 | 流式请求总超时（秒） |
| `model_cache_seconds` | 整数 | 300 | 模型目录缓存时长（秒） |
| `max_output_bytes` | 整数 | 4194304 | 单次输出字节上限 |

示例：

```bash
curl -X PUT https://cpa.luode.vip/v0/management/plugins/doubao-provider/config \
  -H "Authorization: Bearer YOUR_KEY" -H "Content-Type: application/json" \
  -d '{"enabled":true,"priority":20,"config_yaml":"default_effort: high\ntimeout_seconds: 120\nstream_timeout_seconds: 600\n"}'
```

非法 `default_effort` 回落为空（模型默认档位）并写日志。旧版 `cli_path`、`cli_workdir`、`permission_mode`、
`max_processes`、`warm_processes`、`idle_timeout_minutes`、`max_queue`、`cli_transport`、`work_*`、
`keepalive_*`、`account_*`、`rate_limit_*`、`video_*` 等配置键已删除，存量 YAML 中保留这些键会宽松忽略，不再生效。

## 已知限制与风险

- 直连接口是官方豆包 CLI 的内部接口，可能随官方版本变化；本版按 CLI `2.42.1` 参数对齐；
- 本地开发环境可能无法访问豆包域名，真实上游请求需在生产或可访问环境验收；
- `2046` 二次验证依赖账号风控触发，已验证状态机与短信发送/校验流程，正常扫码通常不会触发；
- 旧 Cookie 账号可能被直连接口判定登录失效，届时账号会标记待重新登录，需要在面板重新扫码登录；
- 不承接客户端工具调用，思考内容按上游 10040/10000 块分流展示；
- 上游不返回真实 token 用量，`usage` 使用字符估算并标记估算值；
- 旧版 `1.5.8` 与 `2.0.0` 的发布物与账号字段保留用于回滚，请勿在验证前删除旧账号快照。

## 构建与验证

本插件为 c-shared 动态库（`import "C"`）。本地无 CGO 环境时用 shim 验证：

```bash
python3 scripts/cgo-shim-build.py doubao --timeout 900
```

局部测试示例：

```bash
cd doubao
CGO_ENABLED=1 go test -run 'TestLogin|TestExecutorDirect|TestDirect|TestPanel' -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./...
```

单元测试使用本进程假 passport 与假豆包站点服务覆盖扫码登录、二次验证、模型解析、请求体、
SSE 流式解析、三种协议执行器与管理路由；真实链路通过生产部署后的管理接口与真实文本请求验收，
真实账号 Cookie 与凭据不得写入仓库。
