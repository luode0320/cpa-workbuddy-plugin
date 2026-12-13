package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// balanceWriteResult 是一次余额禁用或恢复的结果。
type balanceWriteResult struct {
	// Changed 表示落盘内容发生了变化。
	Changed bool
	// Disabled 表示目标禁用状态。
	Disabled bool
	// Path 是凭据物理文件路径。
	Path string
}

// balanceWriteParams 是一次余额禁用或恢复落盘的全部输入。
type balanceWriteParams struct {
	// Path 是凭据物理文件路径。
	Path string
	// Raw 是凭据原文。
	Raw []byte
	// Disabled 是目标禁用状态。
	Disabled bool
}

// applyBalanceState 把账号的余额禁用状态落到凭据文件。
//
// 只改顶层 disabled、自有归属键与 note 指纹，
// token、expires_at、refresh_token、uid、nickname 等字段逐字不动。
//
// 未改动的键用 json.RawMessage 原样保留：整份反序列化再重新编码会
// 把浮点数、键序与空对象形态一并改写，凭据文件因此不再逐字可比。
//
// [参数] params 落盘的全部输入。
// [返回] balanceWriteResult 结果；error 失败原因。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增余额禁用落盘。
func applyBalanceState(params balanceWriteParams) (balanceWriteResult, error) {
	result := balanceWriteResult{Disabled: params.Disabled, Path: params.Path}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(params.Raw, &obj); err != nil {
		return result, fmt.Errorf("balance write: decode credential: %w", err)
	}
	marker := markerStateFromRaw(params.Raw)
	marker.State = balanceStateAvailable
	if params.Disabled {
		marker.State = balanceStateExhausted
		// 保留首次判定为耗尽的时刻，不在重复写入时刷新。
		//
		// 耗尽时刻记录的是「什么时候第一次判成耗尽」，不是「最近一次轮询时间」；
		// 每次落盘都改成当前时间会让内容相同的状态在跨秒后落盘成不同正文，
		// 幂等写入因此被误判成「内容已变化」。
		if marker.ExhaustedAt.IsZero() {
			marker.ExhaustedAt = time.Now().UTC()
		}
	} else {
		marker.ExhaustedAt = time.Time{}
	}
	marker.DisabledByBalanceGuard = params.Disabled
	next, err := encodeBalanceFields(balanceEncodeParams{Obj: obj, Marker: marker, Disabled: params.Disabled})
	if err != nil {
		return result, err
	}
	if string(next) == string(params.Raw) {
		return result, nil
	}
	if err := writeAuthFileAtomic(params.Path, next); err != nil {
		return result, err
	}
	result.Changed = true
	return result, nil
}

// balanceEncodeParams 是写回受管键的全部输入。
type balanceEncodeParams struct {
	// Obj 是原始凭据对象。
	Obj map[string]json.RawMessage
	// Marker 是归属指纹。
	Marker balanceGuardMarker
	// Disabled 是目标禁用状态。
	Disabled bool
}

// encodeBalanceFields 把三个受管键写回凭据对象，未改动的键保持原始字节。
//
// [参数] params 写回受管键的全部输入。
// [返回] []byte 编码后的凭据正文；error 失败原因。
// 最近修改时间：2026-12-13 23:55:00；改动原因：新增余额禁用落盘。
func encodeBalanceFields(params balanceEncodeParams) ([]byte, error) {
	guard, err := json.Marshal(balanceGuardMarkerValue(params.Marker))
	if err != nil {
		return nil, fmt.Errorf("balance write: encode guard marker: %w", err)
	}
	flag, err := json.Marshal(params.Disabled)
	if err != nil {
		return nil, fmt.Errorf("balance write: encode disabled flag: %w", err)
	}
	note, err := json.Marshal(balanceNote(params.Disabled))
	if err != nil {
		return nil, fmt.Errorf("balance write: encode note: %w", err)
	}
	params.Obj[balanceGuardStateKey] = guard
	params.Obj["disabled"] = flag
	params.Obj["note"] = note
	out, err := json.MarshalIndent(params.Obj, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("balance write: encode credential: %w", err)
	}
	return out, nil
}

// balanceNote 返回余额守卫写入的凭据备注。
//
// [参数] disabled 目标禁用状态。
// [返回] string：备注文本。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增余额禁用落盘。
func balanceNote(disabled bool) string {
	if disabled {
		return "deveco-balance-guard: quota exhausted, disabled by plugin"
	}
	return "deveco-balance-guard: quota restored, enabled by plugin"
}

// writeAuthFileAtomic 用临时文件加 rename 原子替换凭据文件。
//
// [参数] path 目标文件路径；raw 文件正文。
// [返回] error 失败原因。
// 最近修改时间：2026-12-13 20:05:00；改动原因：新增余额禁用落盘。
func writeAuthFileAtomic(path string, raw []byte) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("balance write: empty auth file path")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("balance write: refusing relative path: %s", path)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".deveco-auth-*.tmp")
	if err != nil {
		return fmt.Errorf("balance write: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("balance write: write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("balance write: close temp file: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("balance write: chmod temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("balance write: replace auth file: %w", err)
	}
	// 显式收口凭据权限。
	//
	// Linux 实测：rename 后目标权限继承临时文件的 0600，原有的 0644 被替换掉；
	// 但不同平台与文件系统的行为并不统一（部分平台保留目标原有权限，
	// 挂载了 umask 受限的卷时也可能落地成别的值）。
	// 凭据文件一旦被放宽权限就等于明文暴露，所以替换完成后必须再 chmod 一次。
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("balance write: chmod auth file: %w", err)
	}
	return nil
}
