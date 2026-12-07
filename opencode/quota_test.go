// quota_test.go covers the allowance maths and the plan-resolution order. A
// wrong cap or a wrong tier silently misreports remaining budget, which is the
// one number operators trust the panel for.
package main

import (
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func resetUsageForTest() {
	usageMu.Lock()
	usageEvents = nil
	planByAuthID = make(map[string]string)
	usageMu.Unlock()
	// Counter arithmetic is only reproducible with an empty accumulator, so the
	// on-disk snapshot stays out of the way unless a test asks for it.
	usagePersistenceEnabled = false
	usageStatePathOverride = ""
	usageStateOnce = sync.Once{}
}

func TestNormalizePlanTierSpellings(t *testing.T) {
	cases := map[string]string{
		"go":            "go",
		"Go":            "go",
		"$10":           "go",
		"10":            "go",
		"go-plus":       "go-plus",
		"Go Plus":       "go-plus",
		"goplus":        "go-plus",
		"plus":          "go-plus",
		"$40":           "go-plus",
		"enterprise":    "",
		"":              "",
		"unknown-thing": "",
	}
	for in, want := range cases {
		if got := normalizePlanTier(in); got != want {
			t.Errorf("normalizePlanTier(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlanTierAndLabel(t *testing.T) {
	tier, label := planTierAndLabel("go")
	if tier != "go" || label == "" {
		t.Fatalf("go tier mapping broken: %q %q", tier, label)
	}
	tier, label = planTierAndLabel("go-plus")
	if tier != "go-plus" || label == "" {
		t.Fatalf("go-plus tier mapping broken: %q %q", tier, label)
	}
}

func TestMonthlyCapTablesAgreeOnShape(t *testing.T) {
	// Every model capped on the cheaper plan must also be capped on go-plus;
	// otherwise switching tier would silently drop quota groups from the panel.
	for id := range monthlyCapByPlan["go"] {
		if _, ok := monthlyCapByPlan["go-plus"][id]; !ok {
			t.Errorf("model %q is capped on go but missing on go-plus", id)
		}
	}
	// go-plus caps are the larger tier for every model it shares.
	for id, plusCap := range monthlyCapByPlan["go-plus"] {
		if goCap, ok := monthlyCapByPlan["go"][id]; ok && plusCap < goCap {
			t.Errorf("model %q: go-plus cap %.2f < go cap %.2f", id, plusCap, goCap)
		}
	}
}

func TestWindowSharesAreAscendingAndTotalMonthly(t *testing.T) {
	if len(windowShareOfMonthly) != 3 {
		t.Fatalf("expected 3 rolling windows, got %d", len(windowShareOfMonthly))
	}
	if !(windowShareOfMonthly[0] < windowShareOfMonthly[1] && windowShareOfMonthly[1] < windowShareOfMonthly[2]) {
		t.Fatalf("window shares must ascend, got %v", windowShareOfMonthly)
	}
	if windowShareOfMonthly[2] != 1.0 {
		t.Fatalf("the monthly window must equal the full cap, got %v", windowShareOfMonthly[2])
	}
}

func TestCommitUsageBucketsIntoWindows(t *testing.T) {
	resetUsageForTest()
	commitUsage("auth-1", "glm-5.3", openCodeUsageSample{Recorded: true, Allowance: 2.5, InputTokens: 100, OutputTokens: 50})
	commitUsage("auth-1", "glm-5.3", openCodeUsageSample{Recorded: true, Allowance: 1.5, InputTokens: 40, OutputTokens: 10})

	totals := computeModelWindowTotals("auth-1", time.Now().UTC())
	usage, ok := totals["glm-5.3"]
	if !ok {
		t.Fatal("usage was not recorded")
	}
	if usage.Allowance[0] != 4.0 {
		t.Fatalf("5h allowance = %v, want 4.0", usage.Allowance[0])
	}
	if usage.Requests != 2 || usage.InTokens != 140 || usage.OutTokens != 60 {
		t.Fatalf("counter aggregation wrong: %+v", usage)
	}
}

func TestComputeModelWindowTotalsFiltersOtherAuth(t *testing.T) {
	resetUsageForTest()
	commitUsage("auth-1", "m", openCodeUsageSample{Recorded: true, Allowance: 1})
	commitUsage("auth-2", "m", openCodeUsageSample{Recorded: true, Allowance: 9})

	totals := computeModelWindowTotals("auth-1", time.Now().UTC())
	if totals["m"].Allowance[0] != 1 {
		t.Fatalf("auth filter leaked another account's usage: %+v", totals["m"])
	}
	all := computeModelWindowTotals("", time.Now().UTC())
	if all["m"].Allowance[0] != 10 {
		t.Fatalf("empty authID must aggregate everything, got %v", all["m"].Allowance[0])
	}
}

func TestCommitUsageIgnoresUnrecordedSample(t *testing.T) {
	resetUsageForTest()
	commitUsage("a", "m", openCodeUsageSample{Recorded: false})
	if got := len(usageEvents); got != 0 {
		t.Fatalf("unrecorded samples must not be stored, got %d events", got)
	}
}

func TestCommitUsageTrimsEventBuffer(t *testing.T) {
	resetUsageForTest()
	for i := 0; i < maxRecordedEvents+10; i++ {
		commitUsage("a", "m", openCodeUsageSample{Recorded: true, Allowance: 0.0001})
	}
	if got := len(usageEvents); got != maxRecordedEvents {
		t.Fatalf("event buffer must stay bounded at %d, got %d", maxRecordedEvents, got)
	}
}

func TestBuildModelBucketsUnlimited(t *testing.T) {
	buckets, ok := buildModelBuckets("beam-free", nil, modelWindowUsage{}, time.Now().UTC())
	if !ok {
		t.Fatal("free models must always produce buckets")
	}
	if len(buckets) != 3 {
		t.Fatalf("expected 3 windows, got %d", len(buckets))
	}
	for _, b := range buckets {
		if b.RemainingFraction != 1 {
			t.Fatalf("free model must read 100%% remaining, got %v", b.RemainingFraction)
		}
	}
}

func TestBuildModelBucketsSkipsUncappedModel(t *testing.T) {
	// A model with no published cap and not unlimited must be omitted rather
	// than reported as 100% remaining.
	if _, ok := buildModelBuckets("some-uncapped-model", monthlyCapByPlan["go"], modelWindowUsage{}, time.Now().UTC()); ok {
		t.Fatal("uncapped models must not produce buckets")
	}
}

func TestBuildModelBucketsComputesRemaining(t *testing.T) {
	now := time.Now().UTC()
	caps := map[string]float64{"glm-5.3": 15}
	// 3.0 spent against a 5h cap of 15*0.2 = 3.0 consumes the window entirely.
	usage := modelWindowUsage{}
	usage.Allowance[0] = 3.0
	buckets, ok := buildModelBuckets("glm-5.3", caps, usage, now)
	if !ok {
		t.Fatal("capped model must produce buckets")
	}
	if buckets[0].RemainingFraction != 0 {
		t.Fatalf("5h window should be exhausted, got %v", buckets[0].RemainingFraction)
	}
	if buckets[0].ResetTime == "" {
		t.Fatal("reset time must be populated")
	}
}

func TestParseOpenCodeUsageNode(t *testing.T) {
	body := []byte(`{"usage":{"opencode":{"billing_source":"go-plus","list_cost":0.5,"allowance":0.25,"tokens":{"input":10,"output":20,"reasoning":5,"cache_read":3}}}}`)
	sample, ok := parseOpenCodeUsageNode(gjson.GetBytes(body, "usage"))
	if !ok {
		t.Fatal("opencode usage block not recognised")
	}
	if sample.BillingSource != "go-plus" || sample.Allowance != 0.25 {
		t.Fatalf("unexpected sample: %+v", sample)
	}
	if sample.InputTokens != 10 || sample.OutputTokens != 20 || sample.ReasoningToks != 5 {
		t.Fatalf("token breakdown lost: %+v", sample)
	}
}

func TestParseOpenCodeUsageNodeRejectsForeignUsage(t *testing.T) {
	node := gjson.GetBytes([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":6}}`), "usage")
	if _, ok := parseOpenCodeUsageNode(node); ok {
		t.Fatal("a usage block without usage.opencode must not be claimed")
	}
}

func TestResolvePlanForAuthPrefersOverride(t *testing.T) {
	resetUsageForTest()
	req := rpcQuotaFetchRequest{}
	req.Attributes = map[string]string{"plan": "go-plus"}
	req.StorageJSON = []byte(`{"type":"opencode-provider","access_token":"x","plan":"go"}`)
	if got := resolvePlanForAuth(req); got != "go-plus" {
		t.Fatalf("attribute override must win, got %q", got)
	}
}

func TestResolvePlanForAuthUsesCachedTier(t *testing.T) {
	resetUsageForTest()
	usageMu.Lock()
	planByAuthID["auth-9"] = "go-plus"
	usageMu.Unlock()

	req := rpcQuotaFetchRequest{}
	req.AuthID = "auth-9"
	if got := resolvePlanForAuth(req); got != "go-plus" {
		t.Fatalf("cached per-auth tier must be used, got %q", got)
	}
}

func TestResolvePlanForAuthFallsBackToConfig(t *testing.T) {
	resetUsageForTest()
	// No override, no cache, and no host callback id so the probe is skipped.
	req := rpcQuotaFetchRequest{}
	req.StorageJSON = []byte(`{"type":"opencode-provider","access_token":"x"}`)
	if got := resolvePlanForAuth(req); got != currentConfig().Plan {
		t.Fatalf("expected the configured default %q, got %q", currentConfig().Plan, got)
	}
}

func TestHandleQuotaResetClearsEvents(t *testing.T) {
	resetUsageForTest()
	commitUsage("a", "m", openCodeUsageSample{Recorded: true, Allowance: 1})
	if _, err := handleQuotaReset(nil); err != nil {
		t.Fatalf("reset failed: %v", err)
	}
	if got := len(usageEvents); got != 0 {
		t.Fatalf("reset must clear the buffer, got %d", got)
	}
}
