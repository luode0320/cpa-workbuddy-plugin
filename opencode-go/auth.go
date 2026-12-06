// auth.go implements the OAuth device-code login flow against the OpenCode
// console plus auth.refresh.
//
// Device flow shape (RFC 8628 style, OpenCode flavour):
//   POST {console}/auth/device/code   -> device_code + user_code + verification_uri
//   POST {console}/auth/device/token  -> polling, then access_token + refresh_token
//
// The console URL, client id and user agent are all configuration-driven so a
// regional mirror can be pointed at without a rebuild.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var pendingLoginStates sync.Map

type rpcAuthLoginStartRequest struct {
	pluginapi.AuthLoginStartRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthLoginPollRequest struct {
	pluginapi.AuthLoginPollRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthRefreshRequest struct {
	pluginapi.AuthRefreshRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type deviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type deviceTokenResponse struct {
	AccessToken  string  `json:"access_token"`
	RefreshToken string  `json:"refresh_token"`
	ExpiresIn    int     `json:"expires_in"`
	OrgID        *string `json:"org_id"`
	Error        string  `json:"error"`
}

type consoleUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type consoleOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type loginStatePayload struct {
	ConsoleURL string `json:"console_url"`
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
}

const defaultTokenLifetime = 2592000 // 30 days, used when the token response omits expires_in

func handleAuthLoginStart(raw []byte) ([]byte, error) {
	var req rpcAuthLoginStartRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	cfg := currentConfig()
	consoleURL := strings.TrimRight(cfg.ConsoleURL, "/")
	bodyBytes, _ := marshalJSONNoEscape(map[string]any{
		"client_id":          defaultOAuthClientID,
		"supports_org_scope": true,
	})
	resp, errHTTP := doHostHTTP(req.HostCallbackID, http.MethodPost, consoleURL+"/auth/device/code", http.Header{
		"Content-Type": []string{"application/json"},
		"Accept":       []string{"application/json"},
		"User-Agent":   []string{cfg.UserAgent},
	}, bodyBytes)
	if errHTTP != nil {
		return nil, fmt.Errorf("request OpenCode device code: %w", errHTTP)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenCode device code HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(resp.Body)))
	}
	var codeResp deviceCodeResponse
	if errUnmarshal := json.Unmarshal(resp.Body, &codeResp); errUnmarshal != nil {
		return nil, fmt.Errorf("decode OpenCode device code response: %w", errUnmarshal)
	}
	if strings.TrimSpace(codeResp.DeviceCode) == "" {
		return nil, fmt.Errorf("OpenCode device code response missing device_code")
	}

	verifyURL := strings.TrimSpace(codeResp.VerificationURIComplete)
	if verifyURL == "" {
		verifyURL = strings.TrimSpace(codeResp.VerificationURI)
	}
	if strings.HasPrefix(verifyURL, "/") {
		// verification_uri_complete is e.g. "/console/device?user_code=..." and is
		// relative to the console origin, not to the console path.
		origin := strings.TrimSuffix(consoleURL, "/console")
		verifyURL = origin + verifyURL
	}

	stateKey := sanitizeOAuthState(codeResp.DeviceCode, codeResp.UserCode)
	pendingLoginStates.Store(stateKey, loginStatePayload{
		ConsoleURL: consoleURL,
		DeviceCode: codeResp.DeviceCode,
		UserCode:   codeResp.UserCode,
	})

	expiresIn := codeResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 600
	}
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  providerID,
		URL:       verifyURL,
		State:     stateKey,
		ExpiresAt: time.Now().UTC().Add(time.Duration(expiresIn) * time.Second),
		Metadata: map[string]any{
			"device_code": codeResp.DeviceCode,
			"user_code":   codeResp.UserCode,
			"console_url": consoleURL,
			"interval":    codeResp.Interval,
		},
	})
}

// sanitizeOAuthState keeps the state key URL- and log-safe. The host echoes it
// back verbatim, so anything outside [A-Za-z0-9._-] is stripped.
func sanitizeOAuthState(deviceCode, userCode string) string {
	raw := strings.TrimSpace(deviceCode)
	if raw == "" {
		raw = "oc-" + strings.TrimSpace(userCode)
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 96 {
		out = out[:96]
	}
	if out == "" {
		out = fmt.Sprintf("oc-%d", time.Now().UnixNano())
	}
	return out
}

func handleAuthLoginPoll(raw []byte) ([]byte, error) {
	var req rpcAuthLoginPollRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	stateKey := strings.TrimSpace(req.State)
	var state loginStatePayload
	if loaded, ok := pendingLoginStates.Load(stateKey); ok {
		if typed, okTyped := loaded.(loginStatePayload); okTyped {
			state = typed
		}
	}
	// The host may poll from a fresh process after a restart: fall back to the
	// metadata it echoes back instead of failing the login.
	if state.DeviceCode == "" && req.Metadata != nil {
		state.DeviceCode = stringFromMap(req.Metadata, "device_code")
		state.UserCode = stringFromMap(req.Metadata, "user_code")
		state.ConsoleURL = stringFromMap(req.Metadata, "console_url")
	}
	if state.DeviceCode == "" {
		state.DeviceCode = stateKey
	}
	if state.DeviceCode == "" {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: "invalid login state",
		})
	}

	cfg := currentConfig()
	consoleURL := strings.TrimRight(firstNonEmpty(state.ConsoleURL, cfg.ConsoleURL), "/")
	pollBody, _ := marshalJSONNoEscape(map[string]any{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": state.DeviceCode,
		"client_id":   defaultOAuthClientID,
	})
	resp, errHTTP := doHostHTTP(req.HostCallbackID, http.MethodPost, consoleURL+"/auth/device/token", http.Header{
		"Content-Type": []string{"application/json"},
		"Accept":       []string{"application/json"},
		"User-Agent":   []string{cfg.UserAgent},
	}, pollBody)
	if errHTTP != nil {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: errHTTP.Error(),
		})
	}

	var tokenResp deviceTokenResponse
	if errUnmarshal := json.Unmarshal(resp.Body, &tokenResp); errUnmarshal != nil {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusPending,
			Message: "waiting for device authorization",
		})
	}

	if tokenResp.AccessToken == "" {
		switch strings.ToLower(strings.TrimSpace(tokenResp.Error)) {
		case "", "authorization_pending", "slow_down":
			msg := "Waiting for browser approval"
			if state.UserCode != "" {
				msg = fmt.Sprintf("Waiting for approval (code: %s)", state.UserCode)
			}
			return okEnvelope(pluginapi.AuthLoginPollResponse{
				Status:  pluginapi.AuthLoginStatusPending,
				Message: msg,
			})
		default:
			return okEnvelope(pluginapi.AuthLoginPollResponse{
				Status:  pluginapi.AuthLoginStatusError,
				Message: "Device authorization failed: " + tokenResp.Error,
			})
		}
	}

	cred, errComplete := completeOAuthCredential(req.HostCallbackID, consoleURL, tokenResp)
	if errComplete != nil {
		return okEnvelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: errComplete.Error(),
		})
	}
	pendingLoginStates.Delete(stateKey)
	authData := buildAuthDataFromCredential(cred, "", "")
	return okEnvelope(pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: "OpenCode Go login complete",
		Auth:    authData,
	})
}

// completeOAuthCredential enriches a fresh token with user/org identity and the
// detected plan tier. User and org lookups are best-effort: a successful token
// mint must not be discarded because an optional endpoint 404s.
func completeOAuthCredential(hostCallbackID, consoleURL string, tokenResp deviceTokenResponse) (storedCredential, error) {
	cfg := currentConfig()
	headers := http.Header{
		"Authorization": []string{"Bearer " + tokenResp.AccessToken},
		"Accept":        []string{"application/json"},
		"User-Agent":    []string{cfg.UserAgent},
	}

	var user consoleUser
	if userResp, errUser := doHostHTTP(hostCallbackID, http.MethodGet, consoleURL+"/api/user", headers, nil); errUser == nil && userResp.StatusCode == http.StatusOK {
		_ = json.Unmarshal(userResp.Body, &user)
	}

	var orgs []consoleOrg
	if orgsResp, errOrgs := doHostHTTP(hostCallbackID, http.MethodGet, consoleURL+"/api/orgs", headers, nil); errOrgs == nil && orgsResp.StatusCode == http.StatusOK {
		_ = json.Unmarshal(orgsResp.Body, &orgs)
	}

	var selectedOrg consoleOrg
	if tokenResp.OrgID != nil && strings.TrimSpace(*tokenResp.OrgID) != "" {
		targetOrg := strings.TrimSpace(*tokenResp.OrgID)
		selectedOrg.ID = targetOrg
		for _, o := range orgs {
			if o.ID == targetOrg {
				selectedOrg = o
				break
			}
		}
	} else if len(orgs) > 0 {
		// Deterministic pick so re-login on the same account lands on the same org.
		sort.Slice(orgs, func(i, j int) bool {
			if orgs[i].Name != orgs[j].Name {
				return orgs[i].Name < orgs[j].Name
			}
			return orgs[i].ID < orgs[j].ID
		})
		selectedOrg = orgs[0]
	}

	detectedPlan := probeAccountPlanTier(hostCallbackID, tokenResp.AccessToken, selectedOrg.ID)

	expiresIn := tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = defaultTokenLifetime
	}
	return storedCredential{
		Type:         providerID,
		AccessToken:  tokenResp.AccessToken,
		RefreshToken: tokenResp.RefreshToken,
		ExpiresAtMs:  time.Now().UTC().Add(time.Duration(expiresIn) * time.Second).UnixMilli(),
		ConsoleURL:   consoleURL,
		AccountID:    user.ID,
		Email:        user.Email,
		OrgID:        selectedOrg.ID,
		OrgName:      selectedOrg.Name,
		Plan:         detectedPlan,
	}, nil
}

func handleAuthRefresh(raw []byte) ([]byte, error) {
	var req rpcAuthRefreshRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	cred, okParse := parseStoredCredential(req.StorageJSON)
	if !okParse {
		return nil, fmt.Errorf("cannot parse OpenCode Go credential for refresh")
	}
	if strings.TrimSpace(cred.RefreshToken) == "" {
		// API-key credentials have nothing to refresh: re-project the same
		// credential so the host gets a well-formed response.
		authData := buildAuthDataFromCredential(cred, "", "")
		authData.ID = req.AuthID
		return okEnvelope(pluginapi.AuthRefreshResponse{
			Auth: authData,
		})
	}

	cfg := currentConfig()
	consoleURL := strings.TrimRight(firstNonEmpty(cred.ConsoleURL, cfg.ConsoleURL), "/")
	refreshBody, _ := marshalJSONNoEscape(map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": cred.RefreshToken,
		"client_id":     defaultOAuthClientID,
	})
	resp, errHTTP := doHostHTTP(req.HostCallbackID, http.MethodPost, consoleURL+"/auth/device/token", http.Header{
		"Content-Type": []string{"application/json"},
		"Accept":       []string{"application/json"},
		"User-Agent":   []string{cfg.UserAgent},
	}, refreshBody)
	if errHTTP != nil {
		return nil, fmt.Errorf("refresh OpenCode token: %w", errHTTP)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, statusError{
			code:       "refresh_failed",
			message:    fmt.Sprintf("refresh OpenCode token HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(resp.Body))),
			httpStatus: resp.StatusCode,
		}
	}

	var tokenResp deviceTokenResponse
	if errUnmarshal := json.Unmarshal(resp.Body, &tokenResp); errUnmarshal != nil || tokenResp.AccessToken == "" {
		return nil, fmt.Errorf("invalid OpenCode refresh token response")
	}

	cred.AccessToken = tokenResp.AccessToken
	if tokenResp.RefreshToken != "" {
		cred.RefreshToken = tokenResp.RefreshToken
	}
	expiresIn := tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = defaultTokenLifetime
	}
	cred.ExpiresAtMs = time.Now().UTC().Add(time.Duration(expiresIn) * time.Second).UnixMilli()
	if tokenResp.OrgID != nil && strings.TrimSpace(*tokenResp.OrgID) != "" {
		newOrg := strings.TrimSpace(*tokenResp.OrgID)
		if cred.OrgID != newOrg {
			cred.OrgID = newOrg
			cred.OrgName = newOrg
		}
	}

	authData := buildAuthDataFromCredential(cred, "", "")
	authData.ID = req.AuthID
	return okEnvelope(pluginapi.AuthRefreshResponse{
		Auth:             authData,
		NextRefreshAfter: authData.NextRefreshAfter,
	})
}

// doHostHTTP is the single outbound seam. The line format is PascalCase
// ({"StatusCode":..}) because pluginapi.HTTPResponse carries no JSON tags;
// adding snake_case tags would silently zero the status code.
func doHostHTTP(hostCallbackID, method, targetURL string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error) {
	payload := map[string]any{
		"host_callback_id": hostCallbackID,
		"method":           method,
		"url":              targetURL,
		"headers":          headers,
		"body":             body,
	}
	raw, errCall := callHost(pluginabi.MethodHostHTTPDo, payload)
	if errCall != nil {
		return pluginapi.HTTPResponse{}, errCall
	}
	var resp pluginapi.HTTPResponse
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return pluginapi.HTTPResponse{}, errUnmarshal
	}
	return resp, nil
}
