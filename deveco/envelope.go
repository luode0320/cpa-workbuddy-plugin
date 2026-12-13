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
	// HTTPStatus 是上游真实状态码，供宿主判断该失败是否值得轮换凭据。
	//
	// 缺省时宿主按 500 处理，会把请求体的错（如 400）也轮换一遍账号，
	// 于是同一个错误被重试 6 次、每次都等满一轮超时。
	HTTPStatus int `json:"http_status,omitempty"`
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
// [参数] code 错误码；message 错误正文；httpStatus 上游真实状态码，0 表示不携带。
// [返回] []byte 回包字节。
// 最近修改时间：2026-12-13 04:10:00；改动原因：新增插件 RPC 回包封装。
// 2026-12-14 02:55:00；改动原因：错误回包补 http_status，宿主据此决定是否轮换凭据。
func errorEnvelope(code, message string, httpStatus ...int) []byte {
	status := 0
	if len(httpStatus) > 0 {
		status = httpStatus[0]
	}
	raw, err := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message, HTTPStatus: status}})
	if err != nil {
		return []byte(`{"ok":false,"error":{"code":"encode_error","message":"envelope encode failed"}}`)
	}
	return raw
}
