package main

import "encoding/json"

// envelope 是插件与宿主之间 RPC 的统一回包形态。
type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

// envelopeError 是失败回包的错误体。
type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// okEnvelope 把结果包装成成功回包。
//
// [参数] v 结果对象。
// [返回] []byte 回包字节；error 序列化失败原因。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增插件 RPC 回包封装。
func okEnvelope(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

// errorEnvelope 构造失败回包。构造本身不会失败，序列化失败时返回静态兜底。
//
// [参数] code 错误码；message 错误正文。
// [返回] []byte 回包字节。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增插件 RPC 回包封装。
func errorEnvelope(code, message string) []byte {
	raw, err := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	if err != nil {
		return []byte(`{"ok":false,"error":{"code":"encode_error","message":"envelope encode failed"}}`)
	}
	return raw
}
