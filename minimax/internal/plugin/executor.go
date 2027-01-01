// Non-stream and stream execution paths: resolve the public model ID against
// the catalog snapshot, translate the inbound payload to the record's
// upstream protocol, call the credential's regional MiniMax host through the
// host HTTP callbacks, and translate back to the client protocol. Request
// authentication, rotation, and cooldown are selected by CPA.

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/dillonzq/apix/reasoning"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass"
	"github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/protocol"
)

// executorRequest mirrors rpcExecutorRequest: the SDK embeds
// pluginapi.ExecutorRequest untagged, so its fields marshal under Go field
// names ("Model", "SourceFormat", "OriginalRequest", "Stream"). StreamID is
// the DOWNSTREAM host-allocated id for executor.execute_stream emissions;
// ids returned by DoStream are UPSTREAM and never interchangeable (§4).
type executorRequest struct {
	pluginapi.ExecutorRequest
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// resolvedExecution carries everything both execution paths need after
// model/key resolution succeeded. route is the upstream selected for the
// request's input format. suffix is the requested model's thinking suffix: a
// zero value means the model ID carried none, or that a literal parenthesized
// catalog ID won routing and keeps its own identity.
type resolvedExecution struct {
	cfg     config.Config
	rec     catalog.ModelRecord
	route   catalog.Target
	key     string
	baseURL string
	suffix  reasoning.Suffix
	state   *protocol.State
	// oauth 非 nil 表示本次执行使用的是登录授权账号（没有 API Key），
	// 需要用 access_token 鉴权，并在上游拒绝令牌时先续期再重试一次。
	oauth *authRecord
}

// resolveExecution resolves the requested model against the snapshot and
// extracts the credential selected by CPA: an API key attribute for key
// records, or the OAuth access token carried in the record's storage. A
// non-nil second return is a ready-made failure envelope.
func (m *Manager) resolveExecution(req executorRequest) (*resolvedExecution, []byte) {
	m.mu.RLock()
	cfg, mgr := m.cfg, m.mgr
	m.mu.RUnlock()
	// 用 isOwnProvider 而非严格等值：宿主内存里的存量凭据在续期前仍是旧 provider
	// 名，严格比较会把它们直接判成「provider 不匹配」而无法执行。
	if !isOwnProvider(req.AuthProvider) {
		return nil, classEnvelope(&errclass.Error{Class: errclass.ClassAuth, Message: "selected auth provider is not minimax"})
	}
	key := strings.TrimSpace(req.AuthAttributes["api_key"])
	debugTrace("executor auth model=%s auth_id=%s provider=%s attr_api_key_present=%t attr_count=%d storage_json_bytes=%d", req.Model, req.AuthID, req.AuthProvider, key != "", len(req.AuthAttributes), len(req.StorageJSON))
	// 1. 登录授权账号没有 api_key 属性，凭据文件里的 access_token 才是它的密钥；
	//    宿主只把凭据原文放进 StorageJSON，因此这里从那里取令牌。
	var oauth *authRecord
	if key == "" {
		record, token, ok := oauthRecordFromStorage(req.StorageJSON)
		if !ok {
			return nil, classEnvelope(&errclass.Error{Class: errclass.ClassAuth, Message: "selected auth has no api key"})
		}
		record = m.ensureOAuthToken(m.workContext(), record)
		if token = strings.TrimSpace(record.AccessToken); token == "" {
			return nil, classEnvelope(&errclass.Error{Class: errclass.ClassAuth, Message: errOAuthExpired.Error()})
		}
		key, oauth = token, &record
		debugTrace("executor oauth credential id=%s region=%s token_length=%d", oauthRecordKey(record), record.Region, len(token))
	}
	// CPA parses a model-name thinking suffix (model(high)) for its own
	// executors but hands the raw ID to plugins, so resolve the base model and
	// carry the suffix to the route override. A catalog ID that literally
	// carries parentheses still resolves when the base does not, and then keeps
	// its own identity with no suffix override.
	suffix := reasoning.ParseSuffix(req.Model)
	lookupID := req.Model
	if suffix.HasSuffix && suffix.Model != "" {
		lookupID = suffix.Model
	}
	var rec catalog.ModelRecord
	var found bool
	if mgr != nil && lookupID != "" {
		rec, found = mgr.Lookup(lookupID)
	}
	if !found && lookupID != req.Model && mgr != nil {
		if rec, found = mgr.Lookup(req.Model); found {
			suffix = reasoning.Suffix{}
		}
	}
	// 3. 无 API Key 的空闲状态下不装载动态目录，但登录授权账号没有 API Key
	//    也能真实推理，因此此时用它自己的令牌解析内置模型；API Key 记录仍按
	//    空闲语义失败，不触达上游。
	if !found && oauth != nil && mgr == nil {
		rec, found = catalog.New(cfg, nil).Lookup(lookupID)
	}
	if !found && lookupID != req.Model && oauth != nil && mgr == nil {
		if rec, found = catalog.New(cfg, nil).Lookup(req.Model); found {
			suffix = reasoning.Suffix{}
		}
	}
	if !found {
		return nil, classEnvelope(&errclass.Error{
			Class:      errclass.ClassInvalidModel,
			Message:    "model not in routable catalog",
			StatusCode: http.StatusNotFound,
		})
	}
	route := selectRoute(rec, req.inputFormat())
	debugTrace("executor resolved model lookup=%s suffix_raw=%q suffix_effort=%q route=%s", lookupID, suffix.Raw, suffix.Effort, route.Protocol)
	keyType := req.AuthAttributes["key_type"]
	if oauth != nil {
		keyType = config.KeyTypeOAuth
	}
	entry, err := resolveCredential(cfg, key, req.AuthAttributes["region"], keyType, req.AuthAttributes["base_url"])
	if err != nil {
		return nil, classEnvelope(&errclass.Error{Class: errclass.ClassAuth, Message: err.Error()})
	}
	// 4. 授权账号的上游端点由本插件按区域自行拼装（见下方 oauth 分支覆盖），
	//    这里不再为「让凭据带上 base_url」而回填等价端点：宿主
	//    hasNativeOpenAICompatExecutorConfig 只要看到属性里有 base_url 就会为
	//    该 provider 保留原生 OpenAI-compat executor，回填反而把凭据钉在原生
	//    executor 上（2026-12-12 生产 401/404 的直接成因）。
	baseURL := cfg.UpstreamBaseURL(entry)
	// 2. 授权账号的推理接口挂在账号网关（agent.<region>）的 mavis 路径下，
	//    不是开放平台的 base URL；区域取自凭据，缺省沿用凭据解析结果。
	//    该路径只讲 Anthropic Messages 协议，所以路由协议必须随端点一起切换；
	//    否则上游返回 Messages SSE 却被按所选输入格式解析，流式收尾就会报
	//    「stream ended before a terminal state」。
	if oauth != nil {
		baseURL = oauthAgentOrigin(orDefaultRegion(entry.Region, cfg.Region))
		route.EndpointPath = oauthMessagesPath
		route.Protocol = catalog.RouteMessages
	}
	return &resolvedExecution{cfg: cfg, rec: rec, route: route, key: key, baseURL: baseURL, suffix: suffix, state: &protocol.State{Output: req.outputFormat(), Stream: req.Stream}, oauth: oauth}, nil
}

// handleExecute implements executor.execute (non-stream). Stream-flagged
// requests are routed to the stream path instead of rejected.
//
// [参数] request：宿主传入的执行请求字节。
// [返回] 宿主可解析的响应封装字节；参数非法时返回错误封装而非 Go error。
// 最近修改时间：2026-12-13 20:10:00；改动原因：余额耗尽时立即停用本次使用的授权账号。
func (m *Manager) handleExecute(request []byte) ([]byte, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return ErrEnvelope("invalid_request", "malformed executor request body"), nil
	}
	debugTrace("executor invoked model=%s source_format=%s stream=%t original_body_%s payload_%s", req.Model, req.SourceFormat, req.Stream, debugBodyMeta(req.OriginalRequest), debugBodyMeta(req.Payload))
	if req.Stream {
		return m.executeStream(req)
	}
	res, failEnv := m.resolveExecution(req)
	if res == nil {
		return failEnv, nil
	}
	upstreamBody, eErr := buildUpstreamBody(res, req)
	if eErr != nil {
		return classEnvelope(eErr), nil
	}

	if _, eErr := protocol.Format(req.outputFormat()); eErr != nil {
		return classEnvelope(eErr), nil
	}
	url := res.route.URL(res.baseURL)
	debugTrace("executor resolved public_model=%s upstream_model=%s route=%s url=%s key_count=%d", req.Model, res.rec.UpstreamID, res.route.Protocol, url, len(res.cfg.APIKeys))
	debugTrace("executor sending non-stream url=%s body_len=%d", url, len(upstreamBody))
	ctx, cancel := context.WithTimeout(withHostCallbackScope(m.workContext(), req.HostCallbackID), res.cfg.RequestTimeout)
	defer cancel()
	send := func(key string) (pluginapi.HTTPResponse, error) {
		return m.bridge.Do(ctx, pluginapi.HTTPRequest{
			Method:      http.MethodPost,
			URL:         url,
			Headers:     upstreamAuthHeaders(res.route.Protocol, key),
			Body:        upstreamBody,
			WireProfile: upstreamWireProfile(url),
		})
	}
	resp, err := send(res.key)
	if err != nil {
		debugTrace("executor non-stream network error: %v", err)
		return classEnvelope(errclass.FromNetwork(err)), nil
	}
	// 授权账号的令牌被上游拒绝时续期一次并重发，续期失败才提示重新授权。
	if res.oauth != nil && isOAuthRejected(resp.StatusCode) {
		if refreshed, ok := m.renewOAuthTokenForRetry(ctx, *res.oauth); ok {
			res.key = refreshed.AccessToken
			if resp, err = send(res.key); err != nil {
				debugTrace("executor non-stream retry network error: %v", err)
				return classEnvelope(errclass.FromNetwork(err)), nil
			}
		}
	}
	debugTrace("executor received non-stream status=%d body_len=%d", resp.StatusCode, len(resp.Body))
	if resp.StatusCode >= 400 {
		eErr := errclass.UpstreamStatusError(resp.StatusCode, resp.Body)
		// 1. 上游报余额耗尽时立即停用本次账号，不等小时级额度快照与 10 分钟扫描。
		m.disableAccountOnBillingExhausted(req.AuthID, eErr)
		return classEnvelope(eErr), nil
	}
	// MiniMax can report failures in base_resp under a successful status.
	if eErr := errclass.BaseRespError(resp.Body); eErr != nil {
		// 2. 200 响应里的 base_resp 同样可能报余额耗尽，走同一条即时停用路径。
		m.disableAccountOnBillingExhausted(req.AuthID, eErr)
		return classEnvelope(eErr), nil
	}
	// Parse/envelope guard only; true OOM prevention belongs to the host transport's byte cap.
	if int64(len(resp.Body)) > res.cfg.MaxResponseBytes {
		return classEnvelope(errclass.Translation("response exceeds max-response-bytes")), nil
	}
	converted, eErr := convertNonStream(res.route.Protocol, req.outputFormat(), resp.StatusCode, resp.Body, res.state)
	if eErr != nil {
		// 1. 上游 200 但响应体无法转成客户端协议（常见于上游返回半截/空体），
		//    这不是账号故障；补上 503 与可重试语义，避免宿主把账号冷却掉。
		if resp.StatusCode < 400 {
			return classEnvelope(errclass.StreamTerminatedUpstream(eErr, false, false)), nil
		}
		return classEnvelope(eErr), nil
	}
	return okEnvelope(pluginapi.ExecutorResponse{Payload: converted, Headers: resp.Headers}), nil
}

// buildUpstreamRequest applies native policy before translation.
func buildUpstreamRequest(route catalog.Route, model, source string, body []byte, states ...*protocol.State) ([]byte, *errclass.Error) {
	state := requestState(states)
	body, err := normalizeNativeRequest(route, source, body, state)
	if err != nil {
		return nil, err
	}
	return protocol.ConvertRequest(route, model, source, body, state)
}

func requestState(states []*protocol.State) *protocol.State {
	if len(states) > 0 && states[0] != nil {
		return states[0]
	}
	return &protocol.State{}
}

// upstreamAuthHeaders uses Bearer on every endpoint, as MiniMax recommends;
// it also takes precedence over x-api-key on the Anthropic endpoint.
func upstreamAuthHeaders(route catalog.Route, key string) http.Header {
	h := make(http.Header)
	h.Set("Authorization", "Bearer "+key)
	h.Set("Content-Type", "application/json")
	if route == catalog.RouteMessages {
		h.Set("anthropic-version", "2023-06-01")
	}
	return h
}

func convertNonStream(route catalog.Route, output string, status int, body []byte, states ...*protocol.State) ([]byte, *errclass.Error) {
	return protocol.ConvertResponse(route, output, status, body, requestState(states))
}

// classEnvelope renders a classified failure as the wire error envelope;
// ToEnvelopeError redacts and propagates Retryable/HTTPStatus host-side.
func classEnvelope(e *errclass.Error) []byte {
	wire := errclass.ToEnvelopeError(e)
	out, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: &wire})
	return out
}

type streamConverter = protocol.StreamConverter

func newStreamConverter(route catalog.Route, output string, state *protocol.State) (streamConverter, *errclass.Error) {
	return protocol.NewStreamConverter(route, output, state)
}

// handleExecuteStream implements executor.execute_stream (FR-006, §7).
// It decodes once and delegates to executeStream so a stream-flagged
// request arriving via executor.execute is never parsed twice.
func (m *Manager) handleExecuteStream(request []byte) ([]byte, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return ErrEnvelope("invalid_request", "malformed executor request body"), nil
	}
	debugTrace("executor stream invoked model=%s source_format=%s stream=%t original_body_%s payload_%s", req.Model, req.SourceFormat, req.Stream, debugBodyMeta(req.OriginalRequest), debugBodyMeta(req.Payload))
	return m.executeStream(req)
}

// executeStream runs the already-decoded stream execution: pre-first-byte errors
// (invalid request, unroutable model, upstream HTTP >=400) return immediately as
// error envelopes so CPA can failover pre-emission.
// On success (upstream HTTP 200 OK), the reading and emitting pump loop runs in
// a background goroutine and executeStream returns okEnvelope immediately so the
// host can start draining chunks to the downstream client without buffer deadlocks.
//
// [参数] req：已解码的执行请求。
// [返回] 宿主可解析的响应封装字节；开流失败时返回错误封装而非 Go error。
// 最近修改时间：2026-12-13 20:10:00；改动原因：开流阶段余额耗尽时立即停用本次使用的授权账号。
func (m *Manager) executeStream(req executorRequest) ([]byte, error) {
	res, failEnv := m.resolveExecution(req)
	if res == nil {
		return failEnv, nil
	}
	// This path always streams, whatever the request's Stream flag says, so
	// a converted Google source must ask the upstream for a stream too.
	res.state.Stream = true
	upstreamBody, eErr := buildUpstreamBody(res, req)
	if eErr != nil {
		return classEnvelope(eErr), nil
	}

	outputFormat := req.outputFormat()
	conv, eErr := newStreamConverter(res.route.Protocol, outputFormat, res.state)
	if eErr != nil {
		return classEnvelope(eErr), nil
	}
	url := res.route.URL(res.baseURL)
	debugTrace("executor sending stream url=%s body_len=%d", url, len(upstreamBody))
	// The context passed to DoStream owns the host HTTP operation for the
	// whole stream, so it cannot carry the opening deadline: each limit
	// cancels it with its own cause instead.
	ctx, cancel := context.WithCancelCause(withHostCallbackScope(m.workContext(), req.HostCallbackID))
	limits := startStreamLimits(cancel, res.cfg)
	owned := false
	defer func() {
		if !owned {
			limits.stop()
			cancel(nil)
		}
	}()
	open := func(key string) (int, http.Header, string, error) {
		return m.bridge.DoStream(ctx, pluginapi.HTTPRequest{
			Method:      http.MethodPost,
			URL:         url,
			Headers:     upstreamAuthHeaders(res.route.Protocol, key),
			Body:        upstreamBody,
			WireProfile: upstreamWireProfile(url),
		})
	}
	st, headers, id, err := open(res.key)
	// 授权账号的令牌被上游拒绝时续期一次并重开，续期失败才提示重新授权。
	if err == nil && res.oauth != nil && isOAuthRejected(st) {
		_ = m.bridge.StreamClose(id)
		if refreshed, ok := m.renewOAuthTokenForRetry(ctx, *res.oauth); ok {
			res.key = refreshed.AccessToken
			st, headers, id, err = open(res.key)
		}
	}
	debugTrace("executor stream DoStream status=%d upstreamID=%s err=%v", st, id, err)
	if err != nil {
		if cause := openLimitCause(ctx); cause != nil {
			err = fmt.Errorf("%w: %w", cause, err)
		}
		return classEnvelope(errclass.FromNetwork(err)), nil
	}
	// An error status or a JSON error body is read under the opening limit.
	if st >= 400 {
		body := m.readStreamErrorBody(ctx, id)
		if cause := openLimitCause(ctx); cause != nil {
			return classEnvelope(errclass.FromNetwork(cause)), nil
		}
		// 1. 开流时上游报余额耗尽：立即停用本次账号。
		eErr := errclass.UpstreamStatusError(st, body)
		m.disableAccountOnBillingExhausted(req.AuthID, eErr)
		return classEnvelope(eErr), nil
	}
	// MiniMax can answer a stream request with a plain JSON base_resp error
	// under HTTP 200. Classify it before the first byte so CPA can cool the
	// credential down and retry another one.
	if isJSONContentType(headers.Get("Content-Type")) {
		body := m.readStreamErrorBody(ctx, id)
		if cause := openLimitCause(ctx); cause != nil {
			return classEnvelope(errclass.FromNetwork(cause)), nil
		}
		if eErr := errclass.BaseRespError(body); eErr != nil {
			// 2. 开流时收到 JSON base_resp 错误：同样走即时停用。
			m.disableAccountOnBillingExhausted(req.AuthID, eErr)
			return classEnvelope(eErr), nil
		}
		return classEnvelope(errclass.UpstreamFallback("stream request returned a JSON body instead of an event stream")), nil
	}

	// End the opening phase once the event stream is known to be open, so a
	// late open timer cannot cancel it.
	if err := limits.opened(ctx); err != nil {
		if id != "" {
			_ = m.bridge.StreamClose(id)
		}
		return classEnvelope(errclass.FromNetwork(err)), nil
	}
	downID := req.StreamID
	owned = true
	m.work.Add(1) // the admitted handler still holds a work count
	if m.bridge != nil {
		m.bridge.inFlight.Add(1)
	}
	go func() {
		defer m.work.Done()
		defer cancel(nil)
		defer limits.stop()
		if m.bridge != nil {
			defer m.bridge.inFlight.Done()
		}
		m.pumpStreamContext(ctx, downID, id, outputFormat, res, conv, limits)
	}()
	return okEnvelope(struct{}{}), nil
}

// readStreamErrorBody reads the first chunk of a failed upstream stream, which
// holds the error body, and closes the stream. ctx cancellation closes it early.
const streamErrorBodyLimit = 64 << 10

func (m *Manager) readStreamErrorBody(ctx context.Context, id string) []byte {
	if id == "" {
		return nil
	}
	var once sync.Once
	closeUpstream := func() { once.Do(func() { _ = m.bridge.StreamClose(id) }) }
	watchDone, watchExited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watchExited)
		select {
		case <-ctx.Done():
			closeUpstream()
		case <-watchDone:
		}
	}()
	// The host may split a small error body across reads; collect it up to
	// streamErrorBodyLimit so the JSON still parses.
	var body []byte
	for len(body) < streamErrorBodyLimit && ctx.Err() == nil {
		payload, errMsg, done, err := m.bridge.StreamRead(id)
		body = append(body, payload...)
		if err != nil || errMsg != "" || done {
			break
		}
	}
	closeUpstream()
	close(watchDone)
	<-watchExited
	return body
}

func isJSONContentType(value string) bool {
	mediaType, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), ";")
	return strings.TrimSpace(mediaType) == "application/json"
}

var (
	errStreamOpenTimeout = errors.New("stream did not open within request-timeout")
	errStreamIdleTimeout = errors.New("stream exceeded stream-idle-timeout")
	errMaxStreamDuration = errors.New("stream exceeded max-stream-duration")
)

type streamPhase int

const (
	streamOpening streamPhase = iota
	streamOpen
	streamStopped
)

// streamLimits cancels a stream's context with the cause of the limit it
// hit: request-timeout until the upstream event stream opens, then
// stream-idle-timeout while waiting on the upstream for a chunk, and
// max-stream-duration throughout. Timer callbacks re-check the phase under
// mu, so a limit that fires as its phase ends cannot cancel the next one.
type streamLimits struct {
	cancel  context.CancelCauseFunc
	idleFor time.Duration
	ceiling *time.Timer

	mu       sync.Mutex
	phase    streamPhase
	open     *time.Timer
	idle     *time.Timer
	reading  bool      // a read is waiting on the upstream
	received bool      // the last read returned data
	deadline time.Time // idle deadline of the current silence
	// openedAt 是上游事件流建立（opening 阶段结束）的时刻，用来判断一次
	// 断流是否落在开流窗口内——短时断流通常在上游刚接单就发生。
	openedAt time.Time
}

func startStreamLimits(cancel context.CancelCauseFunc, cfg config.Config) *streamLimits {
	l := &streamLimits{cancel: cancel, idleFor: cfg.StreamIdleTimeout}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = time.AfterFunc(cfg.RequestTimeout, l.openExpired)
	l.ceiling = time.AfterFunc(cfg.MaxStreamDuration, l.maxDurationExpired)
	return l
}

func (l *streamLimits) openExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase == streamOpening {
		l.cancel(errStreamOpenTimeout)
	}
}

func (l *streamLimits) maxDurationExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamStopped {
		l.cancel(errMaxStreamDuration)
	}
}

// opened accepts a successful upstream response only if no limit has already
// canceled it. The cause check and phase transition share the timers' lock,
// so an opening timeout cannot slip between that check and acceptance.
func (l *streamLimits) opened(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if l.phase != streamOpening {
		return nil
	}
	l.phase = streamOpen
	l.openedAt = time.Now()
	l.open.Stop()
	l.deadline = l.openedAt.Add(l.idleFor)
	l.idle = time.AfterFunc(l.idleFor, l.idleExpired)
	return nil
}

// readStarted marks a wait on the upstream. A chunk returned by the previous
// read restarts the idle limit; time spent delivering it downstream does
// not count as upstream silence.
func (l *streamLimits) readStarted() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamOpen {
		return
	}
	l.reading = true
	if l.received {
		l.received = false
		l.deadline = time.Now().Add(l.idleFor)
	}
	l.idle.Reset(time.Until(l.deadline))
}

// readDone ends a wait on the upstream; gotData reports a non-empty chunk.
func (l *streamLimits) readDone(gotData bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reading = false
	l.received = l.received || gotData
}

func (l *streamLimits) idleExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamOpen || !l.reading {
		return // readStarted re-arms the timer for the next wait
	}
	if wait := time.Until(l.deadline); wait > 0 {
		l.idle.Reset(wait)
		return
	}
	l.cancel(errStreamIdleTimeout)
}

// streamShortEndWindow bounds the "overload" reading of a truncated stream:
// an upstream that limits or drops a request does so right after accepting it,
// while an account-level fault surfaces later in the exchange. The window is
// measured from the moment the event stream opened.
const streamShortEndWindow = 30 * time.Second

// endsShort reports whether the stream ended inside the short-end window, i.e.
// the upstream accepted the request and then dropped it without reaching a
// terminal event. Reads the phase lock so a late limit cannot race the answer.
//
// [返回] true 表示属于开流窗口内的短时断流；未开流或已停止时返回 false。
// 最近修改时间：2026-12-12；改动原因：配合 StreamTerminatedUpstream 区分短时断流。
func (l *streamLimits) endsShort() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.openedAt.IsZero() {
		return false
	}
	return time.Since(l.openedAt) <= streamShortEndWindow
}

func (l *streamLimits) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.phase = streamStopped
	l.ceiling.Stop()
	l.open.Stop()
	if l.idle != nil {
		l.idle.Stop()
	}
}

// openLimitCause returns the limit that ended a stream's opening, if any.
func openLimitCause(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, errStreamOpenTimeout) || errors.Is(cause, errMaxStreamDuration) {
		return cause
	}
	return nil
}

// streamStopMessage is the downstream error for a stream whose context ended.
func streamStopMessage(ctx context.Context) string {
	cause := context.Cause(ctx)
	for _, limit := range []error{errStreamOpenTimeout, errStreamIdleTimeout, errMaxStreamDuration} {
		if errors.Is(cause, limit) {
			return limit.Error()
		}
	}
	return "stream canceled"
}

func (m *Manager) pumpStreamContext(ctx context.Context, downID, upstreamID, outputFormat string, res *resolvedExecution, conv streamConverter, limits *streamLimits) {
	// 原生终结观测器：直接看上游原始字节，判定上游协议要求的终结事件到底有没有
	// 到达，避免把「上游已完整收尾」误判成断流。
	term := newTerminalTap(res.route.Protocol, outputFormat)
	var closeOnce sync.Once
	closeStreams := func(downErrMsg string) {
		closeOnce.Do(func() {
			// 先关下游流：宿主适配器看到流通道关闭就结算用量；若先关上游 HTTP 流，
			// 中转层收到终结事件后会立刻断开下游连接，宿主可能在流关闭前取消请求
			// 上下文，把已完成请求误记为 499。
			_ = m.bridge.StreamCloseDownstream(downID, downErrMsg)
			_ = m.bridge.StreamClose(upstreamID)
		})
	}
	defer closeStreams("")

	watchDone := make(chan struct{})
	watchExited := make(chan struct{})
	go func() {
		defer close(watchExited)
		select {
		case <-ctx.Done():
			closeStreams(streamStopMessage(ctx))
		case <-watchDone:
		}
	}()
	defer func() { close(watchDone); <-watchExited }()

	var (
		total          int64
		upstreamClosed bool
		convDone       bool
		emittedAny     bool // 已有事件真正发往客户端，决定半截流能否重试
	)
	for {
		limits.readStarted()
		payload, readErrMsg, closed, err := m.bridge.StreamRead(upstreamID)
		limits.readDone(len(payload) > 0)
		debugTrace("executor stream read chunk_len=%d closed=%t readErrMsg=%q err=%v", len(payload), closed, readErrMsg, err)
		upstreamClosed = closed
		if ctx.Err() != nil {
			closeStreams(streamStopMessage(ctx))
			return
		}
		if err != nil {
			closeStreams(errclass.Redact(err.Error()))
			return
		}
		if readErrMsg != "" {
			closeStreams(errclass.Redact(readErrMsg))
			return
		}
		total += int64(len(payload))
		if total > res.cfg.MaxResponseBytes {
			closeStreams(errclass.Redact("stream exceeded max-response-bytes"))
			return
		}
		term.observe(payload)
		events, done, convErr := conv.Feed(payload)
		if emitErr := m.emitAll(downID, events); emitErr != nil {
			closeStreams(errclass.Redact(emitErr.Error()))
			return
		}
		emittedAny = emittedAny || len(events) > 0
		if convErr != nil {
			closeStreams(errclass.Redact(convErr.Message))
			return
		}
		convDone = done
		if convDone || upstreamClosed {
			break
		}
	}
	debugTrace("executor stream loop end convDone=%t upstreamClosed=%t", convDone, upstreamClosed)
	if !convDone && upstreamClosed {
		// 上游发出终结事件后可能直接关流且尾行不带换行，收流时补扫一次缓冲区。
		term.flush()
		// 1. 先问上游是否真的发过它自己协议的原生终结事件。判据取自旁路
		//    观测到的原始字节，不依赖转换器对收尾形状的假设。
		terminalSeen := term.reached()
		// 2. 转换器在收尾时会把「已见过 stop_reason 但缺终结事件」当成兼容
		//    形态，自行合成一条成功终结帧（Responses 的 response.completed）
		//    并返回 nil 错误。这条合成的成功帧不是上游事实：上游这次连接被
		//    中途掐断，客户端却会看到完整答案与正常终止——这正是「日志无
		//    报错但会话突然断开」的形态。因此只有在确认上游发过原生终结
		//    事件之后，才允许把转换器补出来的收尾帧发往客户端。
		events, finishErr := conv.Finish()
		if !terminalSeen && finishErr == nil {
			// 3. 上游没发原生终结事件、转换器却自认收尾成功：这是一次截断，
			//    且转换器补出来的成功终结帧必须丢弃，不能让客户端以为这次
			//    推理正常结束。此时不发 events，直接按截断分类关闭下游。
			// 4. 分类沿用既有 §7 语义：短时断流且未向客户端发过任何事件时归为
			//    503 可重试，让宿主换号重试而不是把账号冷却掉；已经发过半截
			//    内容时保留原分类，避免重复投递。
			short := limits.endsShort() && !emittedAny
			terminated := errclass.StreamTerminatedUpstream(
				errclass.UpstreamOverload("upstream stream ended before its terminal event"),
				short, emittedAny)
			debugTrace("executor stream truncated class=%s status=%d retryable=%t emitted=%t short=%t",
				terminated.Class, terminated.StatusCode, terminated.Retryable, emittedAny, short)
			closeStreams(errclass.Redact(terminated.Message))
			return
		}
		// 5. 其余两种情形都允许把收尾帧发出去：上游已给出原生终结事件，或
		//    转换器自己报了收尾错误（此时它给的是错误帧而不是成功终结帧，
		//    已经产出的内容事件也不能被丢弃）。
		if emitErr := m.emitAll(downID, events); emitErr != nil {
			closeStreams(errclass.Redact(emitErr.Error()))
			return
		}
		if !terminalSeen {
			// 6. 上游没有原生终结事件且转换器报了「缺终结态」：这是一次截断，
			//    按上游故障收口，不能当成正常收尾。
			short := limits.endsShort() && !emittedAny
			terminated := errclass.StreamTerminatedUpstream(finishErr, short, emittedAny)
			debugTrace("executor stream terminated class=%s status=%d retryable=%t emitted=%t short=%t",
				terminated.Class, terminated.StatusCode, terminated.Retryable, emittedAny, short)
			closeStreams(errclass.Redact(terminated.Message))
			return
		}
		// 7. 上游已经发出原生终结事件，但转换器仍报了收尾错误：上游事实是完整的，
		//    但转换器没能把收尾形状补对（例如 Responses 的 response.completed
		//    合成失败）。此时错误不能被静默吞掉——吞掉会让下游收到一个既没有
		//    成功终结帧、又没有错误说明的半截流。转换器已产出的内容事件已在上方
		//    发出，这里只按原错误关闭下游。
		if finishErr != nil {
			debugTrace("executor stream finish error after terminal class=%v", finishErr)
			closeStreams(errclass.Redact(finishErr.Error()))
			return
		}
		// 8. 上游已经发出原生终结事件且转换器没有报错：本次交换在语义上完整，
		//    转换器补齐收尾形状是协议形状要求，不是上游事实。此处按正常收口，
		//    既不追加错误，也不把账号误判成上游故障。
		debugTrace("executor stream terminal observed upstream=%t convDone=%t", upstreamClosed, convDone)
	}
}

// emitAll feeds converted events downstream in order. StreamEmit is
// deadline-bounded (emitTimeout), so a host that stops draining the
// downstream stream surfaces here as an error; the pump loop treats that
// as a post-first-byte stream-fatal failure and runs fail(), whose
// Once-closer releases both streams.
func (m *Manager) emitAll(downStreamID string, events [][]byte) error {
	for _, evt := range events {
		if err := m.bridge.StreamEmit(downStreamID, evt); err != nil {
			return err
		}
	}
	return nil
}
