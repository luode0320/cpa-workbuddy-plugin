// panel.go 提供shangtang面板的静态 HTML 资源服务。
// 面板 HTML 经 go:embed 打包进插件二进制，由 servePanel 以统一的内容类型与禁用缓存头输出，
// 并经 panelResourceResponse 适配为宿主公开 RPC 的 pluginapi.ManagementResponse。
package main

import (
	_ "embed"
	"net/http"
	"net/url"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	// panelContentType 是面板资源的响应内容类型。
	panelContentType = "text/html; charset=utf-8"
	// panelCacheControl 禁止宿主或浏览器缓存面板资源，保证更新后立即生效。
	panelCacheControl = "no-store"
	// panelResourcePath 是面板资源在宿主资源路由中的子路径。
	panelResourcePath = "/panel"
	// panelAPIBase 是面板脚本访问管理 API 的基址，与插件 id 保持一致。
	panelAPIBase = "/v0/management/plugins/" + providerName
)

// panelHTML 是内嵌的面板 HTML 原文。
//
//go:embed panel.html
var panelHTML []byte

// panelResponseWriter 捕获 servePanel 写出的状态码、响应头与响应体，供宿主 RPC 组装 ManagementResponse。
type panelResponseWriter struct {
	header http.Header
	status int
	body   []byte
}

// newPanelResponseWriter 构造一个空的响应捕获器。
// [参数] 无。
// [返回] *panelResponseWriter：带空响应头的捕获器。
// 最近修改时间：2026-12-21；改动原因：TASK-11 让宿主资源响应复用 servePanel 写出的头与正文。
func newPanelResponseWriter() *panelResponseWriter {
	return &panelResponseWriter{header: http.Header{}}
}

// Header 返回可写入的响应头集合。
// [参数] 无。
// [返回] http.Header：响应头集合。
// 最近修改时间：2026-12-21；改动原因：TASK-11 实现宿主响应捕获适配器。
func (w *panelResponseWriter) Header() http.Header {
	return w.header
}

// WriteHeader 记录首个状态码，重复写入时保留第一次的值。
// [参数] status：HTTP 状态码。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-11 实现宿主响应捕获适配器。
func (w *panelResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

// Write 追加响应体并兜底 200 状态码。
// [参数] data：待写入的响应体字节。
// [返回] int：写入字节数；error：恒为 nil。
// 最近修改时间：2026-12-21；改动原因：TASK-11 实现宿主响应捕获适配器。
func (w *panelResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.body = append(w.body, data...)
	return len(data), nil
}

// servePanel 输出面板 HTML 响应：200 状态码、明确的内容类型与禁用缓存头。
// [参数] w：HTTP 响应写入器；r：HTTP 请求（当前不依赖请求内容）。
// [返回] 无。
// 最近修改时间：2026-12-21；改动原因：TASK-11 新建面板静态资源服务。
func servePanel(w http.ResponseWriter, r *http.Request) {
	if w == nil {
		return
	}
	w.Header().Set("Content-Type", panelContentType)
	w.Header().Set("Cache-Control", panelCacheControl)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(panelHTML)
}

// panelResourceResponse 把宿主资源请求交给 servePanel 写出，并包装成宿主 RPC 的 ManagementResponse。
// [参数] req：宿主转发的资源请求。
// [返回] pluginapi.ManagementResponse：状态码、响应头与面板 HTML 响应体。
// 最近修改时间：2026-12-21；改动原因：TASK-11 让 /panel 资源经宿主管理 RPC 可达。
func panelResourceResponse(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	writer := newPanelResponseWriter()
	servePanel(writer, &http.Request{Method: req.Method, URL: &url.URL{Path: req.Path}})
	return pluginapi.ManagementResponse{StatusCode: writer.status, Headers: writer.header, Body: writer.body}
}
