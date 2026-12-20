package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// authDir 是凭据落盘目录，默认跟随宿主 auth 目录。
var authDir = ""

// buildAuthFileJSON 构造 host.auth.save 的落盘正文。
//
// [参数] sa 解析后的凭据；disabled 是否禁用。
// [返回] []byte 落盘正文；error 序列化失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据落盘正文。
func buildAuthFileJSON(sa *StoredAuth, disabled bool) ([]byte, error) {
	if sa == nil {
		return nil, fmt.Errorf("nil StoredAuth")
	}
	if sa.CreatedAt == "" {
		sa.CreatedAt = timeNowRFC3339()
	}
	if sa.Status == "" {
		sa.Status = "active"
	}
	payload := map[string]any{
		"type":          providerName,
		"provider":      providerName,
		"disabled":      disabled,
		"note":          sa.Note,
		"session":       sa.Session,
		"expires_at":    sa.ExpiresAt,
		"user_id":       sa.UserID,
		"device_id":     sa.DeviceID,
		"created_at":    sa.CreatedAt,
		"status":        sa.Status,
		"auth_protocol": sa.AuthProtocol,
	}
	return json.Marshal(payload)
}

// authFileName 返回凭据文件名：loomy-<uid>.json。
//
// [参数] userID 账号标识。
// [返回] string 文件名。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据文件名生成。
func authFileName(userID string) string {
	id := strings.TrimSpace(userID)
	if id == "" {
		id = "default"
	}
	id = strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_").Replace(id)
	return authFilePrefix + id + ".json"
}

// hostAuthSaveJSON 通过宿主保存一个认证文件。
//
// [参数] name 文件名；raw 文件正文。
// [返回] error 保存失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据落盘。
func hostAuthSaveJSON(name string, raw []byte) error {
	if name == "" {
		return fmt.Errorf("empty auth file name")
	}
	if dir := strings.TrimSpace(authDir); dir != "" {
		return writeAuthFileDirect(dir, name, raw)
	}
	body, err := json.Marshal(pluginapi.HostAuthSaveRequest{Name: name, JSON: raw})
	if err != nil {
		return err
	}
	rawEnv, err := hostCall(pluginabi.MethodHostAuthSave, body)
	if err != nil {
		return fmt.Errorf("host.auth.save: %w", err)
	}
	if _, err := unwrapHostResult(rawEnv); err != nil {
		return fmt.Errorf("host.auth.save: %w", err)
	}
	return nil
}

// writeAuthFileDirect 直接写物理凭据文件，走临时文件原子重命名。
//
// [参数] dir 目标目录；name 文件名；raw 文件正文。
// [返回] error 写入失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 凭据直写。
func writeAuthFileDirect(dir, name string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	target := filepath.Join(dir, name)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// hostAuthList 返回宿主已知的本插件凭据。
//
// [参数] 无。
// [返回] []pluginapi.HostAuthFileEntry 凭据条目；error 失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 宿主凭据列表。
func hostAuthList() ([]pluginapi.HostAuthFileEntry, error) {
	rawEnv, err := hostCall(pluginabi.MethodHostAuthList, nil)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	out := make([]pluginapi.HostAuthFileEntry, 0, len(resp.Files))
	for _, entry := range resp.Files {
		if strings.HasPrefix(entry.Name, authFilePrefix) {
			out = append(out, entry)
		}
	}
	return out, nil
}

// unwrapHostResult 解开宿主回包信封。
//
// [参数] raw 宿主回包字节。
// [返回] json.RawMessage 结果体；error 失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增宿主回包解包。
func unwrapHostResult(raw []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode host envelope: %w", err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return nil, fmt.Errorf("host returned not ok")
	}
	return env.Result, nil
}
