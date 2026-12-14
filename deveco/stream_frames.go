package main

import (
	"bufio"
	"encoding/json"
	"strings"
)

// SSE 分帧与清洗相关的函数。
//
// 拆成独立文件是为了把 stream.go 的行数压到 200 行以内：
// 分帧与清洗只关心上游流的字节形态，
// 与凑卡转发、槽位释放不同类。
//
// 最近修改时间：2026-12-14 00:05:00；改动原因：拆分流式分帧逻辑。
// 2026-12-14 17:40:00；改动原因：新增逐帧回调版本，消除首帧缓冲。

// scanStreamFrames 读取一条 SSE 流并返回可直接转发的分片。
//
// [参数] stream 上游流。
// [返回] []string：分片正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增 SSE 分帧读取。
// 2026-12-14 17:40:00；改动原因：改为逐帧回调实现，消除首帧缓冲。
//
// 上游实测是 5 个 data 块加一个 [DONE]；这里按 data: 前缀取正文，
// 并丢掉空值 delta 字段，避免严格 OpenAI 客户端拒绝。
//
// 本函数只用于「宿主不持有流 id」的同步收集路径：
// 那条路径本来就必须收齐全部分片才能返回，不存在首帧可提前的问题。
// 持有流 id 的异步路径必须走 streamFrames。
func scanStreamFrames(stream interface{ Read([]byte) (int, error) }) []string {
	frames := make([]string, 0, 16)
	// 同步收集路径本就需要收齐全部分片，读取错误由调用方按空结果处理。
	_ = streamFrames(stream, func(frame string) bool {
		frames = append(frames, frame)
		return true
	})
	return frames
}

// streamFrames 读取一条 SSE 流，每读到一帧就立刻回调。
//
// [参数] stream 上游流；emit 分片回调，返回 false 时停止读取。
// [返回] error：上游流读取错误；流被正常终止或回调主动停止时为空。
// 最近修改时间：2026-12-14 17:40:00；改动原因：新增逐帧回调，消除首帧缓冲。
// 2026-12-14 17:35:00；改动原因：返回读取错误，截断流不再被当作成功。
//
// 这是修复首字延时（TTFT）的关键：旧实现先把整条上游流读完、
// 再逐帧转发，宿主只能在全部生成结束后才拿到第一帧，
// 于是 TTFT 与总耗时几乎相等（生产实测 225 条成功请求的
// ttft/latency 比值 100% >= 0.97，p50 为 0.9987）。
// 改为读到即回调后，上游吐第一帧就转发给客户端，首字延时回到真实值。
//
// 终止契约与 scanStreamFrames 一致：
// event: done 与 data: [DONE] 都必须立即停止读取，
// 否则会死等在 Keep-Alive 空闲连接上直到上游超时。
//
// 返回值契约：上游流读取出错（连接被切断、超时、io.ErrUnexpectedEOF）
// 必须原样返回，不能吞掉。吞掉的后果是「上游只吐了一半就断了」
// 被记成一次成功请求：客户端拿到半截答案、用量面板记成成功、
// 模型级冷却也不触发，下一轮继续打同一个已经坏掉的上游。
func streamFrames(stream interface{ Read([]byte) (int, error) }, emit func(frame string) bool) error {
	if emit == nil {
		return nil
	}
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			// event: done 与 data: [DONE] 同为终止信号，必须立即退出读取循环，
			// 否则会死等在 Keep-Alive 空闲连接上直到上游超时。
			if strings.Contains(strings.ToLower(line), "done") {
				break
			}
			continue
		}
		payload := stripDataPrefix(line)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		if err := decodeStreamError(payload); err != nil {
			if !emit(errorFrame(err)) {
				return nil
			}
			continue
		}
		cleaned := cleanChunkJSON(payload)
		if cleaned == "" {
			continue
		}
		if !emit("data: "+cleaned+"\n\n") {
			return nil
		}
	}
	// 扫描器出错说明上游流没有正常结束（连接被切断、超时或半截 EOF）。
	// 这里必须把错误交回去，调用方才能把这次请求记成失败。
	return scanner.Err()
}

// stripDataPrefix 去掉 SSE 的 data: 前缀。
//
// [参数] s 原始行。
// [返回] string：正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增 SSE 前缀处理。
func stripDataPrefix(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "data:") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "data:"))
	}
	return s
}

// cleanChunkJSON 丢掉空值字段，避免严格客户端拒绝。
//
// [参数] s 一帧正文。
// [返回] string：清洗后的正文；无法解析时原样返回。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式分帧清洗。
func cleanChunkJSON(s string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) != nil {
		return s
	}
	for _, key := range []string{"usage", "service_tier"} {
		if value, ok := obj[key]; ok && value == nil {
			delete(obj, key)
		}
	}
	choices, ok := obj["choices"].([]any)
	if !ok {
		return s
	}
	for _, item := range choices {
		choice, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		delta, isDelta := choice["delta"].(map[string]any)
		if !isDelta {
			continue
		}
		for key, value := range delta {
			if isEmptyValue(value) {
				delete(delta, key)
			}
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return s
	}
	return string(out)
}

// errorFrame 把上游业务错误包成一帧 SSE 错误。
//
// [参数] err 上游错误。
// [返回] string：SSE 帧正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增流式错误帧构造。
func errorFrame(err error) string {
	payload, marshalErr := json.Marshal(map[string]any{
		"error": map[string]any{"message": err.Error()},
	})
	if marshalErr != nil {
		return "data: {}\n\n"
	}
	return "data: " + string(payload) + "\n\n"
}
