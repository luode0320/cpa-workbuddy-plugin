package main

import (
	"archive/zip"
	"bytes"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func TestExportFileNamePrefersBackingPath(t *testing.T) {
	entry := pluginapi.HostAuthFileEntry{Path: "/root/.cli-proxy-api/lobster-197089.json"}
	if got := exportFileName(entry, "4689d337"); got != "lobster-197089.json" {
		t.Fatalf("backing file name not reused: %q", got)
	}
}

func TestExportFileNameFallsBackForRuntimeEntries(t *testing.T) {
	// Runtime-only credentials have no path; the fallback must still carry the
	// decoupled auth prefix so a re-import lands on a Lobster-recognised name.
	if got := exportFileName(pluginapi.HostAuthFileEntry{}, "abc123"); got != authFilePrefix+"abc123.json" {
		t.Fatalf("runtime fallback name = %q", got)
	}
}

func TestExportFileNameRejectsForeignBackingPath(t *testing.T) {
	// A host entry mis-tagged as ours must not leak another provider's file name.
	entry := pluginapi.HostAuthFileEntry{Path: "/root/.cli-proxy-api/workbuddy-abc.json"}
	got := exportFileName(entry, "abc123")
	if got != authFilePrefix+"abc123.json" {
		t.Fatalf("foreign backing name must not be reused: %q", got)
	}
}

// zipContent is a tiny helper so the archive assertions read clearly.
func zipContent(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, errOpen := f.Open()
		if errOpen != nil {
			t.Fatalf("open %s: %v", f.Name, errOpen)
		}
		var buf bytes.Buffer
		if _, errCopy := buf.ReadFrom(rc); errCopy != nil {
			t.Fatalf("read %s: %v", f.Name, errCopy)
		}
		_ = rc.Close()
		out[f.Name] = buf.Bytes()
	}
	return out
}

func TestBuildExportZipKeepsOneFilePerAccount(t *testing.T) {
	entries := []exportEntry{
		{meta: exportAccount{FileName: "lobster-a.json"}, raw: []byte(`{"a":1}`)},
		{meta: exportAccount{FileName: "lobster-b.json"}, raw: []byte(`{"b":2}`)},
	}
	raw, err := buildExportZip(entries)
	if err != nil {
		t.Fatalf("build zip: %v", err)
	}
	files := zipContent(t, raw)
	if len(files) != 2 {
		t.Fatalf("want 2 files, got %d: %v", len(files), files)
	}
	if string(files["lobster-a.json"]) != `{"a":1}` {
		t.Fatalf("content mismatch: %q", files["lobster-a.json"])
	}
}

func TestBuildExportZipDisambiguatesDuplicateNames(t *testing.T) {
	// Runtime credentials can both fall back to the same name; losing one would
	// silently drop a backup, so the second must be suffixed.
	entries := []exportEntry{
		{meta: exportAccount{FileName: "lobster-dup.json"}, raw: []byte(`{"n":1}`)},
		{meta: exportAccount{FileName: "lobster-dup.json"}, raw: []byte(`{"n":2}`)},
	}
	raw, err := buildExportZip(entries)
	if err != nil {
		t.Fatalf("build zip: %v", err)
	}
	files := zipContent(t, raw)
	if len(files) != 2 {
		t.Fatalf("duplicate names collapsed: %v", files)
	}
	if string(files["lobster-dup-2.json"]) != `{"n":2}` {
		t.Fatalf("suffixed entry missing: %v", files)
	}
}
