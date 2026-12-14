package main

import (
	"net/http"
	"strings"
	"unicode/utf8"
)

// 本文件实现「上游以 HTTP 200 纯文本回额度耗尽提示」的识别。
//
// 背景：账号免费额度用尽时，上游不一定回错误帧，而是把「近 7 天免费额度已用完……
// 开通订阅畅享更多额度。」当成普通回答正文返回（HTTP 200、finish_reason=stop）。
// 插件若不识别，就会把这段提示原样交给客户端，客户端当成正常答复收尾 —— 同样表现为
// 「一次性回复就断开」，而且既不冷却该账号也不换号，后续请求继续打到同一个空号上。

const (
	// quotaTextMarker 是额度耗尽提示的判定关键词。
	quotaTextMarker = "额度已用完"
	// quotaTextMaxLen 是额度耗尽提示的字数上限。
	//
	// 生产实测提示约 42 字；正常回答里出现「额度已用完」这类字眼时往往带完整上下文，
	// 篇幅远大于此。用长度上限把「短提示」与「正常长回答」分开，避免误伤。
	quotaTextMaxLen = 120
)

// quotaOpeners 是额度耗尽提示可能出现的开头片段。
//
// 流式路径要在正文下发前判断「这段开头还可能长成额度提示」，命中时先扣住后续正文；
// 前缀一偏离这些开头（例如「好」「我」「```」），立刻放行，正常回答的首字延迟不受影响。
var quotaOpeners = []string{
	"近 ", "近7", "近30", "近1", "近3",
	"免费额度", "额度已用完", "今日额度", "本月额度", "当前额度",
}

// isQuotaExhaustedText 判断一段上游正文是不是额度耗尽提示。
// [参数] text: 上游返回的正文。
// [返回] 是额度耗尽提示时返回 true。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增，识别 HTTP 200 纯文本形式的额度耗尽提示。
func isQuotaExhaustedText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if utf8.RuneCountInString(trimmed) > quotaTextMaxLen {
		return false
	}
	return strings.Contains(trimmed, quotaTextMarker)
}

// quotaFailureOf 把一次「看起来成功」的上游响应判成失败。
//
// 折算成 402 是为了复用既有的失败分类：classifyCooldownScope 把 402 归为账号级冷却，
// shouldRotate 对 402 返回 true，于是该账号进冷却、同请求换到下一个健康账号重试。
// [参数] res: 上游聚合结果。
// [返回] 额度耗尽时返回 402 上游错误；否则返回 nil。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增，让纯文本额度提示走失败/冷却/换号路径。
func quotaFailureOf(res *completionResult) error {
	if res == nil || !isQuotaExhaustedText(res.Text) {
		return nil
	}
	return &upstreamError{
		StatusCode: http.StatusPaymentRequired,
		Message:    "当前账号的豆包免费额度已用完：" + strings.TrimSpace(res.Text),
	}
}

// quotaGuard 在流式路径扣住「可能是额度耗尽提示」的正文前缀。
//
// 只有开头命中 quotaOpeners 时才扣留；正常回答的首字不匹配任何开头，直接放行，
// 不增加首字延迟。扣留期间若字数超过上限或前缀偏离，立刻把已扣文本整体放行并退出扣留。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增，避免额度提示先发给客户端才发现。
type quotaGuard struct {
	// holding 表示当前仍处于扣留观察态。
	holding bool
	// buf 是扣留中的正文。
	buf strings.Builder
}

// newQuotaGuard 创建一个处于扣留观察态的守卫。
// [参数] 无。
// [返回] 守卫实例。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增。
func newQuotaGuard() *quotaGuard {
	return &quotaGuard{holding: true}
}

// push 接收一段增量文本，返回当前可以下发的文本；仍处于扣留观察时返回空串。
// [参数] delta: 上游增量文本。
// [返回] 可下发文本。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增。
func (g *quotaGuard) push(delta string) string {
	if g == nil || !g.holding {
		return delta
	}
	g.buf.WriteString(delta)
	if g.couldBeQuota() {
		return ""
	}
	return g.release()
}

// couldBeQuota 判断已扣留文本是否仍可能是额度耗尽提示。
// [参数] 无。
// [返回] 仍可能时返回 true。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增。
func (g *quotaGuard) couldBeQuota() bool {
	text := strings.TrimSpace(g.buf.String())
	if text == "" {
		return true
	}
	if utf8.RuneCountInString(text) > quotaTextMaxLen {
		return false
	}
	if strings.Contains(text, quotaTextMarker) {
		return true
	}
	for _, opener := range quotaOpeners {
		if strings.HasPrefix(text, opener) || strings.HasPrefix(opener, text) {
			return true
		}
	}
	return false
}

// release 结束扣留并返回尚未下发的文本。
// [参数] 无。
// [返回] 未下发文本；已退出扣留时返回空串。
// 最近修改时间：2026-12-15 01:20:00；改动原因：新增，流结束时放行被扣正文。
func (g *quotaGuard) release() string {
	if g == nil || !g.holding {
		return ""
	}
	g.holding = false
	out := g.buf.String()
	g.buf.Reset()
	return out
}
