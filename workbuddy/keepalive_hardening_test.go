package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRefreshSingleFlight_DeduplicatesConcurrentAndReusesRecentRotation(t *testing.T) {
	resetRefreshSingleFlightForTest()
	t.Cleanup(resetRefreshSingleFlightForTest)

	origRefresh := refreshCallFn
	t.Cleanup(func() { refreshCallFn = origRefresh })

	var calls atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	gate := make(chan struct{})

	refreshCallFn = func(sa *storedAuth) (json.RawMessage, []byte, int, error) {
		calls.Add(1)
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		<-gate
		data := json.RawMessage(`{"accessToken":"new-at","refreshToken":"new-rt","expiresIn":3600}`)
		return data, data, http.StatusOK, nil
	}

	const workers = 8
	var wg sync.WaitGroup
	results := make([]storedTokens, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sa := &storedAuth{
				Auth:    storedTokens{AccessToken: "old-at", RefreshToken: "old-rt"},
				Account: storedAccount{UID: "uid-singleflight-1"},
			}
			tok, _, _, err := refreshTokensSingleFlight(refreshAccountKey(sa, "", ""), sa, nil, false)
			results[idx] = tok
			errs[idx] = err
		}(i)
	}

	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 upstream refresh call for 8 concurrent callers, got %d", got)
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("expected maxInFlight=1 for same UID, got %d", got)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if results[i].AccessToken != "new-at" || results[i].RefreshToken != "new-rt" {
			t.Fatalf("worker %d got unexpected tokens: %+v", i, results[i])
		}
	}

	// Simulate host MethodAuthRefresh arriving during async file-watcher reload
	// with the stale in-memory refreshToken: must hit cache with zero upstream calls.
	staleSA := &storedAuth{
		Auth:    storedTokens{AccessToken: "old-at", RefreshToken: "old-rt"},
		Account: storedAccount{UID: "uid-singleflight-1"},
	}
	reused, status, _, err := refreshTokensSingleFlight(refreshAccountKey(staleSA, "", ""), staleSA, nil, true)
	if err != nil || status != http.StatusOK {
		t.Fatalf("expected stale-RT caller to reuse cached rotation, got status=%d err=%v", status, err)
	}
	if reused.AccessToken != "new-at" || reused.RefreshToken != "new-rt" {
		t.Fatalf("unexpected reused tokens: %+v", reused)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("stale-RT caller must not hit upstream again; total calls=%d", got)
	}
}

func TestRefreshSingleFlight_AdoptsDiskTokenBeforeAndOn12153(t *testing.T) {
	resetRefreshSingleFlightForTest()
	t.Cleanup(resetRefreshSingleFlightForTest)

	origRefresh := refreshCallFn
	t.Cleanup(func() { refreshCallFn = origRefresh })

	dir := t.TempDir()
	authPath := filepath.Join(dir, "workbuddy-diskadopt.json")
	writeAuth := func(at, rt string) {
		raw := fmt.Sprintf(`{"type":"workbuddy-provider","auth":{"accessToken":%q,"refreshToken":%q,"expiresAt":1900000000},"account":{"uid":"uid-disk-1"}}`, at, rt)
		if err := os.WriteFile(authPath, []byte(raw), 0o600); err != nil {
			t.Fatalf("write auth: %v", err)
		}
	}

	// Case 1: Pre-call disk adoption skips upstream completely.
	writeAuth("disk-at-1", "disk-rt-1")
	var calls atomic.Int32
	refreshCallFn = func(sa *storedAuth) (json.RawMessage, []byte, int, error) {
		calls.Add(1)
		return nil, []byte(`{"code":12153,"msg":"Offline user session not found"}`), http.StatusUnauthorized, fmt.Errorf("upstream 401")
	}

	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "mem-at-0", RefreshToken: "mem-rt-0"},
		Account: storedAccount{UID: "uid-disk-1"},
	}
	readDisk := func() (*storedAuth, error) { return readStoredAuthFromPath(authPath) }
	tok, status, _, err := refreshTokensSingleFlight(refreshAccountKey(sa, "", ""), sa, readDisk, true)
	if err != nil || status != http.StatusOK || tok.RefreshToken != "disk-rt-1" {
		t.Fatalf("pre-call disk adopt failed: tok=%+v status=%d err=%v", tok, status, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls when disk already rotated, got %d", calls.Load())
	}

	// Case 2: Mid-flight rotation by external writer -> 12153 triggers post-error disk adoption.
	resetRefreshSingleFlightForTest()
	writeAuth("mem-at-1", "mem-rt-1")
	refreshCallFn = func(sa *storedAuth) (json.RawMessage, []byte, int, error) {
		calls.Add(1)
		// External writer rotated disk while our request was in flight.
		writeAuth("disk-at-2", "disk-rt-2")
		return nil, []byte(`{"code":12153,"msg":"Offline user session not found"}`), http.StatusUnauthorized, fmt.Errorf("upstream 401")
	}
	sa2 := &storedAuth{
		Auth:    storedTokens{AccessToken: "mem-at-1", RefreshToken: "mem-rt-1"},
		Account: storedAccount{UID: "uid-disk-2"},
	}
	tok2, status2, _, err2 := refreshTokensSingleFlight(refreshAccountKey(sa2, "", ""), sa2, readDisk, false)
	if err2 != nil || status2 != http.StatusOK || tok2.RefreshToken != "disk-rt-2" {
		t.Fatalf("post-12153 disk adopt failed: tok=%+v status=%d err=%v", tok2, status2, err2)
	}

	// Case 3: Disk unchanged on 12153 -> error propagates (no retry loop).
	resetRefreshSingleFlightForTest()
	writeAuth("dead-at", "dead-rt")
	refreshCallFn = func(sa *storedAuth) (json.RawMessage, []byte, int, error) {
		return nil, []byte(`{"code":12153,"msg":"Offline user session not found"}`), http.StatusUnauthorized, fmt.Errorf("upstream 401")
	}
	sa3 := &storedAuth{
		Auth:    storedTokens{AccessToken: "dead-at", RefreshToken: "dead-rt"},
		Account: storedAccount{UID: "uid-disk-3"},
	}
	_, status3, _, err3 := refreshTokensSingleFlight(refreshAccountKey(sa3, "", ""), sa3, readDisk, false)
	if err3 == nil || status3 != http.StatusUnauthorized {
		t.Fatalf("expected 12153 error to propagate when disk unchanged, got status=%d err=%v", status3, err3)
	}
}

func TestHeaders_ConsistentDeviceIdentityAcrossChatBillingRefreshAndNoPluginLeak(t *testing.T) {
	sa1 := &storedAuth{
		Auth: storedTokens{
			AccessToken:  "at-1",
			RefreshToken: "rt-1",
			Domain:       "www.codebuddy.cn",
		},
		Account: storedAccount{
			UID:          "uid-alpha-123",
			EnterpriseID: "ent-1",
		},
	}
	sa2 := &storedAuth{
		Auth: storedTokens{
			AccessToken:  "at-2",
			RefreshToken: "rt-2",
			Domain:       "www.workbuddy.ai",
		},
		Account: storedAccount{UID: "uid-beta-456"},
	}

	reqChat, _ := http.NewRequest(http.MethodPost, endpointChatFor(sa1), nil)
	backendHeaders(reqChat, sa1)

	reqBill, _ := http.NewRequest(http.MethodPost, billingBaseFor(sa1)+"/v2/billing/meter/get-user-resource", nil)
	billingHeaders(reqBill, sa1)

	reqRef, _ := http.NewRequest(http.MethodPost, endpointTokenRefreshFor(sa1), nil)
	refreshHeaders(reqRef, sa1)

	reqChat2, _ := http.NewRequest(http.MethodPost, endpointChatFor(sa2), nil)
	backendHeaders(reqChat2, sa2)
	reqRef2, _ := http.NewRequest(http.MethodPost, endpointTokenRefreshFor(sa2), nil)
	refreshHeaders(reqRef2, sa2)

	// Device identity must be present and identical across chat, billing, and refresh for sa1.
	mid := reqChat.Header.Get("X-Machine-ID")
	sid := reqChat.Header.Get("X-Session-ID")
	if len(mid) != 36 || len(sid) != 36 || mid == sid {
		t.Fatalf("invalid derived device IDs: machine=%q session=%q", mid, sid)
	}
	for label, r := range map[string]*http.Request{"billing": reqBill, "refresh": reqRef} {
		if r.Header.Get("X-Machine-ID") != mid {
			t.Errorf("%s X-Machine-ID=%q want %q", label, r.Header.Get("X-Machine-ID"), mid)
		}
		if r.Header.Get("X-Session-ID") != sid {
			t.Errorf("%s X-Session-ID=%q want %q", label, r.Header.Get("X-Session-ID"), sid)
		}
		if !strings.HasPrefix(r.Header.Get("User-Agent"), ideNameHeaderValue+"/") {
			t.Errorf("%s User-Agent=%q missing WorkBuddy/ prefix", label, r.Header.Get("User-Agent"))
		}
		if r.Header.Get("X-IDE-Name") != ideNameHeaderValue || r.Header.Get("X-Product") != "SaaS" {
			t.Errorf("%s missing IDE/Product headers: ide=%q product=%q", label, r.Header.Get("X-IDE-Name"), r.Header.Get("X-Product"))
		}
	}

	// Different accounts must have distinct device IDs.
	if reqChat2.Header.Get("X-Machine-ID") == mid {
		t.Fatalf("distinct accounts must not share X-Machine-ID")
	}

	// Refresh must NEVER leak the third-party plugin id "workbuddy-provider".
	if got := reqRef.Header.Get("X-Auth-Refresh-Source"); strings.Contains(got, "provider") || got != "workbuddy" {
		t.Fatalf("unexpected X-Auth-Refresh-Source=%q; want workbuddy", got)
	}
	if reqRef.Header.Get("X-User-Id") != sa1.Account.UID || reqRef.Header.Get("X-Domain") != sa1.Auth.Domain {
		t.Fatalf("refresh missing X-User-Id or X-Domain: uid=%q domain=%q", reqRef.Header.Get("X-User-Id"), reqRef.Header.Get("X-Domain"))
	}
	if reqRef2.Header.Get("Origin") != originRefererGlobal {
		t.Fatalf("global refresh Origin=%q want %q", reqRef2.Header.Get("Origin"), originRefererGlobal)
	}
}

func TestRefreshTokensSingleFlight_429AndHTTP200Code12153(t *testing.T) {
	resetRefreshSingleFlightForTest()
	t.Cleanup(resetRefreshSingleFlightForTest)

	origRefresh := refreshCallFn
	t.Cleanup(func() { refreshCallFn = origRefresh })

	// 429 must return HTTP 429 status without being misclassified as 12153.
	refreshCallFn = func(sa *storedAuth) (json.RawMessage, []byte, int, error) {
		return nil, []byte(`{"error":"too many requests"}`), http.StatusTooManyRequests, fmt.Errorf("upstream 429")
	}
	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "at", RefreshToken: "rt"},
		Account: storedAccount{UID: "uid-429"},
	}
	_, status, _, err := refreshTokensSingleFlight(refreshAccountKey(sa, "", ""), sa, nil, false)
	if err == nil || status != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429, got status=%d err=%v", status, err)
	}

	// HTTP 200 envelope with code=12153 must still satisfy session-dead detection.
	raw200 := []byte(`{"code":12153,"msg":"Offline user session not found"}`)
	if !isSessionDeadError(string(raw200)) {
		t.Fatalf("expected HTTP 200 code=12153 body to match isSessionDeadError")
	}
}
