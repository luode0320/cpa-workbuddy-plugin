package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	loginTTL         = 10 * time.Minute
	callbackPath     = "/auth/callback"
	refreshSkew      = 10 * time.Minute
	sessionPollGrace = 30 * time.Second
)

// loginSession tracks one in-flight browser login. The LobsterAI portal
// validates redirect_uri against a loopback callback, so the plugin runs a
// short-lived listener inside the CPA process and exchanges the code there.
type loginSession struct {
	state        string
	uuid         string
	firstKeyfrom string
	port         int
	bindHost     string
	listener     net.Listener
	server       *http.Server
	expires      time.Time

	mu       sync.Mutex
	auth     *storedAuth
	err      error
	done     bool
	consumed bool
}

func (s *loginSession) setResult(sa *storedAuth, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.auth = sa
	s.err = err
	s.done = true
}

func (s *loginSession) result() (*storedAuth, error, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		return nil, nil, false
	}
	return s.auth, s.err, true
}

func (s *loginSession) close() {
	if s == nil {
		return
	}
	// Close the raw listener first: http.Server.Close only closes listeners it
	// has started serving, so a session superseded before its Serve goroutine
	// runs would otherwise leak the port.
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	if s.server != nil {
		_ = s.server.Close()
		s.server = nil
	}
	releaseFixedCallbackPort(s.port, s.state)
}

// fixedCallbackPortOwners maps a configured callback port to the state of the
// login session currently listening on it. Without this bookkeeping a second
// login attempt would hit EADDRINUSE, silently fall back to an ephemeral port,
// and produce a redirect_uri the operator's browser can never reach.
var (
	fixedCallbackPortMu     sync.Mutex
	fixedCallbackPortOwners = map[int]string{}
)

// claimFixedCallbackPort evicts a pending login that still holds the port so the
// next attempt can rebind it deterministically. The previous attempt is moot
// either way: a fixed-port deployment can only complete one callback at a time.
func claimFixedCallbackPort(port int) {
	if port <= 0 {
		return
	}
	fixedCallbackPortMu.Lock()
	prevState, ok := fixedCallbackPortOwners[port]
	delete(fixedCallbackPortOwners, port)
	fixedCallbackPortMu.Unlock()
	if !ok {
		return
	}
	v, found := loginState.Load(prevState)
	if !found {
		return
	}
	prev, _ := v.(*loginSession)
	if prev == nil {
		loginState.Delete(prevState)
		return
	}
	logWarn("superseded pending oauth login holding the fixed callback port", map[string]any{
		"port":  port,
		"state": shortState(prevState),
	})
	prev.close()
	loginState.Delete(prevState)
}

// registerFixedCallbackPort records the session now owning the port. The state
// guard in releaseFixedCallbackPort keeps a superseded session's teardown from
// evicting its replacement.
func registerFixedCallbackPort(port int, state string) {
	if port <= 0 || state == "" {
		return
	}
	fixedCallbackPortMu.Lock()
	fixedCallbackPortOwners[port] = state
	fixedCallbackPortMu.Unlock()
}

func releaseFixedCallbackPort(port int, state string) {
	if port <= 0 || state == "" {
		return
	}
	fixedCallbackPortMu.Lock()
	if fixedCallbackPortOwners[port] == state {
		delete(fixedCallbackPortOwners, port)
	}
	fixedCallbackPortMu.Unlock()
}

// shortState trims a login state for logging so the full value never lands in
// the log stream.
func shortState(state string) string {
	if len(state) <= 12 {
		return state
	}
	return state[:12] + "..."
}

// randomHex returns n random bytes hex-encoded.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// newUUID returns a random RFC 4122 v4 UUID, matching the desktop client's
// install fingerprint field.
func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return randomHex(16)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func nowMillis() string {
	return fmt.Sprintf("%d", time.Now().UnixMilli())
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

func handleParseAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	// 宿主在 auth.parse 下发当前配置摘要，路由判定需要据此知道本 provider
	// 拥有哪些别名。快照随配置变化刷新。
	rememberHostAliases(req.Host)
	sa, err := parseStored(req.RawJSON)
	if err != nil {
		// Not a LobsterAI credential — let the host try other providers.
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: toAuthData(sa)})
}

func handleStartLogin(raw []byte) ([]byte, error) {
	var req struct {
		Provider string         `json:"provider"`
		BaseURL  string         `json:"base_url"`
		Metadata map[string]any `json:"metadata"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	cfg := currentConfig()
	cli := newClient(cfg)

	state := randomHex(16)
	// The install fingerprint is resolved from persisted state, not generated per
	// login: the official client keeps one installation_uuid for the lifetime of
	// the installation, and a rotating value makes a re-authorised account look
	// like it moved to a new machine.
	installUUID, installKeyfrom := installationIdentity()
	ls := &loginSession{
		state:        state,
		uuid:         installUUID,
		firstKeyfrom: installKeyfrom,
		expires:      time.Now().Add(loginTTL),
		bindHost:     cfg.callbackBindHost(),
	}

	// Fixed port when configured (container deployments publish it); otherwise
	// an ephemeral port. Binding 0.0.0.0 makes the published port reachable
	// from the host browser instead of only inside the container namespace.
	fixedPort := cfg.callbackPort()
	claimFixedCallbackPort(fixedPort)

	addr := fmt.Sprintf("%s:%d", ls.bindHost, fixedPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil && fixedPort != 0 {
		logWarn("fixed oauth callback port unavailable, falling back to random port", map[string]any{
			"addr":  addr,
			"error": err.Error(),
		})
		addr = fmt.Sprintf("%s:0", ls.bindHost)
		ln, err = net.Listen("tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("login listener: %w", err)
	}
	ls.port = ln.Addr().(*net.TCPAddr).Port
	if fixedPort != 0 && ls.port == fixedPort {
		registerFixedCallbackPort(ls.port, state)
	}

	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if code := strings.TrimSpace(q.Get("code")); code != "" && strings.TrimSpace(q.Get("state")) == ls.state {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			sa, errExchange := cli.exchange(ctx, code, ls)
			cancel()
			ls.setResult(sa, errExchange)
			writeCallbackPage(w, errExchange)
			return
		}
		if errMsg := strings.TrimSpace(firstNonEmpty(q.Get("error_description"), q.Get("error"))); errMsg != "" {
			ls.setResult(nil, fmt.Errorf("login rejected: %s", errMsg))
			writeCallbackPage(w, fmt.Errorf("login rejected: %s", errMsg))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("授权回调参数无效，请重新发起登录"))
	})

	ls.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ls.listener = ln
	go func() { _ = ls.server.Serve(ln) }()
	go expireLoginSession(ls)

	loginState.Store(state, ls)

	// redirect_uri must use a loopback host because the portal validates it.
	// A fixed published port is advertised as-is; the host browser reaches it
	// through the docker port mapping.
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", ls.port, callbackPath)
	loginURL := fmt.Sprintf("%s/portal#/login?source=electron&redirect_uri=%s&state=%s",
		cfg.loginPortal(), urlQueryEscape(redirectURI), state)

	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerName,
		URL:       loginURL,
		State:     state,
		ExpiresAt: ls.expires.UTC(),
	})
}

// expireLoginSession tears down a listener whose flow was never completed so
// abandoned logins cannot leak ports or sessions.
func expireLoginSession(ls *loginSession) {
	timer := time.NewTimer(loginTTL + sessionPollGrace)
	defer timer.Stop()
	<-timer.C
	ls.close()
	loginState.Delete(ls.state)
}

func writeCallbackPage(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, "<html><body><h2>登录失败</h2><p>%s</p><p>可以关闭此页面，回到 CPA 面板重试。</p></body></html>", htmlEscape(err.Error()))
		return
	}
	_, _ = w.Write([]byte("<html><body><h2>登录成功，可以关闭此窗口了</h2><p>凭据已写入 CPA。</p></body></html>"))
}

func handlePollLogin(raw []byte) ([]byte, error) {
	var req pluginapi.AuthLoginPollRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return nil, fmt.Errorf("poll: empty state")
	}
	v, ok := loginState.Load(state)
	var ls *loginSession
	if ok {
		ls, _ = v.(*loginSession)
	}

	// Remote-browser fallback: when the panel's "回调 URL" box is used (or the
	// browser cannot reach the plugin's loopback listener), the host persists the
	// code as {authDir}/.oauth-<provider>-<state>.oauth. Consume it exactly like
	// the built-in providers do so both login paths work.
	if ls == nil || func() bool { _, _, done := ls.result(); return !done }() {
		if authDir := strings.TrimSpace(req.Host.AuthDir); authDir != "" {
			// The host names the credential directory here, which is the earliest
			// point a cold start can persist the install fingerprint.
			noteRuntimeAuthDir(authDir)
			if code, errCallback, found := readHostCallbackFile(authDir, state); found {
				if ls == nil {
					installUUID, installKeyfrom := installationIdentity()
					ls = &loginSession{
						state:        state,
						uuid:         installUUID,
						firstKeyfrom: installKeyfrom,
						expires:      time.Now().Add(loginTTL),
					}
					loginState.Store(state, ls)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				if errCallback != nil {
					cancel()
					ls.setResult(nil, errCallback)
				} else {
					sa, errExchange := newClient(currentConfig()).exchange(ctx, code, ls)
					cancel()
					ls.setResult(sa, errExchange)
				}
			}
		}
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
			Message: "waiting for login",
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

	ls.mu.Lock()
	alreadyConsumed := ls.consumed
	ls.consumed = true
	ls.mu.Unlock()
	if alreadyConsumed {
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

func handleRefreshAuth(raw []byte) ([]byte, error) {
	var req pluginapi.AuthRefreshRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	sa, err := parseStored(req.StorageJSON)
	if err != nil {
		return nil, fmt.Errorf("refresh: %w", err)
	}
	if strings.TrimSpace(sa.Auth.RefreshToken) == "" {
		return nil, fmt.Errorf("refresh: credential has no refreshToken")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := newClient(currentConfig()).refresh(ctx, sa); err != nil {
		return nil, fmt.Errorf("refresh: %w", err)
	}
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             toAuthData(sa),
		NextRefreshAfter: nextRefreshAfter(sa),
	})
}

// callbackFilePayload mirrors the host's .oauth callback file written by
// POST /v0/management/oauth-callback.
type callbackFilePayload struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Error string `json:"error"`
}

// readHostCallbackFile reads and consumes the host-written OAuth callback file
// for this plugin. found reports whether a file existed; err carries a
// user-facing failure from the callback payload.
func readHostCallbackFile(authDir, state string) (code string, err error, found bool) {
	path := filepath.Join(authDir, fmt.Sprintf(".oauth-%s-%s.oauth", providerName, state))
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		return "", nil, false
	}
	// The host writes atomically (temp + rename), so a successful read is whole.
	_ = os.Remove(path)
	var payload callbackFilePayload
	if errUnmarshal := json.Unmarshal(raw, &payload); errUnmarshal != nil {
		return "", fmt.Errorf("invalid oauth callback payload: %w", errUnmarshal), true
	}
	if msg := strings.TrimSpace(payload.Error); msg != "" {
		return "", fmt.Errorf("login rejected: %s", msg), true
	}
	code = strings.TrimSpace(payload.Code)
	if code == "" {
		return "", fmt.Errorf("oauth callback carried no code"), true
	}
	return code, nil, true
}

func urlQueryEscape(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var out []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' || c == ':':
			out = append(out, c)
		default:
			out = append(out, '%', hexDigits[c>>4], hexDigits[c&0x0f])
		}
	}
	return string(out)
}

func htmlEscape(s string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return replacer.Replace(s)
}

func closeAllLoginSessions() {
	loginState.Range(func(_, value any) bool {
		if ls, ok := value.(*loginSession); ok {
			ls.close()
		}
		return true
	})
}
