# doubao 忽略 tools 导致 agent 回合「回一次就断」根因定位

- 记录时间：2026-12-14 23:45
- 影响插件：doubao-provider 1.4.3（生产）
- 修复版本：doubao-provider 1.5.0（工具调用桥接）+ 1.5.1（多轮打转修复）
- 用户原话：「doubao一次性就回复了导致只要路由到doubao的请求都会断开, 因为doubao的回答会结束本次对话, 这是一个几乎无法使用的问题, 必须解决」

## 1. 现象

凡是把 agent 客户端（Codex 系走 `/v1/responses`、OpenAI 兼容客户端走 `/v1/chat/completions`）的请求路由到 doubao-provider，模型回一段文本后客户端就认为这一轮已经答完，工具从未被真正执行，多轮任务在第一步就中断。表现为「回复一次，对话结束」。

## 2. 先排除的三个假设（都有真实证据）

在**生产代理**上对 `127.0.0.1:8317` 做真实流式复测，逐项排除：

| 假设 | 复测方式 | 结果 | 结论 |
| --- | --- | --- | --- |
| 流式收尾有缺陷（重复 completed / 不关闭） | `/v1/responses` 单轮 SSE | `response.created:1, in_progress:1, output_item.added:1, content_part.added:1, output_text.delta:12, output_text.done:1, content_part.done:1, output_item.done:1, completed:1, <CLOSE>:1` | 排除：收尾干净、无重复、正常关闭 |
| 续接点失效导致无法多轮 | 次轮带 `metadata{conversation_id,section_id,message_index}` 续接 | 首轮给出 `conversation_id=38460436448465410 / section_id=38460436448465666 / message_index=1`，次轮 200 且正常出字收尾 | 排除：续接可用 |
| 上游不支持多轮 | 同上 | 正常 | 排除 |

## 3. 根因证据

**带 `tools` 的 `/v1/responses` 请求：返回纯文本，`function_call` / `tool_call` 出现次数为 0，随后正常 `response.completed`。**

代码侧逐条对上：

1. `doubao/executor.go` 的 `chatRequest` 原本**没有 `Tools` 字段**，请求里的 `tools` 在反序列化时就被丢弃。
2. 全仓 grep `tool_calls|function_call|tools` 在 `doubao/*.go` **零命中**（当时仅 `README.md:218` 一行说明「豆包客户端协议不支持 Function Calling，`tools` 参数会被忽略」）。
3. `doubao/convert.go:69 buildPrompt` 只把 `role: tool` 折成「工具返回：…」文本，模型侧没有任何工具概念。
4. 因此模型永远只会回文本。对 agent 客户端而言「assistant 没有再发起 tool_call」= 本轮任务完成，回合立即结束。

**这正是「一次性回复就结束会话」的完整解释**：不是断流、不是超时、不是续接丢失，而是插件把客户端的工具能力整条链路吞掉了。

## 4. 上游可行性（决定方案的前提）

豆包网页端协议确实没有原生 Function Calling，但**提示词协议可行**，两次实验验证：

- 向 `/v1/chat/completions` 注入工具协议提示词，豆包稳定输出语言标记为 `tool_call` 的围栏块，两次用例（杭州/北京）参数均正确。
- 稳健性：强化「禁止猜测/编造/声称已执行」条款后复测——单工具 → `read_file`、多工具 → `read_file`、闲聊 → 不调用、代码检索 → `search_code`。初版注入未加该条款时模型会假执行（自称已查看 `/tmp/a.txt` 并编造结论），该条款是必需品而非润色。
- 流式增量会把围栏切成 `'```'`、`'tool'`、`'_call'` 等碎片，拼接后完整 → 模型行为正确，是过滤器必须容忍分片。

SDK（CLIProxyAPI v8.1.5）能力核实：翻译器对 `delta.tool_calls` 会产出 `response.output_item.added(type=function_call)`、`response.function_call_arguments.delta`、`response.function_call_arguments.done`、`response.output_item.done`，且 `finish_reason` 为 `tool_calls` 或 `stop` 都按显式工具结束处理。→ 插件只需产出标准 OpenAI 帧，Responses 事件由 SDK 生成。

## 5. 修复方案（1.5.0）

工具调用桥接，不依赖上游原生能力：

1. **请求侧**：`chatRequest` 增加 `Tools` / `ToolChoice`；`toolSpecsForRequest` 决定是否启用（带 `tools` + 非视频 + `tool_choice != none`）。
2. **提示词侧**：`toolPromptSection` 注入工具清单、参数 JSON Schema、判断规则与围栏格式，追加在提示词最末（recency 最强）。
3. **响应侧**：`parseToolCalls` 解析围栏块（多块、裸 JSON 容错，普通 `json` 代码块不误判）；非流式改写 `choices[].message.tool_calls` + `finish_reason=tool_calls`；流式产出 `delta.tool_calls` 增量帧与 `finish_reason=tool_calls` 终止帧。
4. **流式过滤器**（本轮修的第二处缺陷）：早期实现「首字符不是围栏就彻底放行」，而模型经常先说话再调用，导致调用块整段漏成正文、客户端仍收不到工具调用。现改为始终保留尾部围栏前缀（0~2 字节）、跨增量识别围栏并比对 `tool_call` 标记，比对不上立即放行（普通代码块只多等一个增量）。

## 6. 影响面

- 只在请求带 `tools` 时介入：不带 `tools` 的普通聊天、视频形态、`tool_choice=none` 全部维持原行为，提示词与首字延迟不变。
- 上游协议、签名、账号态、续接点均未改动。

## 7. 验证

见 `doc/5-tests/2026-12-15_003000_doubao-1.5.0至1.5.1工具调用桥接_测试记录.md`。

## 8. 1.5.1 补充根因：助手工具调用记录被丢弃

1.5.0 上线后生产实测又暴露第二段缺陷，与第 3 节不是同一个点：

1. **现象**：`/v1/responses` 第一轮能正常产出 `function_call`，客户端回灌 `function_call_output` 之后模型又调用同一个工具、始终不给正文，agent 侧表现为回合打转。
2. **根因**：助手那条发起调用的消息只有 `tool_calls`、没有 `content`，而 `convert.go` 的 `buildPrompt` 在正文为空时整条 `continue` 丢弃。模型读到的历史里只剩「用户提问」与「工具返回：…」，它不记得自己调用过工具，再叠加注入规则「涉及读文件就必须调用工具」，于是重复调用。
3. **复刻证据**：Responses 第二轮翻译后 messages 为 [user, assistant(tool_calls), tool(db-prod-01)]，折叠出的提示词却只有「用户：…」与「用户：工具返回：db-prod-01」，没有助手调用行。
4. **修复**：`buildPrompt` 把调用记录折成「助手：调用工具 read_file({...})」并保持在工具返回之前；`toolPromptSection` 补第 6 条「已有工具返回就必须基于结果作答，禁止重复调用同一个工具」。
5. **闭环证据**：修复后同一脚本第二轮 `function_call` 由 3 处降为 0 处、正文正常带出工具结果；Chat 多轮与 8 工具场景同样通过。
