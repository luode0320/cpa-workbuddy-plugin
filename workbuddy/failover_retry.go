// failover_retry.go selects an alternate account for in-flight failover.
//
// When the executor hits an account-level 4xx (401/403/404/405), the request
// itself is fine — only this account is broken. Rather than failing the
// user, the executor tries the same request on a different workbuddy
// account. pickNextAuth returns the next usable (authID, storedAuth) pair
// in a stable fallback order, skipping the current failing account and any
// that are disabled / cooling down / failing-credits.
//
// The selection intentionally mirrors pickActiveAuth's filter rules but
// is intentionally simpler (no random spread): when a request is already
// in flight and one account just failed, deterministically trying the next
// available one in host-reported order keeps recovery path predictable
// across logs.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// pickNextAuth returns the next workbuddy account to retry on after
// currentAuthID failed. It is best-effort: any error reading the host's
// auth list, loading a candidate's bundle, or evaluating a credential's
// state results in ok=false so the caller falls back to surfacing the
// original error to the user.
//
// ok=false means no alternate account was usable; the caller should stop
// retrying and propagate the last upstream error.
func pickNextAuth(currentAuthID string) (nextAuthID string, nextSA *storedAuth, ok bool) {
	return pickNextAuthForModel(currentAuthID, "")
}

// pickNextAuthForModel 在跳过冷却账号时带上模型维度。
//
// 传空模型时退化为纯账号维度判定，与历史 pickNextAuth 完全一致；传了模型时，
// 只在该模型冷却中的账号同样会被跳过——否则同请求换号仍会选到一个「这个模型
// 刚失败」的账号，换号等于没换。
//
// [参数] currentAuthID：当前失败账号；model：已归一化的上游模型名，可为空。
// [返回] 下一个可用账号标识、凭据与是否找到。
// 最近修改时间：2026-10-19 00:40:00；改动原因：新增账号×模型双层换号过滤。
func pickNextAuthForModel(currentAuthID, model string) (nextAuthID string, nextSA *storedAuth, ok bool) {
	currentAuthID = strings.TrimSpace(currentAuthID)
	// 走注入点而不是直接调 hostAuthList：换号是流式前置冷却拦截的关键环节，
	// 必须能在单测里用假宿主驱动（2026-12-13 补齐该接缝）。
	files, err := hostAuthListFn()
	if err != nil || len(files) == 0 {
		return "", nil, false
	}

	// First pass: find the first file-entry whose host-reported ID is
	// NOT currentAuthID and passes the cheap filters (disabled,
	// cooling down, test-failed). Order is host-provided so
	// successive retries walk the same predictable path — unlike
	// scheduler.pick, in-flight failover does NOT reorder by credits,
	// because a mid-request switch must stay deterministic across the
	// retry chain.
	normCurrent := normalizeFailoverKey(currentAuthID)
	rotationNow := time.Now()
	for _, f := range files {
		id := strings.TrimSpace(f.ID)
		if id == "" {
			continue
		}
		if id == currentAuthID || (normCurrent != "" && normalizeFailoverKey(id) == normCurrent) {
			continue
		}
		if f.Disabled {
			continue
		}
		if isAuthModelCoolingDown(id, model) {
			continue
		}
		// 轮换冷却中的号不能作为换号目标，否则「换号」会落到同样该让位的账号上，
		// 轮换等于没做。
		if rotationCoolingDown(id, rotationNow) {
			continue
		}
		// 慢速冷却中的号同理：换到一个刚被判定为慢的号，等于把慢请求换了个来源，
		// 且只针对当前模型判定——它在别的模型上可能完全健康。
		if slowCoolingDown(id, model, rotationNow) {
			continue
		}
		// 「测试」accounts are unusable by product definition — they must not
		// be picked up as an in-flight retry target either.
		if isTestFailed(id) {
			continue
		}
		// 三档语义（2026-10-23）：只有低于硬禁用线或已耗尽的号才跳过；
		// 禁用线与保活线之间的号仍可作为换号目标——请求已经失败过一次，
		// 此时「有余额的号」远好过「直接失败」，保活档排在后面由调度排序体现。
		_, lowOrExhausted := cachedCreditsScore(id)
		if lowOrExhausted {
			continue
		}
		// Skip candidates with no usable auth index — we can't load
		// their stored body, so retrying on them would fail
		// identically and burn a budget slot.
		if strings.TrimSpace(f.AuthIndex) == "" {
			continue
		}

		sa, phys, loadErr := hostAuthGetBundle(f.AuthIndex)
		if loadErr != nil || sa == nil {
			// Treat as not-usable; keep walking. Don't surface the
			// load error — there may be a viable next candidate.
			_ = phys
			continue
		}

		// Defensive: ensure the stored auth actually carries a token
		// worth retrying on. An empty Access/Refresh would 401
		// identically.
		if strings.TrimSpace(sa.Auth.AccessToken) == "" && strings.TrimSpace(sa.Auth.RefreshToken) == "" {
			continue
		}

		return id, sa, true
	}
	return "", nil, false
}

// rebuildRequestWithSA returns a fresh *http.Request identical to the
// caller-provided original except for endpoint URL (taken from the new
// account's region/domain) and authorization headers (per-account
// bearer/cookies). The body is re-read from orig.GetBody() and rebuilt
// as a *bytes.Reader so the PRODUCED request also carries a working
// GetBody.
//
// That last point is the v0.14.3 regression fix: http.NewRequestWithContext
// only populates GetBody when the body argument's static type is
// *bytes.Reader / *bytes.Buffer / *strings.Reader. Passing the raw
// GetBody() io.ReadCloser (a NopCloser-wrapped reader) straight through
// yields a request with GetBody == nil, which breaks the SECOND
// account rotation ("original request has no GetBody") — the user symptom
// of exactly 2 x HTTP 429 then stop despite a 20-account pool.
//
// The context, method, headers other than auth, and request body bytes
// are preserved. Errors during rebuild are non-fatal — the caller
// falls back to surfacing the original error to the user.
func rebuildRequestWithSA(orig *http.Request, sa *storedAuth) (*http.Request, error) {
	if orig == nil {
		return nil, fmt.Errorf("rebuildRequestWithSA: nil original request")
	}
	if sa == nil {
		return nil, fmt.Errorf("rebuildRequestWithSA: nil stored auth")
	}
	if orig.GetBody == nil {
		return nil, fmt.Errorf("rebuildRequestWithSA: original request has no GetBody (rebuild not possible)")
	}
	ctx := orig.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	bodyRC, err := orig.GetBody()
	if err != nil {
		return nil, fmt.Errorf("rebuildRequestWithSA: get body: %w", err)
	}
	defer bodyRC.Close()
	bodyBytes, err := io.ReadAll(bodyRC)
	if err != nil {
		return nil, fmt.Errorf("rebuildRequestWithSA: read body: %w", err)
	}
	// *bytes.Reader body → NewRequestWithContext fills in GetBody, so
	// rotation N+1 can recover the body again from this rebuilt request.
	req, err := http.NewRequestWithContext(ctx, orig.Method, endpointChatFor(sa), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	backendHeaders(req, sa)
	// Preserve any non-auth headers the caller set on the original
	// request (e.g. trace id, content-type overrides). backendHeaders
	// above has already populated the auth-correct values, so for any
	// header that overlaps we keep the freshly-applied auth-correct
	// version.
	for k, vs := range orig.Header {
		if _, present := req.Header[k]; present {
			continue
		}
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	return req, nil
}

// readAllUpstreamErr drains the response body of a failed 4xx/5xx upstream
// call into a bounded byte slice so we can pass it to noteAccountFailure /
// publishUsage without holding the body open indefinitely. Empty bodies
// collapse to "" — callers already handle that.
//
// We intentionally read via the same host stream bridge as the success
// path so the framing behavior (chunked, capped) stays consistent.
func readAllUpstreamErr(r io.Reader) string {
	if r == nil {
		return ""
	}
	buf, err := io.ReadAll(r)
	if err != nil {
		return ""
	}
	return string(buf)
}
