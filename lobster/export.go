package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// exportPayload is the single-document backup shape. Each account keeps the raw
// credential object exactly as the host stores it on disk, so the exported file
// can be re-imported through the CPA credential uploader without a conversion
// step.
type exportPayload struct {
	Provider   string          `json:"provider"`
	Version    string          `json:"version"`
	ExportedAt string          `json:"exported_at"`
	Count      int             `json:"count"`
	Accounts   []exportAccount `json:"accounts"`
}

type exportAccount struct {
	AuthIndex  string          `json:"auth_index"`
	FileName   string          `json:"file_name"`
	Label      string          `json:"label,omitempty"`
	Note       string          `json:"note,omitempty"`
	Disabled   bool            `json:"disabled,omitempty"`
	Credential json.RawMessage `json:"credential"`
}

// exportEntry is one selected credential with its verbatim on-disk bytes.
type exportEntry struct {
	meta exportAccount
	raw  []byte
}

// selectExportEntries collects our own credential files only. The host auth list
// mixes every provider, so filtering keeps a Lobster export from leaking other
// providers' tokens into a backup file.
func selectExportEntries() ([]exportEntry, error) {
	entries, err := hostAuthList()
	if err != nil {
		return nil, err
	}
	out := make([]exportEntry, 0, len(entries))
	for _, e := range entries {
		if !isLobsterAuthEntry(e) {
			continue
		}
		authIndex := strings.TrimSpace(e.AuthIndex)
		if authIndex == "" {
			continue
		}
		raw, errGet := hostAuthGet(authIndex)
		if errGet != nil || len(raw) == 0 {
			continue
		}
		var cred any
		if json.Unmarshal(raw, &cred) != nil {
			continue
		}
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil {
			continue
		}
		data := append([]byte(nil), compact.Bytes()...)
		note := ""
		if sa, errParse := parseStored(raw); errParse == nil {
			note = sa.Note
		}
		out = append(out, exportEntry{
			meta: exportAccount{
				AuthIndex:  authIndex,
				FileName:   exportFileName(e, authIndex),
				Label:      strings.TrimSpace(e.Label),
				Note:       note,
				Disabled:   e.Disabled,
				Credential: json.RawMessage(data),
			},
			raw: data,
		})
	}
	return out, nil
}

// exportFileName prefers the real backing file name so a re-import lands on the
// same path; runtime-only credentials fall back to the plugin's own prefix.
func exportFileName(e pluginapi.HostAuthFileEntry, authIndex string) string {
	base := filepath.Base(strings.TrimSpace(e.Path))
	if strings.HasSuffix(strings.ToLower(base), ".json") && strings.HasPrefix(base, authFilePrefix) {
		return base
	}
	return authFilePrefix + authIndex + ".json"
}

func handleExport() (exportPayload, error) {
	entries, err := selectExportEntries()
	if err != nil {
		return exportPayload{}, err
	}
	payload := exportPayload{
		Provider:   providerName,
		Version:    pluginVersion,
		ExportedAt: time.Now().Format(time.RFC3339),
		Count:      len(entries),
		Accounts:   make([]exportAccount, 0, len(entries)),
	}
	for _, item := range entries {
		payload.Accounts = append(payload.Accounts, item.meta)
	}
	return payload, nil
}

// handleExportZip builds one JSON file per account so a single credential can be
// handed to someone else without splitting the document by hand.
func handleExportZip() ([]byte, error) {
	entries, err := selectExportEntries()
	if err != nil {
		return nil, err
	}
	return buildExportZip(entries)
}

// buildExportZip is split out from host access so the naming and packaging rules
// stay unit-testable.
func buildExportZip(entries []exportEntry) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	seen := make(map[string]int, len(entries))
	for _, item := range entries {
		name := item.meta.FileName
		// Two runtime credentials can resolve to the same fallback name.
		if n := seen[name]; n > 0 {
			seen[name] = n + 1
			name = strings.TrimSuffix(name, ".json") + "-" + strconv.Itoa(n+1) + ".json"
		} else {
			seen[name] = 1
		}
		w, errCreate := zw.Create(name)
		if errCreate != nil {
			_ = zw.Close()
			return nil, errCreate
		}
		if _, errWrite := w.Write(item.raw); errWrite != nil {
			_ = zw.Close()
			return nil, errWrite
		}
	}
	if errClose := zw.Close(); errClose != nil {
		return nil, errClose
	}
	return buf.Bytes(), nil
}
