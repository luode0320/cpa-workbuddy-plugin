package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// 宿主管理 API 的默认地址与调用参数。
const (
	// defaultCPAManagementURL 是宿主管理 API 的默认地址。
	defaultCPAManagementURL = "http://127.0.0.1:8317"
	// cpaDisableSyncTimeout 是单次管理 API 调用的超时。
	cpaDisableSyncTimeout = 5 * time.Second
	// cpaDisableSyncBodyLimit 限制错误响应体的保留长度。
	cpaDisableSyncBodyLimit = 240
)

// errCPAManagementNotConfigured 表示没有配置 cpa_management_key。
var errCPAManagementNotConfigured = fmt.Errorf("cpa_management_key not configured")

// cpaAuthFileStatusRequest 是宿主 PATCH /v0/management/auth-files/status 的请求体。
type cpaAuthFileStatusRequest struct {
	Name      string `json:"name"`
	AuthIndex string `json:"auth_index,omitempty"`
	Disabled  bool   `json:"disabled"`
}

// hostHTTPResponse 是经宿主 HTTP 桥接取回的一次非流式响应。
type hostHTTPResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// hostHTTPDO 是管理 API 调用的注入点，生产走宿主桥接，单测替换为本地实现。
var hostHTTPDO = hostHTTPDo

// hostHTTPDo 通过宿主 HTTP 桥接发起一次非流式调用。
//
// [参数] req 目标请求。
// [返回] *hostHTTPResponse 响应；error 调用失败原因。
// 最近修改时间：2026-12-13 20:00:00；改动原因：新增管理 API 调用通道。
func hostHTTPDo(req *http.Request) (*hostHTTPResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("nil request")
	}
	var bodyBytes []byte
	if req.Body != nil {
		raw, err := readAllBody(req)
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		bodyBytes = raw
	}
	wire := map[string]any{
		"request": map[string]any{
			"method":  req.Method,
			"url":     req.URL.String(),
			"headers": map[string][]string(req.Header),
			"body":    bodyBytes,
		},
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("marshal host http wire: %w", err)
	}
	rawEnv, err := hostCall(pluginabi.MethodHostHTTPDo, body)
	if err != nil {
		return nil, fmt.Errorf("host.http.do: %w", err)
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, fmt.Errorf("host.http.do: %w", err)
	}
	return decodeHostHTTPResponse(result)
}

// decodeHostHTTPResponse 解析宿主 HTTP 桥接的回包。
//
// [参数] result 宿主回包结果体。
// [返回] *hostHTTPResponse 响应；error 解析失败原因。
// 最近修改时间：2026-12-13 20:00:00；改动原因：新增管理 API 调用通道。
func decodeHostHTTPResponse(result json.RawMessage) (*hostHTTPResponse, error) {
	var resp struct {
		StatusCode      int                 `json:"status_code"`
		StatusCodeCamel int                 `json:"statusCode"`
		Headers         map[string][]string `json:"headers,omitempty"`
		Body            []byte              `json:"body,omitempty"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, fmt.Errorf("decode host.http.do response: %w", err)
	}
	status := resp.StatusCode
	if status == 0 {
		status = resp.StatusCodeCamel
	}
	return &hostHTTPResponse{
		StatusCode: status,
		Headers:    http.Header(resp.Headers),
		Body:       resp.Body,
	}, nil
}

// readAllBody 读取并关闭请求体。
//
// [参数] req 目标请求。
// [返回] []byte 请求体字节；error 读取失败原因。
// 最近修改时间：2026-12-13 20:00:00；改动原因：新增管理 API 调用通道。
func readAllBody(req *http.Request) ([]byte, error) {
	defer req.Body.Close()
	return readLimited(req.Body)
}

// hostAuthStatusParams 是同步禁用状态到宿主管理 API 的全部输入。
type hostAuthStatusParams struct {
	// Name 是 auth 文件名。
	Name string
	// AuthIndex 是宿主凭据索引，可空。
	AuthIndex string
	// Disabled 是目标禁用状态。
	Disabled bool
}

// setHostAuthDisabled 通过宿主管理 API 设置某个 auth 文件的禁用状态。
//
// [参数] params 同步禁用状态的全部输入。
// [返回] error 失败原因；nil 表示宿主已接受。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增禁用状态同步。
func setHostAuthDisabled(params hostAuthStatusParams) error {
	name := strings.TrimSpace(params.Name)
	if name == "" {
		return fmt.Errorf("cpa disable sync: empty auth file name")
	}
	url, key := loadedCPAManagement()
	if key == "" {
		return errCPAManagementNotConfigured
	}
	payload, err := json.Marshal(cpaAuthFileStatusRequest{
		Name:      name,
		AuthIndex: strings.TrimSpace(params.AuthIndex),
		Disabled:  params.Disabled,
	})
	if err != nil {
		return fmt.Errorf("cpa disable sync: marshal body: %w", err)
	}
	req, err := http.NewRequest(http.MethodPatch,
		url+"/v0/management/auth-files/status", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("cpa disable sync: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	// 结果走带缓冲 channel 回传，不共享外部变量：
	// 超时分支返回时 goroutine 可能仍在写共享变量，那会构成数据竞争。
	type callResult struct {
		resp    *hostHTTPResponse
		callErr error
	}
	done := make(chan callResult, 1)
	go func() {
		resp, callErr := hostHTTPDO(req)
		done <- callResult{resp: resp, callErr: callErr}
	}()
	var result callResult
	select {
	case result = <-done:
	case <-time.After(cpaDisableSyncTimeout):
		return fmt.Errorf("cpa disable sync: timeout after %s", cpaDisableSyncTimeout)
	}
	if result.callErr != nil {
		return fmt.Errorf("cpa disable sync: call host api: %w", result.callErr)
	}
	if result.resp == nil {
		return fmt.Errorf("cpa disable sync: nil response")
	}
	resp := result.resp
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	body := strings.TrimSpace(string(resp.Body))
	if len(body) > cpaDisableSyncBodyLimit {
		body = body[:cpaDisableSyncBodyLimit] + "..."
	}
	return fmt.Errorf("cpa disable sync: host api status %d body=%s", resp.StatusCode, body)
}

// loadedCPAManagement 返回当前生效的管理 API 地址与密钥。
//
// [参数] 无。
// [返回] url 恒非空；key 未配置时为空串。
// 最近修改时间：2026-12-13 20:00:00；改动原因：新增禁用状态同步。
func loadedCPAManagement() (string, string) {
	cfg := currentConfig()
	key := strings.TrimSpace(cfg.cpaManagementKey())
	if key == "" {
		return "", ""
	}
	return cfg.cpaManagementURL(), key
}
