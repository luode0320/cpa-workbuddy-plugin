package main

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// handleParseAuth 解析宿主下发的凭据文件。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 解析失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 凭据解析入口。
//
// 非本插件的凭据必须回 Handled=false 而不是报错，否则会打断宿主对其它
// provider 的凭据认领流程。
func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.RawJSON)
	if err != nil {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: toAuthData(sa)})
}

// handleStartLogin 发起一次浏览器授权登录。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 发起失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 授权登录入口。
func handleStartLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginStartRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	cfg := currentConfig()
	state := randomHex(16)
	ls := &loginSession{
		state:    state,
		secret:   randomHex(16),
		expires:  time.Now().Add(loginTTL),
		bindHost: cfg.callbackBindHost(),
	}
	port, errListen := listenCallbackPort(ls, cfg.callbackPort())
	if errListen != nil {
		return nil, errListen
	}
	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		handleCallback(ls, w, r)
	})
	ls.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = ls.server.Serve(ls.listener) }()
	go expireLoginSession(ls)
	loginState.Store(state, ls)
	logInfo("deveco login started", map[string]any{
		"state": shortState(state),
		"port":  port,
		"bind":  ls.bindHost,
	})
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       buildLoginURL(cfg, port, ls.secret),
		State:     state,
		ExpiresAt: ls.expires.UTC(),
	})
}
