package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// TestStreamOpenRetryDefaults 锁定 open 看门狗与重试的默认值。
//
// 依据：同仓 traework 2026-11-29 直测证明「首字长尾」是连接级瞬时拥塞，
// 上游自身处理仅 0.9~1.6s；6s 预算 + 最多 3 次尝试能把 p90 从 80.7s
// 压到 11.7s。workbuddy 此前桥 open 无看门狗，长尾全量转嫁给客户端。
func TestStreamOpenRetryDefaults(t *testing.T) {
	if streamOpenHeaderTimeoutDefault != 6*time.Second {
		t.Fatalf("streamOpenHeaderTimeoutDefault = %v, want 6s", streamOpenHeaderTimeoutDefault)
	}
	if streamOpenMaxAttemptsDefault != 3 {
		t.Fatalf("streamOpenMaxAttemptsDefault = %d, want 3", streamOpenMaxAttemptsDefault)
	}
	if total := streamOpenHeaderTimeoutDefault * time.Duration(streamOpenMaxAttemptsDefault); total > 20*time.Second {
		t.Fatalf("最坏耗时上界 %v 超过 20s", total)
	}
	if streamOpenHeaderTimeout <= 0 || streamOpenMaxAttempts < 1 {
		t.Fatalf("运行时旋钮非法: timeout=%v attempts=%d", streamOpenHeaderTimeout, streamOpenMaxAttempts)
	}
}

// TestHostHTTPDoStreamDirectWithContextCarriesContext 锁定直连重试使用传入的
// context：只有 context 真正生效，open 看门狗才能中断「建连 + 上传 body +
// 等响应头」，否则重试环的上界完全失效。
func TestHostHTTPDoStreamDirectWithContextCarriesContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 已取消的 context 必须让请求立刻失败
	u, _ := url.Parse("http://127.0.0.1:1/chat")
	req := &http.Request{Method: http.MethodPost, URL: u, Header: http.Header{}}

	_, _, _, err := hostHTTPDoStreamDirectWithContext(ctx, req, []byte(`{"model":"m"}`))
	if err == nil {
		t.Fatal("已取消的 context 必须让直连 open 返回错误")
	}
	if !errors.Is(err, context.Canceled) {
		// http.Client 可能包装成 url.Error，用字符串兜底
		if !strContainsForOpenRetry(err.Error(), "context canceled") {
			t.Fatalf("错误应指出 context 取消，实际 %v", err)
		}
	}
}

// TestHostHTTPDoStreamWithoutBridgeStillWorks 锁定桥不可用时仍直接走直连
// （保留旧降级语义，不因新增重试环而多打一次上游）。
func TestHostHTTPDoStreamWithoutBridgeStillWorks(t *testing.T) {
	// 单测环境无宿主桥：hostBridgeAvailable() 恒 false。
	if hostBridgeAvailable() {
		t.Skip("当前环境宿主桥可用，跳过无桥降级用例")
	}
	u, _ := url.Parse("http://127.0.0.1:1/chat")
	req := &http.Request{Method: http.MethodPost, URL: u, Header: http.Header{}}
	_, _, _, err := hostHTTPDoStream(req, "")
	if err == nil {
		t.Fatal("无桥且地址不可达时应返回错误")
	}
}

func strContainsForOpenRetry(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
