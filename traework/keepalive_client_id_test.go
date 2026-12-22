package main

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestKeepaliveExchangeFallsBackToBrowserClientIDOnMismatch(t *testing.T) {
	origDo := hostHTTPDoFn
	t.Cleanup(func() { hostHTTPDoFn = origDo })

	var seenClientIDs []string
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		raw, _ := io.ReadAll(req.Body)
		var payload map[string]string
		_ = json.Unmarshal(raw, &payload)
		cid := payload["ClientID"]
		seenClientIDs = append(seenClientIDs, cid)
		if cid == oauthClientID {
			return &hostHTTPResponse{
				StatusCode: http.StatusBadRequest,
				Body:       []byte(`{"ResponseMetadata":{"Error":{"Code":"10101","Data":{"__Message.error":"refresh token is not matched to the client"}}}}`),
			}, nil
		}
		return &hostHTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"Result":{"Token":"new-access-tok","RefreshToken":"new-refresh-tok","TokenExpireAt":1800000000000}}`),
		}, nil
	}

	sa := &traeAuth{RefreshToken: "rt-browser", UserID: "u-1"}
	cred, err := keepaliveExchange(sa)
	if err != nil {
		t.Fatalf("expected fallback to succeed, got err=%v", err)
	}
	if cred.Token != "new-access-tok" {
		t.Fatalf("unexpected token %q", cred.Token)
	}
	if sa.OAuthClientID != browserLoginClientID {
		t.Fatalf("expected OAuthClientID=%q, got %q", browserLoginClientID, sa.OAuthClientID)
	}
	if len(seenClientIDs) != 2 || seenClientIDs[0] != oauthClientID || seenClientIDs[1] != browserLoginClientID {
		t.Fatalf("unexpected ClientID sequence: %v", seenClientIDs)
	}
}

func TestKeepaliveExchangeUsesPersistedClientIDDirectly(t *testing.T) {
	origDo := hostHTTPDoFn
	t.Cleanup(func() { hostHTTPDoFn = origDo })

	var calls int
	hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
		calls++
		raw, _ := io.ReadAll(req.Body)
		var payload map[string]string
		_ = json.Unmarshal(raw, &payload)
		if payload["ClientID"] != browserLoginClientID {
			t.Fatalf("expected persisted ClientID %q, got %q", browserLoginClientID, payload["ClientID"])
		}
		return &hostHTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"Result":{"Token":"direct-tok","RefreshToken":"direct-rt"}}`),
		}, nil
	}

	sa := &traeAuth{RefreshToken: "rt-browser", UserID: "u-1", OAuthClientID: browserLoginClientID}
	if _, err := keepaliveExchange(sa); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
}

func TestKeepaliveExchangeDoesNotFallbackOn401Or429(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		origDo := hostHTTPDoFn
		var calls int
		hostHTTPDoFn = func(req *http.Request) (*hostHTTPResponse, error) {
			calls++
			return &hostHTTPResponse{StatusCode: code, Body: []byte(`{"error":"rejected"}`)}, nil
		}
		_, err := keepaliveExchange(&traeAuth{RefreshToken: "rt", UserID: "u-1"})
		hostHTTPDoFn = origDo
		if err == nil {
			t.Fatalf("status %d: expected error", code)
		}
		if calls != 1 {
			t.Fatalf("status %d: expected 1 call without fallback, got %d", code, calls)
		}
	}
}

func TestFoldKeepaliveIntoDocPersistsClientIDAndClearsStaleDeadNote(t *testing.T) {
	base := []byte(`{"token":"old","note":"Session expired (refresh token dead): re-login required","disabled":false}`)
	sa := &traeAuth{
		Token:         "new",
		RefreshToken:  "rt-new",
		RefreshedAt:   "2026-12-21T11:25:00Z",
		OAuthClientID: browserLoginClientID,
	}
	out := foldKeepaliveIntoDoc(base, sa)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["oauthClientId"] != browserLoginClientID {
		t.Fatalf("expected oauthClientId=%q, got %v", browserLoginClientID, doc["oauthClientId"])
	}
	if _, exists := doc["note"]; exists {
		t.Fatalf("expected stale dead note to be cleared, got %v", doc["note"])
	}

	customBase := []byte(`{"token":"old","note":"my custom operator note"}`)
	out2 := foldKeepaliveIntoDoc(customBase, sa)
	var doc2 map[string]any
	_ = json.Unmarshal(out2, &doc2)
	if doc2["note"] != "my custom operator note" {
		t.Fatalf("expected custom note preserved, got %v", doc2["note"])
	}
}
