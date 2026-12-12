package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// listenCallbackPort 监听回调端口并把端口写回会话。
//
// [参数] ls 授权会话；fixedPort 配置的固定端口，0 表示随机。
// [返回] int 实际监听端口；error 监听失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增回调端口监听。
func listenCallbackPort(ls *loginSession, fixedPort int) (int, error) {
	claimFixedCallbackPort(fixedPort)
	addr := fmt.Sprintf("%s:%d", ls.bindHost, fixedPort)
	listener, err := net.Listen("tcp", addr)
	if err != nil && fixedPort != 0 {
		logWarn("fixed callback port unavailable, falling back to a random port", map[string]any{
			"addr":  addr,
			"error": err.Error(),
		})
		addr = fmt.Sprintf("%s:0", ls.bindHost)
		listener, err = net.Listen("tcp", addr)
	}
	if err != nil {
		return 0, fmt.Errorf("login listener: %w", err)
	}
	ls.listener = listener
	ls.port = listener.Addr().(*net.TCPAddr).Port
	if fixedPort != 0 && ls.port == fixedPort {
		registerFixedCallbackPort(ls.port, ls.state)
	}
	return ls.port, nil
}

// buildLoginURL 拼出华为门户的授权页地址。
//
// [参数] cfg 配置快照；port 回调端口；secret 本次登录随机串。
// [返回] string：授权页地址。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 授权页构造。
//
// 实测官方客户端把 code 直接放在授权页 query 里，回调时原样带回；
// 门户据此把 tempToken 回投到本机的回调端口。
func buildLoginURL(cfg featureConfig, port int, secret string) string {
	return fmt.Sprintf("%s/console/DevEcoIDE/apply?port=%d&appid=%s&code=%s",
		cfg.upstreamBase(), port, cfg.appID(), urlQueryEscape(secret))
}

// handlePollLogin 轮询授权结果，并在成功后交付凭据。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 轮询失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 授权轮询入口。
func handlePollLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf("poll: empty state")
	}
	value, ok := loginState.Load(state)
	var ls *loginSession
	if ok {
		ls, _ = value.(*loginSession)
	}
	if ls == nil {
		return nil, fmt.Errorf("poll: unknown or expired state (restart login)")
	}
	if time.Now().After(ls.expires.Add(sessionPollGrace)) {
		ls.close()
		loginState.Delete(state)
		return nil, fmt.Errorf("poll: login expired")
	}
	sa, errResult, done := ls.result()
	if !done {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: "waiting for the DevEco authorization callback",
		})
	}
	if errResult != nil {
		ls.close()
		loginState.Delete(state)
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: errResult.Error(),
		})
	}
	if !ls.markConsumed() {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: "credential already delivered",
		})
	}
	ls.close()
	loginState.Delete(state)
	return okEnvelope(pluginapi.AuthLoginPollResponse{
		Status: pluginapi.AuthLoginStatusSuccess,
		Auth:   toAuthData(sa),
	})
}

// handleRefreshAuth 用已存的 jwtToken 续期 accessToken。
//
// [参数] raw 宿主请求字节。
// [返回] []byte 回包字节；error 续期失败原因。
// 最近修改时间：2026-12-13 04:30:00；改动原因：新增 DevEco 凭据续期入口。
func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, fmt.Errorf("refresh: %w", err)
	}
	if strings.TrimSpace(sa.Auth.JWTToken) == "" {
		return nil, fmt.Errorf("refresh: credential has no jwtToken")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := newClient(currentConfig()).refreshCredential(ctx, sa); err != nil {
		return nil, fmt.Errorf("refresh: %w", err)
	}
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             toAuthData(sa),
		NextRefreshAfter: nextRefreshAfter(sa),
	})
}
