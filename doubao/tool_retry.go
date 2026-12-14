package main

import (
	"encoding/json"
	"strings"
)

// 本文件实现「模型一个工具调用都没给」时的纠正重试判定。
//
// 背景：上游没有原生 Function Calling，工具调用只能靠提示词约束模型输出围栏块。
// 模型有一定概率不遵守：不写围栏块，直接给出一段看起来像结论的正文，甚至凭空编造
// 文件内容或命令输出。agent 客户端收到正文就判定本轮收尾，表现为「一次性回复就断开」。
//
// 这里在插件内补一次纠正重试，但触发条件必须精确，否则每个不需要工具的问题都会多打
// 一次上游请求（既拖慢响应，也加剧账号频控）。三条要同时成立：
//   1. 本次请求确实声明了工具；
//   2. 最后一个 user 消息之后没有出现过工具返回——那种情况「只用正文作答」才是对的；
//   3. 本轮用户诉求带有动手线索（路径或动作动词）。
// 三条成立且模型零调用时，才丢弃这次正文并追加纠正指令重发一次；其余情况行为不变。

const (
	// toolRetryHint 是纠正重试时追加到提示词末尾的指令。
	toolRetryHint = "\n\n【纠正要求】你上一条回复没有按要求输出工具调用块，而是直接给出了正文。本次只能输出一个 ```tool_call 代码块，块外不要写任何文字，不要解释、不要道歉、不要重复结论；块内必须是严格 JSON。\n"
	// toolDeferLimit 是延迟下发期间允许缓冲的正文字节数。
	//
	// 编造式回答通常只有几十个字；正文一旦超过这个量，说明模型确实在正常作答，
	// 必须立刻放行已缓冲的内容，不能为了判重试把正常的长回答也拖到流末尾。
	toolDeferLimit = 512
)

// toolActionWords 是「本轮要动手」的动作线索。
//
// 只做包含判定，不做词形分析：判错的代价只是多打一次上游请求，且第二次不再重试。
var toolActionWords = []string{
	"读取", "读一下", "读读", "查看", "看下", "看一下", "看看", "检查",
	"执行", "运行", "跑一下", "搜索", "查找", "检索", "列出", "遍历",
	"修改", "改成", "写入", "写个", "创建", "新建", "删除", "重命名",
	"安装", "编译", "构建", "测试", "修复", "实现", "添加", "提交",
	"部署", "推送", "拉取", "克隆",
}

// toolActionPaths 是「本轮要动手」的路径线索。
var toolActionPaths = []string{"/", "\\", ":\\"}

// needsToolRetry 判断本轮是否需要「零调用就重发」的兜底。
//
// 这是请求侧判定，不看模型输出：模型输出为零调用时才由调用方结合本函数决定是否重发。
// [参数] specs: 本次启用的工具清单；chat: 客户端请求。
// [返回] 是否需要对零调用做重发。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，工具调用纠正重试的触发判定。
func needsToolRetry(specs []toolCallSpec, chat *chatRequest) bool {
	if len(specs) == 0 || chat == nil {
		return false
	}
	return latestTurnNeedsTool(chat.Messages)
}

// latestTurnNeedsTool 判断最后一个 user 消息之后是否还没有工具返回。
//
// 已经出现过工具返回时，「基于结果直接作答」才是正确行为，此时模型零调用不能被判成
// 违规，否则每一轮正式收尾都会被重发一次，配额与延迟都会翻倍。
// [参数] raw: OpenAI messages 数组原文。
// [返回] 本轮是否还需要动手。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，排除「回灌工具结果后作答」的正式路径。
func latestTurnNeedsTool(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var msgs []chatMessage
	if json.Unmarshal(raw, &msgs) != nil {
		return false
	}
	// 1. 从末尾往前找最后一个 user 消息：中途先遇到工具返回，说明本轮工具已经执行过。
	for i := len(msgs) - 1; i >= 0; i-- {
		switch strings.ToLower(strings.TrimSpace(msgs[i].Role)) {
		case "tool":
			return false
		case "user":
			return looksActionable(msgs[i].text())
		}
	}
	return false
}

// looksActionable 判断一段用户文本是否带有动手线索。
// [参数] text: 用户消息文本。
// [返回] 是否带路径或动作线索。
// 最近修改时间：2026-12-14 22:57:00；改动原因：新增，避免对纯信息性问题也重发。
func looksActionable(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, word := range toolActionWords {
		if strings.Contains(trimmed, word) {
			return true
		}
	}
	for _, mark := range toolActionPaths {
		if strings.Contains(trimmed, mark) {
			return true
		}
	}
	return false
}
