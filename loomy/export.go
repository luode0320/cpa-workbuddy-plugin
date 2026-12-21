package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
)

// exportEntry 是导出文件里的一条账号记录。
type exportEntry struct {
	Name string `json:"name"`
	JSON string `json:"json"`
}

// exportBundle 是导出包。
type exportBundle struct {
	Version int           `json:"version"`
	Plugin  string        `json:"plugin"`
	Entries []exportEntry `json:"entries"`
}

// exportJSON 导出全部账号为 JSON 备份。
//
// [参数] 无。
// [返回] []byte JSON 字节；error 失败原因。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 账号导出。
func exportJSON() ([]byte, error) {
	bundle, err := collectExport()
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(bundle, "", "  ")
}

// exportZip 导出全部账号为 ZIP，每个账号一个 JSON 文件。
//
// [参数] 无。
// [返回] []byte ZIP 字节；error 失败原因。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 账号打包导出。
func exportZip() ([]byte, error) {
	bundle, err := collectExport()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range bundle.Entries {
		w, err := zw.Create(entry.Name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(entry.JSON)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// collectExport 收集全部账号的导出条目。
//
// [参数] 无。
// [返回] exportBundle 导出包；error 失败原因。
// 最近修改时间：2026-12-21 06:10:00；改动原因：导出前按需刷新账号池。
func collectExport() (exportBundle, error) {
	ensurePool()
	records := pool.snapshot()
	out := exportBundle{Version: 1, Plugin: providerName, Entries: make([]exportEntry, 0, len(records))}
	for _, rec := range records {
		if rec.Auth == nil {
			continue
		}
		raw, err := buildAuthFileJSON(rec.Auth, rec.Disabled)
		if err != nil {
			return exportBundle{}, err
		}
		out.Entries = append(out.Entries, exportEntry{Name: rec.Name, JSON: string(raw)})
	}
	return out, nil
}

// parseExportBundle 解析导入包，兼容单账号与裸凭据。
//
// [参数] raw 导入正文。
// [返回] []exportEntry 条目；error 解析失败原因。
// 最近修改时间：2026-12-21 01:50:00；改动原因：新增 Loomy 导入包解析。
func parseExportBundle(raw []byte) ([]exportEntry, error) {
	var bundle exportBundle
	if err := json.Unmarshal(raw, &bundle); err == nil && len(bundle.Entries) > 0 {
		return bundle.Entries, nil
	}
	var single exportEntry
	if err := json.Unmarshal(raw, &single); err == nil && single.JSON != "" {
		return []exportEntry{single}, nil
	}
	if _, err := parseStored(raw); err == nil {
		return []exportEntry{{JSON: string(raw)}}, nil
	}
	return nil, fmt.Errorf("unrecognized export payload")
}
