package main

import (
	"testing"
	"time"
)

// TestSharedAllowanceSumsModelShares pins the docs' arithmetic: on Go the paid
// models share one allowance, and a model's monthly cap is "what you get if you
// only used this model". $1.50 on a $15 model and $6 on a $60 model are each
// 10%, so together they consume 20% — not 0.2% of a summed $1110 price list.
func TestSharedAllowanceSumsModelShares(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	oldest := now.Add(-30 * time.Minute)
	perModel := map[string]modelWindowUsage{
		"claude-haiku-5-5": {
			// All of the month's usage happened inside the 5h window, so the 5h
			// meter must read 100%: 20% of the monthly allowance is exactly the
			// 5h limit.
			Allowance: [3]float64{1.50, 1.50, 1.50},
			Oldest:    [3]time.Time{oldest, oldest, oldest},
			Requests:  2,
		},
		"glm-5.2": {
			Allowance: [3]float64{6.00, 6.00, 6.00},
			Oldest:    [3]time.Time{oldest, oldest, oldest},
			Requests:  4,
		},
	}
	windows := buildAccountWindows(perModel, "go", now)
	if got := windows[2]["used_pct"].(float64); got != 20 {
		t.Fatalf("monthly used_pct = %v, want 20 (10%% + 10%%)", got)
	}
	if got := windows[0]["used_pct"].(float64); got != 100 {
		t.Fatalf("5h used_pct = %v, want 100 (20%% of monthly is the whole 5h limit)", got)
	}
	if got := windows[2]["used"].(float64); got != 7.5 {
		t.Fatalf("monthly used = %v, want 7.5 (billed allowance)", got)
	}
}

// TestApplyOfficialWindowsOverridesEstimate covers the authoritative path: when
// /v1/usage answers, its percent/status/reset instant win over local estimates.
func TestApplyOfficialWindowsOverridesEstimate(t *testing.T) {
	now := time.Now().UTC()
	windows := buildAccountWindows(nil, "go", now)
	resets := now.Add(3 * time.Hour).Format(time.RFC3339)
	official := officialUsage{
		Rolling: officialMeter{Status: "rate-limited", Percent: 100, ResetsAt: resets},
		Weekly:  officialMeter{Status: "ok", Percent: 42.5, ResetsAt: resets},
		Monthly: officialMeter{Status: "ok", Percent: 21, ResetsAt: resets},
	}
	got := applyOfficialWindows(windows, official)
	if got[0]["used_pct"].(float64) != 100 || got[0]["status"] != "rate-limited" {
		t.Errorf("5h window = %v/%v, want 100/rate-limited", got[0]["used_pct"], got[0]["status"])
	}
	if got[1]["used_pct"].(float64) != 42.5 {
		t.Errorf("weekly used_pct = %v, want 42.5", got[1]["used_pct"])
	}
	if got[2]["source"] != "official" || got[2]["reset_at"] != resets {
		t.Errorf("monthly source/reset = %v/%v, want official/%v", got[2]["source"], got[2]["reset_at"], resets)
	}
}

// TestParseOfficialUsageReadsMeters guards the wire shape from the docs:
// usage.rolling/weekly/monthly with status, percent and resetsAt.
func TestParseOfficialUsageReadsMeters(t *testing.T) {
	body := []byte(`{"usage":{
		"rolling":{"status":"ok","percent":30,"resetsAt":"2026-12-08T15:00:00.000Z"},
		"weekly":{"status":"rate-limited","percent":100,"resetsAt":"2026-12-14T00:00:00.000Z"},
		"monthly":{"status":"ok","percent":50,"resetsAt":"2027-01-01T00:00:00.000Z"}}}`)
	got := parseOfficialUsage(body)
	if !got.available() {
		t.Fatalf("meters not parsed: %+v", got)
	}
	if got.Rolling.Percent != 30 || got.Weekly.Status != "rate-limited" || got.Monthly.Percent != 50 {
		t.Fatalf("unexpected meters: %+v", got)
	}
	if got.Rolling.ResetsAt != "2026-12-08T15:00:00.000Z" {
		t.Fatalf("rolling resetsAt = %q", got.Rolling.ResetsAt)
	}
}
