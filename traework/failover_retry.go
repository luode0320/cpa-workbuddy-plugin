// failover_retry.go selects an alternate account for in-flight failover.
//
// When the executor hits an account-level 4xx (401/403/404/405) or 429, the
// request itself is fine — only this account is broken. Rather than failing
// the user, the executor tries the same request on a different traework
// account. pickNextAuth returns the next usable (authID, traeAuth) pair in a
// stable fallback order, skipping the current failing account and any that
// are disabled / cooling down / 测试失败 / failing-credits.
//
// Unlike qoderwork (per-account COSY signature over body+URL), the Trae
// llm_utils_chat request body is account-independent — only the auth headers
// (Bearer token + device fingerprint) change. Retrying means rebuilding the
// request with the new account's headers via rebuildRequestWithTraeAuth.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// pickNextAuth returns the next traework account to retry on after
// currentAuthID failed. It is best-effort: any error reading the host's auth
// list, loading a candidate's bundle, or evaluating a credential's state
// results in ok=false so the caller falls back to surfacing the original
// error to the user.
func pickNextAuth(currentAuthID string) (nextAuthID string, nextSA *traeAuth, ok bool) {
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
// 最近修改时间：2026-10-19 01:20:00；改动原因：新增账号×模型双层换号过滤。
func pickNextAuthForModel(currentAuthID, model string) (nextAuthID string, nextSA *traeAuth, ok bool) {
	currentAuthID = strings.TrimSpace(currentAuthID)
	files, err := hostAuthList()
	if err != nil || len(files) == 0 {
		return "", nil, false
	}

	normCurrent := normalizeFailoverKey(currentAuthID)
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
		// 「测试」accounts are unusable by product definition — they must not
		// be picked up as an in-flight retry target either. Order stays
		// host-provided (no credit sort) so a mid-request switch remains
		// deterministic across the retry chain.
		if isTestFailed(id) {
			continue
		}
		// 跳过已耗尽或低于硬禁用线的账号，防止同请求换号再次中断。
		// 保活线不在这里过滤：它只降级排序，换号目标是「能接住这次请求」，
		// 一个 remain=19 的号仍远好过直接放弃整次请求。
		if _, lowOrExhausted := cachedCreditsScore(id); lowOrExhausted {
			continue
		}
		// 轮换冷却与故障冷却同属「暂时不该接流量」：换号若选到刚让位的号，
		// 轮换立刻被同一次重试抵消。
		if rotationCoolingDown(id, time.Now()) {
			continue
		}
		// 慢速冷却同理：换到一个刚被判慢的号，等于把慢请求换了个来源，
		// 且只针对当前模型判定——它在别的模型上可能完全健康。
		if slowCoolingDown(id, model, time.Now()) {
			continue
		}
		if strings.TrimSpace(f.AuthIndex) == "" {
			continue
		}

		sa, phys, loadErr := hostAuthGetBundle(f.AuthIndex)
		if loadErr != nil || sa == nil {
			_ = phys
			continue
		}

		// The credential must carry a usable access token; an empty token
		// would 401 identically and burn a budget slot.
		if !sa.hasToken() {
			continue
		}

		return id, sa, true
	}
	return "", nil, false
}

// rebuildRequestWithTraeAuth 以新账号凭据重建同一请求：body 可解析为对象时
// 走 buildTraeRequestSpec（优先 raw_chat，并刷新 session_id 与账号绑定头）；
// 解析失败时回退旧 llm_utils_chat 形态，保持调用方原请求不变。
// [参数] sa: 新账号凭据；body: 原请求体 JSON；apiHost: 上游根地址。
// [返回] 重建后的 HTTP 请求；凭据为空、序列化或请求构造失败时返回错误。
// 最近修改时间：2026-12-22；改动原因：raw_chat 换号重试需重建 raw 请求形态。
func rebuildRequestWithTraeAuth(sa *traeAuth, body []byte, apiHost string) (*http.Request, error) {
	if sa == nil {
		return nil, fmt.Errorf("rebuildRequestWithTraeAuth: nil traeAuth")
	}
	ctx := context.Background()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err == nil && payload != nil {
		spec, specErr := buildTraeRequestSpec(sa, payload, apiHost)
		if specErr != nil {
			return nil, specErr
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, spec.URL, bytes.NewReader(spec.Body))
		if err != nil {
			return nil, err
		}
		req.Header = spec.Headers
		return req, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(apiHost, "/")+llmUtilsChatPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = buildTraeAuthHeaders(sa)
	return req, nil
}

// readAllUpstreamErr drains the response body of a failed 4xx/5xx upstream
// call into a bounded byte slice so callers can pass it to
// noteAccountFailure / publishUsage without holding the body open. Empty
// bodies collapse to "" — callers already handle that.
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

// parseUpstreamStatusFromErr extracts the HTTP status code from an error
// produced by the "upstream N: ..." error shape shared by the executor
// paths. Returns 0 for transport-level errors, parse failures, and nil.
func parseUpstreamStatusFromErr(err error) int {
	if err == nil {
		return 0
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "upstream ") {
		return 0
	}
	rest := strings.TrimPrefix(msg, "upstream ")
	idx := strings.Index(rest, ":")
	if idx <= 0 {
		return 0
	}
	n, perr := strconv.Atoi(strings.TrimSpace(rest[:idx]))
	if perr != nil {
		return 0
	}
	return n
}
