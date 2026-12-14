package main

import "errors"

var (
	// errNoStreamID 表示调用方没有拿到宿主流 id。
	errNoStreamID = errors.New("no stream id")
	// errHostReturnedNotOK 表示宿主回包不是成功态。
	errHostReturnedNotOK = errors.New("host returned not-ok")
	// errUpstreamEmptyStream 表示上游把流正常关掉了，但一帧输出都没有。
	//
	// 文案与宿主 sdk/cliproxy/auth/conductor_stream.go 的 empty_stream 一致，
	// 便于日志对齐：宿主在「流关闭且零 bootstrap payload」时产生同一条判定。
	// 文案刻意不含任何冷却关键词（model / token / timeout / eof 等），
	// 否则 recordExecutorOutcome 会把这类网关级故障冻成账号级或模型级冷却。
	errUpstreamEmptyStream = errors.New("upstream stream closed before first payload")
)
