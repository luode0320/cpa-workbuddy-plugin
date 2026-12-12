package main

import (
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// resetHostAliasTable 清空宿主别名快照，避免测试之间互相污染。
func resetHostAliasTable() {
	hostAliasTable.Lock()
	hostAliasTable.byChannel = nil
	hostAliasTable.excludedByCh = nil
	hostAliasTable.Unlock()
}

// aliasSummary 构造一份宿主配置摘要。
func aliasSummary(aliases map[string][]pluginapi.ModelAlias, excluded map[string][]string) pluginapi.HostConfigSummary {
	return pluginapi.HostConfigSummary{OAuthModelAlias: aliases, ExcludedModels: excluded}
}

func TestDecideRouteClaimsLobsterAlias(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"},
		},
	}, nil))

	decision := decideRoute("deepseek-v4.1-flash")
	if !decision.Handled {
		t.Fatalf("alias must be claimed, reason = %q", decision.Reason)
	}
	if decision.ClientModel != "deepseek-v4.1-flash" {
		t.Fatalf("client model = %q, want the client-visible alias", decision.ClientModel)
	}
	if decision.UpstreamModel != "deepseek-flash" {
		t.Fatalf("upstream model = %q, want deepseek-flash", decision.UpstreamModel)
	}
}

func TestDecideRouteKeepsThinkingSuffix(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"},
		},
	}, nil))

	decision := decideRoute("deepseek-v4.1-flash(high)")
	if !decision.Handled {
		t.Fatalf("alias with thinking suffix must be claimed, reason = %q", decision.Reason)
	}
	if decision.ClientModel != "deepseek-v4.1-flash(high)" {
		t.Fatalf("client model = %q, want the suffix preserved", decision.ClientModel)
	}
}

func TestDecideRouteSkipsRivalChannelAlias(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	// free 同时被 minimax-oauth 声明：按裁决不争抢，交回宿主原有选路。
	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "free"},
		},
		"minimax-oauth": {
			{Name: "MiniMax-M4", Alias: "free"},
		},
	}, nil))

	decision := decideRoute("free")
	if decision.Handled {
		t.Fatal("alias declared by another channel must not be claimed")
	}
}

func TestDecideRouteSkipsHostExcludedModel(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	// MiniMax-M4 被宿主在 lobster-provider 频道排除，不能认领。
	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "MiniMax-M4", Alias: "minimax"},
		},
	}, map[string][]string{
		providerName: {"MiniMax-M4"},
	}))

	decision := decideRoute("minimax")
	if decision.Handled {
		t.Fatal("alias pointing at a host-excluded model must not be claimed")
	}
}

func TestDecideRouteSkipsUnknownAlias(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"},
		},
	}, nil))

	if decision := decideRoute("gpt-5.3"); decision.Handled {
		t.Fatal("model outside the alias table must not be claimed")
	}
}

func TestDecideRouteWithoutSnapshot(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	if decision := decideRoute("deepseek-v4.1-flash"); decision.Handled {
		t.Fatal("no alias snapshot must not claim any route")
	}
}

func TestRememberHostAliasesReplacesSnapshot(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"}},
	}, nil))
	// 宿主清空别名表后旧快照必须一起失效。
	rememberHostAliases(aliasSummary(nil, nil))

	if decision := decideRoute("deepseek-v4.1-flash"); decision.Handled {
		t.Fatal("cleared alias table must not leave a stale snapshot")
	}
}

func TestHandleStaticModelsRefreshesAliasSnapshot(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	// model.static 携带宿主配置摘要，是最早发生的快照刷新点。
	raw := []byte(`{"Host":{"OAuthModelAlias":{"lobster-provider":[{"Name":"deepseek-flash","Alias":"deepseek-v4.1-flash"}]}}}`)
	if _, err := handleStaticModels(raw); err != nil {
		t.Fatalf("handleStaticModels error = %v", err)
	}

	decision := decideRoute("deepseek-v4.1-flash")
	if !decision.Handled {
		t.Fatalf("alias table must be refreshed by model.static, reason = %q", decision.Reason)
	}
}

func TestHandleModelRouteResponse(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"},
		},
	}, nil))

	raw, err := handleModelRoute([]byte(`{"RequestedModel":"deepseek-v4.1-flash"}`))
	if err != nil {
		t.Fatalf("handleModelRoute error = %v", err)
	}
	var envelope struct {
		OK     bool                         `json:"ok"`
		Result pluginapi.ModelRouteResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode envelope error = %v", err)
	}
	if !envelope.OK {
		t.Fatalf("envelope not ok: %s", raw)
	}
	if !envelope.Result.Handled {
		t.Fatal("route must be handled")
	}
	if envelope.Result.TargetKind != pluginapi.ModelRouteTargetProvider {
		t.Fatalf("target kind = %q, want provider", envelope.Result.TargetKind)
	}
	if envelope.Result.Target != providerName {
		t.Fatalf("target = %q, want %q", envelope.Result.Target, providerName)
	}
	if envelope.Result.TargetModel != "deepseek-v4.1-flash" {
		t.Fatalf("target model = %q, want the client-visible alias", envelope.Result.TargetModel)
	}
}

func TestHandleModelRouteUnclaimed(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	raw, err := handleModelRoute([]byte(`{"RequestedModel":"gpt-5.3"}`))
	if err != nil {
		t.Fatalf("handleModelRoute error = %v", err)
	}
	var envelope struct {
		OK     bool                         `json:"ok"`
		Result pluginapi.ModelRouteResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode envelope error = %v", err)
	}
	if !envelope.OK {
		t.Fatalf("envelope not ok: %s", raw)
	}
	if envelope.Result.Handled {
		t.Fatal("unclaimed model must not be handled")
	}
}

func TestSplitThinkingSuffix(t *testing.T) {
	cases := []struct {
		model     string
		base      string
		suffix    string
		hasSuffix bool
	}{
		{model: "deepseek-v4.1-flash", base: "deepseek-v4.1-flash", hasSuffix: false},
		{model: "deepseek-v4.1-flash(high)", base: "deepseek-v4.1-flash", suffix: "high", hasSuffix: true},
		{model: "gemini-2.5-pro(8192)", base: "gemini-2.5-pro", suffix: "8192", hasSuffix: true},
		{model: "model(", base: "model(", hasSuffix: false},
		{model: "model)name(", base: "model)name(", hasSuffix: false},
	}
	for _, tc := range cases {
		base, suffix, hasSuffix := splitThinkingSuffix(tc.model)
		if base != tc.base || suffix != tc.suffix || hasSuffix != tc.hasSuffix {
			t.Fatalf("splitThinkingSuffix(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.model, base, suffix, hasSuffix, tc.base, tc.suffix, tc.hasSuffix)
		}
	}
}

func TestLobsterServesModel(t *testing.T) {
	resetHostAliasTable()
	defer resetHostAliasTable()

	rememberHostAliases(aliasSummary(map[string][]pluginapi.ModelAlias{
		providerName: {
			{Name: "deepseek-flash", Alias: "deepseek-v4.1-flash"},
		},
	}, nil))

	if !lobsterServesModel("deepseek-flash") {
		t.Fatal("deepseek-flash must be served by lobster")
	}
	if lobsterServesModel("model-that-does-not-exist") {
		t.Fatal("unknown model must not be served by lobster")
	}
}
