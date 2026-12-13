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

// scanStreamFrames 读取一条 SSE 流并返回可直接转发的分片。
//
// [参数] stream 上游流。
// [返回] []string：分片正文。
// 最近修改时间：2026-12-13 05:25:00；改动原因：新增 SSE 分帧读取。
//
// 上游实测是 5 个 data 块加一个 [DONE]；这里按 data: 前缀取正文，
// 并丢掉空值 delta 字段，避免严格 OpenAI 客户端拒绝。
func scanStreamFrames(stream interface{ Read([]byte) (int, error) }) []string {
	frames := make([]string, 0, 16)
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
			frames = append(frames, errorFrame(err))
			continue
		}
		cleaned := cleanChunkJSON(payload)
		if cleaned == "" {
			continue
		}
		frames = append(frames, "data: "+cleaned+"\n\n")
	}
	return frames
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
