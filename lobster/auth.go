package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// storedAuth is the on-disk shape of one LobsterAI credential. It matches the
// nested {auth,account} layout written by upstream lobsterai2api and accepted
// (with obvious omissions tolerated) by the official desktop client.
type storedAuth struct {
	Auth    storedTokens  `json:"auth"`
	Account storedAccount `json:"account"`
	// Note is the host-rendered credential remark (e.g. current credit balance).
	Note string `json:"note,omitempty"`
}

type storedTokens struct {
	AccessToken   string `json:"accessToken"`
	RefreshToken  string `json:"refreshToken"`
	ExpiresAt     int64  `json:"expiresAt"`
	UUID          string `json:"uuid,omitempty"`
	FirstKeyfrom  string `json:"firstKeyfrom,omitempty"`
	LatestKeyfrom string `json:"latestKeyfrom,omitempty"`
}

type storedAccount struct {
	UID      string `json:"uid"`
	UserID   string `json:"userId,omitempty"`
	Nickname string `json:"nickname,omitempty"`
}

// parseStored accepts both the nested {auth,account} form and the flat
// accessToken/uid form, mirroring upstream lobsterai2api's dual-shape parser.
func parseStored(raw []byte) (*storedAuth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	var sa storedAuth
	if _, nested := probe["auth"]; nested {
		if err := json.Unmarshal(raw, &sa); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
	} else {
		var flat struct {
			storedTokens
			UID      string `json:"uid"`
			UserID   string `json:"userId"`
			Nickname string `json:"nickname"`
		}
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		sa = storedAuth{
			Auth:    flat.storedTokens,
			Account: storedAccount{UID: flat.UID, UserID: flat.UserID, Nickname: flat.Nickname},
		}
		// The flat form keeps the remark at top level. Dropping it here made the
		// credit-note shortcut unable to read its own previous write on such
		// credentials, so every background round rewrote the file.
		var flatNote struct {
			Note string `json:"note"`
		}
		if err := json.Unmarshal(raw, &flatNote); err == nil {
			sa.Note = flatNote.Note
		}
	}
	if strings.TrimSpace(sa.Auth.AccessToken) == "" {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	if strings.TrimSpace(sa.Account.UID) == "" {
		sa.Account.UID = deriveUID(sa.Auth.AccessToken)
	}
	return &sa, nil
}

// deriveUID falls back to a stable synthetic account id when the auth blob
// carries no uid (hand-imported flat credentials). The value must NOT carry the
// authFilePrefix — toAuthData adds it exactly once when building the filename.
func deriveUID(accessToken string) string {
	sum := sha256Hex(accessToken)
	if len(sum) > 16 {
		sum = sum[:16]
	}
	return "anon-" + sum
}

// displayName is the user-facing label rendered by the Management Center.
func (sa *storedAuth) displayName() string {
	if sa == nil {
		return ""
	}
	if strings.TrimSpace(sa.Account.Nickname) != "" {
		return sa.Account.Nickname
	}
	if strings.TrimSpace(sa.Account.UID) != "" {
		return sa.Account.UID
	}
	return "LobsterAI"
}

// needsRefresh reports whether the access token expires within within.
func (sa *storedAuth) needsRefresh(within time.Duration) bool {
	if sa == nil {
		return true
	}
	if sa.Auth.ExpiresAt <= 0 {
		if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
			return time.Now().Add(within).Unix() >= exp
		}
		return false
	}
	return time.Now().Add(within).Unix() >= sa.Auth.ExpiresAt
}

// jwtExpiry decodes the exp claim of a JWT payload without verifying it.
func jwtExpiry(token string) int64 {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return 0
	}
	return claims.Exp
}

// toAuthData wraps the credential for the host. ID stays stable per account so
// multiple LobsterAI logins coexist as separate CPA credentials.
//
// Metadata must carry the four refresh-scheduling keys below. The host's
// auto-refresh loop (nextRefreshCheckAt / shouldRefresh) resolves a trigger in
// this order: NextRefreshAfter -> RefreshEvaluator(Runtime) ->
// refresh_interval_seconds -> ProviderRefreshLead. Lobster is not registered in
// the host's refreshLeadFactories (codex/claude/antigravity/kimi/xai/copilot/
// devin/meta only) and exposes no RefreshEvaluator, so without
// refresh_interval_seconds the third step returns nothing and the fourth
// returns nil: the credential is dropped from the refresh heap the moment its
// one-shot NextRefreshAfter elapses, without ever calling RefreshAuth. The
// access token then simply expires upstream.
//
// access_token / refresh_token are what authHasRefreshCredential reads, so they
// also enable the host's 401 fallback refresh (tryRefreshAfterUnauthorized) and
// make HostAuthFileEntry render an expiry column instead of a blank one.
//
// expires_at lets the host's authPreferredInterval branch compare remaining
// lifetime against the interval instead of relying on LastRefreshedAt alone.
// After a successful refresh the host clears NextRefreshAfter unconditionally
// and re-derives the next slot from LastRefreshedAt + interval, so this key is
// refreshed on every RefreshAuth round-trip and cannot go stale.
func toAuthData(sa *storedAuth) pluginapi.AuthData {
	storage, _ := json.Marshal(sa)
	uid := strings.TrimSpace(sa.Account.UID)
	if uid == "" {
		uid = "default"
	}
	fileName := authFilePrefix + uid + ".json"
	label := strings.TrimSpace(sa.displayName())
	metadata := map[string]any{
		"type":     providerName,
		"uid":      uid,
		"nickname": sa.Account.Nickname,
		"disabled": false,
		"note":     sa.Note,
	}
	// Only advertise the renewal contract on credentials that can actually renew.
	// Declaring refresh_interval_seconds without a refresh token would make the
	// host schedule a credential whose RefreshAuth is guaranteed to fail, turning
	// a parked credential into a source of repeated refresh errors.
	if token := strings.TrimSpace(sa.Auth.AccessToken); token != "" {
		metadata["access_token"] = token
	}
	if token := strings.TrimSpace(sa.Auth.RefreshToken); token != "" {
		metadata["refresh_token"] = token
		metadata["refresh_interval_seconds"] = refreshIntervalSeconds()
	}
	if exp := sa.Auth.ExpiresAt; exp > 0 {
		metadata["expires_at"] = exp
	} else if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
		metadata["expires_at"] = exp
	}
	return pluginapi.AuthData{
		Provider:         providerName,
		ID:               fileName,
		FileName:         fileName,
		Label:            label,
		StorageJSON:      storage,
		Metadata:         metadata,
		NextRefreshAfter: nextRefreshAfter(sa),
	}
}

// nextRefreshAfter tells the host when to run AuthProvider.RefreshAuth again.
// Tokens that cannot be refreshed are parked far in the future so the host does
// not spin on them.
//
// For refreshable credentials the first check is scheduled at now+interval
// rather than at expiresAt-skew. Waiting for the last ten minutes of a ~30 day
// lifetime would leave a single renewal attempt; starting the cadence at 24h
// gives the host ~29 chances to succeed before the access token actually dies.
func nextRefreshAfter(sa *storedAuth) time.Time {
	now := time.Now().UTC()
	if sa == nil {
		return now.Add(24 * time.Hour)
	}
	if strings.TrimSpace(sa.Auth.RefreshToken) == "" {
		return now.Add(30 * 24 * time.Hour)
	}
	due := now.Add(time.Duration(refreshIntervalSeconds()) * time.Second)
	expiry := int64(0)
	if sa.Auth.ExpiresAt > 0 {
		expiry = sa.Auth.ExpiresAt
	} else if exp := jwtExpiry(sa.Auth.AccessToken); exp > 0 {
		expiry = exp
	}
	if expiry > 0 {
		if lastChance := time.Unix(expiry, 0).UTC().Add(-refreshSkew); lastChance.Before(due) {
			due = lastChance
		}
	}
	return due
}

// isLobsterAuthEntry reports whether a host auth entry belongs to this plugin.
//
// The filename prefix is the only reliable discriminator: older auth files may
// lack a type/provider field, and EqualFold("", providerName) would then wrongly
// exclude them. Never derive the prefix from providerName.
func isLobsterAuthEntry(e pluginapi.HostAuthFileEntry) bool {
	if strings.EqualFold(strings.TrimSpace(e.Provider), providerName) ||
		strings.EqualFold(strings.TrimSpace(e.Type), providerName) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.Name)), authFilePrefix)
}
