// credential.go owns the stored credential shape: parsing incoming auth JSON,
// rebuilding the host AuthData from it, and reading the two values the executor
// needs (token + org id).
//
// The parse path is deliberately lenient: OpenCode CLI writes its own native
// credential shape (access/refresh under metadata.server), so both that and our
// canonical shape must be accepted.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// opencodeAuthPrefix is the auth-file prefix owned by this plugin. It must be
// an independent constant: deriving it from providerID couples two unrelated
// identities, and any mismatch silently filters every credential out of the
// host auth list.
//
// It must also differ from every other installed OpenCode plugin. The
// third-party opencode-go-oauth plugin writes "opencode-go-<email>.json"; an
// earlier build of this plugin used the same prefix, so both plugins derived
// the same file name for the same account and the second login overwrote the
// first plugin's credential.
const opencodeAuthPrefix = "opencode-provider-"

// storedCredential is the on-disk auth JSON shape.
type storedCredential struct {
	Type         string `json:"type"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	APIKey       string `json:"api_key,omitempty"`
	ExpiresAtMs  int64  `json:"expires_at_ms,omitempty"`
	ConsoleURL   string `json:"console_url,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	Email        string `json:"email,omitempty"`
	OrgID        string `json:"org_id,omitempty"`
	OrgName      string `json:"org_name,omitempty"`
	Plan         string `json:"plan,omitempty"`
	Note         string `json:"note,omitempty"`
}

func handleAuthParse(raw []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	cred, okParse := parseStoredCredential(req.RawJSON)
	if !okParse {
		return okEnvelope(pluginapi.AuthParseResponse{Handled: false})
	}
	authData := buildAuthDataFromCredential(cred, req.FileName, req.Path)
	return okEnvelope(pluginapi.AuthParseResponse{
		Handled: true,
		Auth:    authData,
	})
}

// parseStoredCredential accepts three shapes:
//  1. our canonical credential (type = pluginID / providerID / opencode / opencode_go),
//  2. OpenCode CLI's native shape (metadata.server contains opencode.ai + access),
//  3. any object carrying an access token or API key plus a recognisable type.
func parseStoredCredential(rawJSON []byte) (storedCredential, bool) {
	trimmed := bytes.TrimSpace(rawJSON)
	if len(trimmed) == 0 {
		return storedCredential{}, false
	}
	var raw map[string]any
	if errUnmarshal := json.Unmarshal(trimmed, &raw); errUnmarshal != nil || raw == nil {
		return storedCredential{}, false
	}
	rawType := strings.ToLower(strings.TrimSpace(stringFromMap(raw, "type", "provider")))
	// "opencode-go" is deliberately NOT accepted: that is the type written by
	// the third-party opencode-go-oauth plugin. Accepting it made auth.parse
	// claim another plugin's credentials, which then showed up under whichever
	// plugin happened to be asked first.
	isOpenCodeType := rawType == pluginID || rawType == providerID ||
		rawType == "opencode" || rawType == "opencode_go"
	if !isOpenCodeType {
		// OpenCode CLI's native credential shape.
		if meta, ok := raw["metadata"].(map[string]any); ok {
			srv := stringFromMap(meta, "server")
			if strings.Contains(strings.ToLower(srv), "opencode.ai") && stringFromMap(raw, "access") != "" {
				isOpenCodeType = true
			}
		}
	}
	if !isOpenCodeType {
		return storedCredential{}, false
	}

	cred := storedCredential{
		Type:         providerID,
		AccessToken:  firstNonEmpty(stringFromMap(raw, "access_token", "access")),
		RefreshToken: firstNonEmpty(stringFromMap(raw, "refresh_token", "refresh")),
		APIKey:       firstNonEmpty(stringFromMap(raw, "api_key", "key")),
		ConsoleURL:   firstNonEmpty(stringFromMap(raw, "console_url", "server"), currentConfig().ConsoleURL),
		AccountID:    stringFromMap(raw, "account_id", "accountID"),
		Email:        stringFromMap(raw, "email"),
		OrgID:        stringFromMap(raw, "org_id", "orgID", "project_id"),
		OrgName:      stringFromMap(raw, "org_name", "orgName"),
		Plan:         normalizePlanTier(stringFromMap(raw, "plan", "plan_type")),
		Note:         stringFromMap(raw, "note"),
	}
	if meta, ok := raw["metadata"].(map[string]any); ok {
		cred.ConsoleURL = firstNonEmpty(stringFromMap(meta, "server"), cred.ConsoleURL)
		cred.AccountID = firstNonEmpty(cred.AccountID, stringFromMap(meta, "accountID", "account_id"))
		cred.Email = firstNonEmpty(cred.Email, stringFromMap(meta, "email"))
		cred.OrgID = firstNonEmpty(cred.OrgID, stringFromMap(meta, "orgID", "org_id"))
		cred.OrgName = firstNonEmpty(cred.OrgName, stringFromMap(meta, "orgName", "org_name"))
	}
	if expMs := int64FromMap(raw, "expires_at_ms", "expires"); expMs > 0 {
		cred.ExpiresAtMs = expMs
	} else if expStr := stringFromMap(raw, "expires_at", "expired"); expStr != "" {
		if t, errParse := time.Parse(time.RFC3339, expStr); errParse == nil {
			cred.ExpiresAtMs = t.UnixMilli()
		}
	}
	if cred.AccessToken == "" && cred.APIKey == "" {
		return storedCredential{}, false
	}
	return cred, true
}

// buildAuthDataFromCredential projects a stored credential onto the host
// AuthData contract. Two invariants matter:
//   - attributes.api_key must carry the bearer token so cliproxy authorises the
//     outbound call without reaching into storage;
//   - metadata.refresh_token is what makes the host schedule auth.refresh, so it
//     is only written when a refresh token actually exists.
func buildAuthDataFromCredential(cred storedCredential, fileName, path string) pluginapi.AuthData {
	cred.Type = providerID
	if cred.ConsoleURL == "" {
		cred.ConsoleURL = currentConfig().ConsoleURL
	}
	label := firstNonEmpty(cred.Email, cred.OrgName, "OpenCode Go")
	if cred.OrgName != "" && cred.Email != "" && !strings.EqualFold(cred.OrgName, cred.Email) {
		label = fmt.Sprintf("%s (%s)", cred.Email, cred.OrgName)
	}
	if strings.TrimSpace(fileName) == "" {
		slug := sanitizeFileNamePart(firstNonEmpty(cred.Email, cred.OrgID, "account"))
		fileName = fmt.Sprintf("%s%s.json", opencodeAuthPrefix, slug)
	}
	id := strings.TrimSpace(fileName)
	if id == "" {
		id = strings.TrimSpace(path)
	}
	if id == "" {
		id = opencodeAuthPrefix + "account.json"
	}

	storageMap := map[string]any{
		"type":          providerID,
		"access_token":  cred.AccessToken,
		"refresh_token": cred.RefreshToken,
		"api_key":       cred.APIKey,
		"expires_at_ms": cred.ExpiresAtMs,
		"console_url":   cred.ConsoleURL,
		"account_id":    cred.AccountID,
		"email":         cred.Email,
		"org_id":        cred.OrgID,
		"org_name":      cred.OrgName,
	}
	if cred.Plan != "" {
		storageMap["plan"] = cred.Plan
	}
	if cred.Note != "" {
		storageMap["note"] = cred.Note
	}
	var nextRefresh time.Time
	if cred.ExpiresAtMs > 0 {
		expTime := time.UnixMilli(cred.ExpiresAtMs).UTC()
		storageMap["expired"] = expTime.Format(time.RFC3339)
		if cred.RefreshToken != "" {
			const refreshLead = 5 * time.Minute
			nextRefresh = expTime.Add(-refreshLead)
			if nextRefresh.Before(time.Now().UTC()) {
				nextRefresh = time.Now().UTC().Add(10 * time.Second)
			}
		}
	} else if cred.RefreshToken != "" {
		// Unknown expiry: refresh right away; the refresh response sets a real one.
		nextRefresh = time.Now().UTC().Add(10 * time.Second)
	}
	storageBytes, _ := marshalJSONNoEscape(storageMap)

	token := firstNonEmpty(cred.AccessToken, cred.APIKey)
	attrs := map[string]string{
		"api_key":           token,
		"header:User-Agent": currentConfig().UserAgent,
	}
	if cred.OrgID != "" {
		attrs["org_id"] = cred.OrgID
		attrs["header:x-opencode-org-id"] = cred.OrgID
	}
	if cred.Email != "" {
		attrs["email"] = cred.Email
	}
	if cred.Plan != "" {
		attrs["plan_type"] = cred.Plan
	}
	attrs["header:x-opencode-session"] = currentConfig().SessionID

	meta := map[string]any{
		"type":       providerID,
		"email":      cred.Email,
		"project_id": cred.OrgID,
		"account":    cred.OrgName,
	}
	if cred.Plan != "" {
		meta["plan"] = cred.Plan
	}
	if cred.RefreshToken != "" {
		// The host only refreshes after an upstream 401 when metadata carries
		// refresh_token.
		meta["refresh_token"] = cred.RefreshToken
	}
	if cred.ExpiresAtMs > 0 {
		meta["expired"] = time.UnixMilli(cred.ExpiresAtMs).UTC().Format(time.RFC3339)
	}

	return pluginapi.AuthData{
		Provider:         providerID,
		ID:               id,
		FileName:         fileName,
		Label:            label,
		StorageJSON:      storageBytes,
		Metadata:         meta,
		Attributes:       attrs,
		NextRefreshAfter: nextRefresh,
	}
}

// extractAuthCredentials resolves the bearer token and org id from either the
// storage JSON or the attribute bag. Storage wins because the executor receives
// attributes from the host cache, which can lag behind a fresh refresh.
func extractAuthCredentials(storageJSON []byte, attrs map[string]string) (token, orgID string) {
	if cred, ok := parseStoredCredential(storageJSON); ok {
		token = firstNonEmpty(cred.AccessToken, cred.APIKey)
		orgID = cred.OrgID
	}
	if attrs != nil {
		if token == "" {
			token = strings.TrimSpace(attrs["api_key"])
		}
		if orgID == "" {
			orgID = firstNonEmpty(attrs["org_id"], attrs["header:x-opencode-org-id"])
		}
	}
	return token, orgID
}

// resolveSessionHeader keeps downstream session affinity: the client's own
// session header wins, then the request metadata, then the plugin default.
func resolveSessionHeader(headers http.Header, metadata map[string]any) string {
	if headers != nil {
		for _, key := range []string{"x-opencode-session", "X-Session-Affinity", "X-Claude-Code-Session-Id", "Session_id", "X-Session-Id"} {
			if val := strings.TrimSpace(headers.Get(key)); val != "" {
				return val
			}
		}
	}
	if metadata != nil {
		for _, key := range []string{"execution_session_id", "session_id"} {
			if val, ok := metadata[key].(string); ok && strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	return currentConfig().SessionID
}

func sanitizeFileNamePart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == '@' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if out == "" {
		return "account"
	}
	return out
}

func stringFromMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, okStr := v.(string); okStr && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func int64FromMap(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch typed := v.(type) {
			case float64:
				return int64(typed)
			case int64:
				return typed
			case int:
				return int64(typed)
			case json.Number:
				if n, err := typed.Int64(); err == nil {
					return n
				}
			}
		}
	}
	return 0
}

func firstPositiveInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
