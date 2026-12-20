package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// errEmptyCredential 表示宿主返回的凭据正文为空。
var errEmptyCredential = errors.New("credential has no payload")

// accountRecord 是账号池里的一条记录。
type accountRecord struct {
	AuthIndex string
	Name      string
	Disabled  bool
	Auth      *StoredAuth
}

// accountPool 保存当前账号池快照与读写锁。
type accountPool struct {
	mu      sync.RWMutex
	records []accountRecord
}

// pool 是进程内的账号池单例。
var pool = &accountPool{}

// replace 用新快照整体替换账号池。
//
// [参数] records 账号记录。
// [返回] 无。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 账号池快照替换。
func (p *accountPool) replace(records []accountRecord) {
	p.mu.Lock()
	p.records = records
	p.mu.Unlock()
}

// snapshot 返回账号池的只读快照副本。
//
// [参数] 无。
// [返回] []accountRecord 账号记录副本。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 账号池快照读取。
func (p *accountPool) snapshot() []accountRecord {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]accountRecord, len(p.records))
	copy(out, p.records)
	return out
}

// find 按凭据文件名查找账号。
//
// [参数] name 凭据文件名。
// [返回] *accountRecord 命中的记录；未命中时为 nil。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 账号查找。
func (p *accountPool) find(name string) *accountRecord {
	p.mu.RLock()
	defer p.mu.RUnlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	// 宿主下发的 AuthID 可能是带 .json 的凭据文件名，也可能是不带后缀的账号标识。
	trimmed := strings.TrimSuffix(name, ".json")
	for i := range p.records {
		rec := &p.records[i]
		if rec.Name == name || strings.TrimSuffix(rec.Name, ".json") == trimmed {
			return rec
		}
	}
	return nil
}

// refreshPool 从宿主或本地目录重建账号池。
//
// [参数] 无。
// [返回] error 读取失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 账号池刷新。
func refreshPool() error {
	if dir := strings.TrimSpace(authDir); dir != "" {
		return refreshPoolFromDir(dir)
	}
	entries, err := hostAuthList()
	if err != nil {
		return err
	}
	records := make([]accountRecord, 0, len(entries))
	for _, entry := range entries {
		auth, err := hostAuthRead(entry)
		if err != nil {
			continue
		}
		records = append(records, accountRecord{
			AuthIndex: entry.AuthIndex,
			Name:      entry.Name,
			Disabled:  entry.Disabled,
			Auth:      auth,
		})
	}
	pool.replace(records)
	return nil
}

// refreshPoolFromDir 从本地凭据目录重建账号池。
//
// [参数] dir 凭据目录。
// [返回] error 读取失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 本地账号池刷新。
func refreshPoolFromDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	records := make([]accountRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), authFilePrefix) || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		auth, err := parseStored(raw)
		if err != nil {
			continue
		}
		records = append(records, accountRecord{Name: entry.Name(), Auth: auth})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Name < records[j].Name })
	pool.replace(records)
	return nil
}

// hostAuthRead 读取宿主某条凭据的正文并解析。
//
// [参数] entry 宿主凭据条目。
// [返回] *StoredAuth 解析后的凭据；error 读取或解析失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 宿主凭据读取。
func hostAuthRead(entry pluginapi.HostAuthFileEntry) (*StoredAuth, error) {
	raw, err := hostAuthGet(entry.AuthIndex)
	if err != nil {
		return nil, err
	}
	return parseStored(raw)
}

// hostAuthGet 返回某凭据的 JSON 正文。
//
// [参数] authIndex 凭据索引。
// [返回] []byte 凭据正文；error 读取失败原因。
// 最近修改时间：2026-12-20 21:10:00；改动原因：新增 Loomy 宿主凭据读取。
func hostAuthGet(authIndex string) ([]byte, error) {
	body, err := json.Marshal(pluginapi.HostAuthGetRequest{AuthIndex: authIndex})
	if err != nil {
		return nil, err
	}
	rawEnv, err := hostCall(pluginabi.MethodHostAuthGet, body)
	if err != nil {
		return nil, err
	}
	result, err := unwrapHostResult(rawEnv)
	if err != nil {
		return nil, err
	}
	var resp struct {
		JSON json.RawMessage `json:"json"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	if len(resp.JSON) == 0 {
		return nil, errEmptyCredential
	}
	return resp.JSON, nil
}
