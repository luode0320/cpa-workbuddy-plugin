// quota_official.go reads the authoritative allowance meters from upstream.
//
// GET {inference_base}/v1/usage returns one meter per limit:
//
//	{"usage":{"rolling":{"status":"ok","percent":30,"resetsAt":"..."},
//	          "weekly":{...},"monthly":{...}}}
//
// This is the only source that knows the real reset instants (the 5h window
// starts at first use, the weekly window resets Monday 00:00 UTC) and the true
// share of the plan's single shared allowance. Local telemetry stays as the
// fallback: it can only approximate percentages from published per-model caps.
package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

// officialMeter is one limit meter from /v1/usage.
type officialMeter struct {
	Status   string
	Percent  float64
	ResetsAt string
}

// officialUsage bundles the three meters plus why they are missing, if so.
type officialUsage struct {
	Rolling officialMeter
	Weekly  officialMeter
	Monthly officialMeter
	Err     string
}

// OfficialMeter is the JSON shape the panel consumes.
func (m officialMeter) view() map[string]any {
	return map[string]any{
		"status":    m.Status,
		"percent":   round1(m.Percent),
		"resets_at": m.ResetsAt,
	}
}

func (u officialUsage) available() bool {
	return u.Err == "" && (u.Rolling.Status != "" || u.Weekly.Status != "" || u.Monthly.Status != "")
}

func (u officialUsage) view() map[string]any {
	if !u.available() {
		return nil
	}
	return map[string]any{
		"rolling": u.Rolling.view(),
		"weekly":  u.Weekly.view(),
		"monthly": u.Monthly.view(),
	}
}

// officialUsageTTL keeps a 60s panel refresh from turning into a per-second
// upstream poll across every credential.
const officialUsageTTL = 60 * time.Second

var officialUsageCache = struct {
	sync.Mutex
	at    map[string]time.Time
	items map[string]officialUsage
}{at: map[string]time.Time{}, items: map[string]officialUsage{}}

// officialUsageFor returns the cached meters for one credential, refreshing
// them at most once per TTL. Failures are cached for the same period so an
// expired token does not produce a request storm.
func officialUsageFor(entry hostAuthEntry) officialUsage {
	key := firstNonEmpty(entry.AuthIndex, entry.ID, entry.Name)
	if key == "" {
		return officialUsage{Err: "credential has no identity"}
	}
	officialUsageCache.Lock()
	if at, ok := officialUsageCache.at[key]; ok && time.Since(at) < officialUsageTTL {
		cached := officialUsageCache.items[key]
		officialUsageCache.Unlock()
		return cached
	}
	officialUsageCache.Unlock()

	usage := fetchOfficialUsage(entry)

	officialUsageCache.Lock()
	officialUsageCache.at[key] = time.Now()
	officialUsageCache.items[key] = usage
	officialUsageCache.Unlock()
	return usage
}

// fetchOfficialUsage performs the upstream call. It never returns an error:
// the panel shows local estimates whenever the meters are unavailable.
func fetchOfficialUsage(entry hostAuthEntry) officialUsage {
	cred, okParse := parseStoredCredential([]byte(entry.JSON))
	if !okParse {
		return officialUsage{Err: "credential is not parseable"}
	}
	token := firstNonEmpty(cred.AccessToken, cred.APIKey)
	if token == "" {
		return officialUsage{Err: "credential has no access token"}
	}
	url := strings.TrimRight(currentConfig().InferenceBaseURL, "/") + "/v1/usage"
	resp, errHTTP := doHostHTTP("", http.MethodGet, url, http.Header{
		"Authorization": []string{"Bearer " + token},
		"Accept":        []string{"application/json"},
		"User-Agent":    []string{currentConfig().UserAgent},
	}, nil)
	if errHTTP != nil {
		return officialUsage{Err: errHTTP.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return officialUsage{Err: fmt.Sprintf("upstream http %d", resp.StatusCode)}
	}
	return parseOfficialUsage(resp.Body)
}

// parseOfficialUsage reads the three meters, tolerating an extra envelope so a
// future {"data":{...}} wrapper does not blank the panel.
func parseOfficialUsage(body []byte) officialUsage {
	root := gjson.ParseBytes(body)
	if !root.Get("usage").Exists() {
		if nested := root.Get("data.usage"); nested.Exists() {
			root = nested
		}
	}
	read := func(name string) officialMeter {
		node := root.Get("usage." + name)
		if !node.Exists() {
			node = root.Get(name)
		}
		return officialMeter{
			Status:   strings.TrimSpace(node.Get("status").String()),
			Percent:  node.Get("percent").Float(),
			ResetsAt: strings.TrimSpace(node.Get("resetsAt").String()),
		}
	}
	out := officialUsage{Rolling: read("rolling"), Weekly: read("weekly"), Monthly: read("monthly")}
	if !out.available() {
		out.Err = "usage meters missing in response"
	}
	return out
}
