package main

import (
	"encoding/json"
	"testing"
)

// 导入导出 round-trip（2026-12-13）。
//
// 判据：导出的 JSON 必须能被 parseImportEntries 原样回灌，凭据字段一个不丢；
// 这是「账号数据持久化」的核心保证。

// sampleExportPayload 构造一份带完整凭据的导出数据。
func sampleExportPayload() exportPayload {
	sa := &storedAuth{
		Auth:    storedTokens{AccessToken: "at-1", JWTToken: "jt-1", ExpiresAt: 1790000000},
		Account: storedAccount{UID: "u-1", Name: "zhang", Nickname: "laozhang"},
		Note:    "note-1",
	}
	return exportPayload{
		Version: 1, ExportedAt: "2026-12-13T00:00:00Z", Plugin: providerName, Count: 1,
		Accounts: []exportEntry{{Name: "laozhang", AuthIndex: "deveco-u-1.json", Credential: sa}},
	}
}

// TestExportImportRoundTrip 验证整库导出能被原样回灌。
func TestExportImportRoundTrip(t *testing.T) {
	p := sampleExportPayload()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	entries, err := parseImportEntries(raw)
	if err != nil {
		t.Fatalf("parseImportEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if entries[0].Credential.Auth.AccessToken != "at-1" {
		t.Errorf("accessToken = %q, want at-1", entries[0].Credential.Auth.AccessToken)
	}
	if entries[0].Credential.Auth.JWTToken != "jt-1" {
		t.Errorf("jwtToken = %q, want jt-1", entries[0].Credential.Auth.JWTToken)
	}
	if entries[0].Credential.Account.UID != "u-1" {
		t.Errorf("uid = %q, want u-1", entries[0].Credential.Account.UID)
	}
	if entries[0].Credential.Note != "note-1" {
		t.Errorf("note = %q, want note-1", entries[0].Credential.Note)
	}
}

// TestParseImportEntriesRejectsForeignPlugin 验证异插件导出被拒绝回灌。
func TestParseImportEntriesRejectsForeignPlugin(t *testing.T) {
	p := sampleExportPayload()
	p.Plugin = "other-provider"
	raw, _ := json.Marshal(p)
	if _, err := parseImportEntries(raw); err == nil {
		t.Fatal("want error for foreign plugin, got nil")
	}
}

// TestParseImportEntriesAcceptsArray 验证裸数组形态被接受。
func TestParseImportEntriesAcceptsArray(t *testing.T) {
	p := sampleExportPayload()
	raw, _ := json.Marshal(p.Accounts)
	entries, err := parseImportEntries(raw)
	if err != nil {
		t.Fatalf("parseImportEntries: %v", err)
	}
	if len(entries) != 1 || entries[0].Credential.Auth.AccessToken != "at-1" {
		t.Errorf("array round-trip failed: %v", entries)
	}
}
