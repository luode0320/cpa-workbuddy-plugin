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

## 9. 1.5.2 补充根因：模型零调用直接编造结论

1.5.1 上线后生产实测仍能复现「一次性回复」，与第 3、8 节都不是同一个点：

1. **现象**：同一支探测脚本在「已有工具返回之后又提出新诉求」的场景里，3 次有 1 次模型一个调用都不给，直接输出一段正文并 `finish_reason=stop`。正文声称读过 `/etc/os-release`，给出的首行是 `PRETTY_NAME="Ubuntu 22.04.5 LTS"`。
2. **真实值**：服务器上 `head -1 /etc/os-release` 实际为 `PRETTY_NAME="Ubuntu 22.04 LTS"`（没有 `.5`）。该次答复是凭先验编造，不是读出来的。
3. **客户端为何会断**：该请求声明了 tools，但模型输出零 `tool_calls`、`finish_reason=stop`，插件把这段正文原样交给客户端；客户端判定本轮正常收尾，agent 循环结束，用户看到的就是「回一次就断」。
4. **与 1.5.1 的关系**：1.5.1 的规则 6 修的是「重复调用同一工具」，实测回灌后作答 3/3 正常，该假设不成立、不回退。残余缺陷是「本轮该动手却零调用」，属模型侧不遵守协议，概率性发生。
5. **顺带修掉的解析缺陷**：调用块参数里含三反引号时，正则惰性匹配 `\{.*?\}` 会在参数中间收口，整块 JSON 解不出来，被当作正文漏给客户端。改为先定位围栏，再用 `json.Decoder.InputOffset()` 精确量出一个 JSON 值的边界，参数里的花括号与反引号不再影响判定。
6. **修复（1.5.2）**：
   - 零调用兜底：三条同时成立（请求声明了工具、最后一条 user 消息之后没有工具返回、诉求带路径或动作线索）时，丢弃本轮正文并按纠正指令重发一次；第二次结果无论好坏直接采用，不再递归。
   - 异步流式在延迟窗口内扣住正文（累计超过 512 字节即放行），避免客户端提前收掉回合；正常长回答不受影响。
   - 提示词补三条：块内必须是严格 JSON、禁用模型自带的联网/搜索/代码执行能力、出现「工具返回：」之前禁止给出具体文件内容或执行结论。
7. **残留风险（如实记录）**：兜底是概率补救而非协议级保证，只覆盖「本轮该动手」的形状，不覆盖模型对纯信息性问题给出的不准确回答；判据是启发式（路径 + 动作词），含斜杠的普通问题可能多打一次请求。

## 10. 1.5.3 补充根因：额度耗尽提示被当成正文下发

1.5.2 上线后生产复测又暴露第三条「一次性回复就断」路径，与第 3、8、9 节都不是同一个点：

1. **现象**：1.5.2 复测 8 次请求里有 2 次（25%），客户端收到的正文（`finish_reason=stop`）就是上游原样返回的纯文本「近 7 天免费额度已用完，预计12月21日 21:56 恢复。开通订阅畅享更多额度。」。客户端判定本轮正常收尾，agent 循环结束。
2. **根因**：上游在 HTTP 200 流里直接回额度耗尽提示，插件不校验正文语义，把它当普通回答交付；三条共用 `runWithFailover` 的执行路径（`executor.go` 非流式、`collectStreamResponse`、`pumpCompletionStream`）原来只在 `errRun != nil` 时冷却换号，HTTP 200 不进该分支。
3. **修复（1.5.3）**：
   - 新增 `doubao/quota_text.go`：`isQuotaExhaustedText`（长度上限 120 字 + 开头语 + 「额度已用完」标记）与 `quotaFailureOf` 把提示折算为 `upstreamError{StatusCode: 402}`，复用既有 402 账号级冷却（`classifyCooldownScope`）与换号（`shouldRotate`），不新造冷却路径。
   - `runWithFailover` 成功分支前做 quota 判定，命中回调 `OnDiscard` 清掉未下发残留后走原冷却/换号/重试；`attempt > 0` 换号前同样清理上一次失败尝试残留。
   - 流式 `pumpCompletionStream` 增加 `quotaGuard`：开头连续文本命中 `quotaOpeners` 时先扣留，首字不符合前缀立即放行（不增加正常回答 TTFT），长度超上限或流结束未命中时放行，命中则丢弃并换号；`OnDiscard` 重置 `filter/completion/deferBuf/guard` 但不重置 `first`。
   - `collectStreamResponse` 的 `OnDiscard` 清空 `chunks/completion/filter/first`；`pumpCompletionStream` 回退分支补 `completion.Reset(); completion.WriteString(res.Text)` 修正用量估算。
4. **生产验收**：5 轮 15 次请求全部 HTTP 200、0 次额度提示泄漏；账号 `p6` 与 `doubao-c...` 命中后出现 `cooldown_scope=account`、`cooldown_seconds` 55→50→…→0 与 56→…→0（60s 第一档），期间请求均由其它账号成功承载。
5. **残留风险（如实记录）**：
   - 启发式判定：长度 ≤120 字且含「额度已用完」的正常回答会被保守判为额度失败并换号一次（换号后仍可正常作答）。
   - 流式只在开头连续文本命中 `quotaOpeners` 时扣留；「先正常正文再附额度提示」的形状未覆盖（未观测到）。
   - 额度命中处未加日志，本次生产验证以账号冷却态 + 客户端 0 泄漏为依据。
6. **验证**：见 `doc/5-tests/2026-12-15_002500_doubao-1.5.2至1.5.3一次性回复补全_测试记录.md`。

