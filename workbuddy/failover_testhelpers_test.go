// failover_testhelpers_test.go 承载跨测试文件共用的假宿主与清场助手。
//
// 2026-12-13 退役写盘禁用后，本文件从 failover_disable_test.go 拆出独立：
// 原文件里 90% 的用例随「写盘禁用 + 禁用探活」整体退役被删掉，但它承载的
// 假宿主（newFailoverFakeHost）与清场助手被 20 个测试文件共用。放在被删文件里
// 等于让所有共用方一起编译失败。
//
// 拆分的另一个原因：假宿主要同时隔离三处状态——宿主 auth 读写、sidecar 落盘
// 路径、永久封禁内存集合。任何一处漏隔离，用例之间就会互相污染，表现为
// 「单独跑绿、整套跑红」。
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// failoverFakeHost 是宿主 auth 读写的内存替身。
//
// 断言一律直接查这份假盘的顶层键，而不是只看函数返回值：返回值只表达
// 「本机制是否认领」，不能证明宿主与调度器看到的真相。
type failoverFakeHost struct {
	mu     sync.Mutex
	docs   map[string]map[string]any
	index  map[string]string
	ids    map[string]string
	names  map[string]string
	paths  map[string]string
	writes int
}

// newFailoverFakeHost 构造假宿主，并把宿主 auth 读写切到内存实现。
//
// 同时把 sidecar 隔离到 t.TempDir() 并清空永久封禁内存集合：这三处都是
// 进程级共享状态，漏隔离会让用例之间互相污染。
//
// [参数] t：测试上下文。
// [返回] 假宿主实例。
// 最近修改时间：2026-12-13；改动原因：新增，从 failover_disable_test.go 拆出。
func newFailoverFakeHost(t *testing.T) *failoverFakeHost {
	t.Helper()
	h := &failoverFakeHost{
		docs:  make(map[string]map[string]any),
		index: make(map[string]string),
		ids:   make(map[string]string),
		names: make(map[string]string),
		paths: make(map[string]string),
	}

	origList := failoverListFn
	origHostList := hostAuthListFn
	origGetPhysical := failoverGetPhysicalFn
	origResolve := failoverResolveIndexFn
	origPersist := failoverPersistFn
	origWait := failoverWaitConfirmed
	origNow := failoverNowFn
	origBundlePhysical := hostAuthGetBundlePhysicalFn
	t.Cleanup(func() {
		failoverListFn = origList
		hostAuthListFn = origHostList
		failoverGetPhysicalFn = origGetPhysical
		failoverResolveIndexFn = origResolve
		failoverPersistFn = origPersist
		failoverWaitConfirmed = origWait
		failoverNowFn = origNow
		hostAuthGetBundlePhysicalFn = origBundlePhysical
		clearPermanentBansForTest()
	})

	// sidecar 必须一并隔离：permanent 标记会落盘到真实 data 目录，
	// 漏隔离会让用例之间经由磁盘互相污染（表现为单独跑绿、整套跑红）。
	isolateFailoverState(t)

	failoverNowFn = time.Now
	failoverWaitConfirmed = func(string, bool, time.Duration) bool { return true }
	// 换号链路（pickNextAuthForModel）要能读假宿主的凭据与物理文档，
	// 否则流式换号测试拿不到候选账号。
	hostAuthGetBundlePhysicalFn = func(authIndex string) (*hostAuthPhysical, error) {
		return failoverGetPhysicalFn(authIndex)
	}

	// 账号列表同时接两个注入点：failoverListFn 与 hostAuthListFn。
	// 换号链路（failover_retry.go）走的是 hostAuthListFn——它是宿主侧账号列表
	// 的统一入口；只替换 failoverListFn 会让换号拿到空列表，表现为「冷却账号
	// 找不到可换候选」。两者返回同一份数据，避免出现两套视图。
	listFn := func() ([]pluginapi.HostAuthFileEntry, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		// 按 auth_index 排序输出：map 遍历顺序是随机的，而换号链路取
		// 「第一个可用候选」，顺序不定会让依赖首个候选的用例随机失败。
		idxs := make([]string, 0, len(h.docs))
		for idx := range h.docs {
			idxs = append(idxs, idx)
		}
		sort.Strings(idxs)
		out := make([]pluginapi.HostAuthFileEntry, 0, len(idxs))
		for _, idx := range idxs {
			doc := h.docs[idx]
			out = append(out, pluginapi.HostAuthFileEntry{
				ID:        h.ids[idx],
				AuthIndex: idx,
				Name:      h.names[idx],
				Disabled:  doc["disabled"] == true,
			})
		}
		return out, nil
	}
	failoverListFn = listFn
	hostAuthListFn = listFn

	failoverGetPhysicalFn = func(authIndex string) (*hostAuthPhysical, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		doc, ok := h.docs[authIndex]
		if !ok {
			return nil, errors.New("fake host: no such auth")
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		return &hostAuthPhysical{
			AuthIndex: authIndex,
			Name:      h.names[authIndex],
			Path:      h.paths[authIndex],
			JSON:      raw,
			Disabled:  doc["disabled"] == true,
		}, nil
	}

	failoverResolveIndexFn = func(authID string) (string, string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.index[authID], authID
	}

	failoverPersistFn = func(_, path string, _ string, raw []byte) error {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for idx, p := range h.paths {
			if p == path {
				h.docs[idx] = doc
				break
			}
		}
		h.writes++
		return nil
	}
	return h
}

// addAccount 在假盘上放一个账号，extra 是要预置的顶层键（如别人的禁用标记）。
// [参数] authID：账号标识（作为 uid 与文件名）；authIndex：宿主 auth_index；
// extra：预置的顶层键。
// [返回] 无。
// 最近修改时间：2026-10-21；改动原因：新增。
func (h *failoverFakeHost) addAccount(authID, authIndex string, extra map[string]any) {
	// 必须带 accessToken：parseStored 对缺少 accessToken 的文档直接判为无效凭据，
	// 换号链路（hostAuthGetBundle → parseStored）会因此跳过该候选。
	doc := map[string]any{
		"disabled": false,
		"account":  map[string]any{"uid": authID},
		"auth": map[string]any{
			"accessToken":  "fake-token-" + authID,
			"refreshToken": "fake-refresh-" + authID,
		},
	}
	for k, v := range extra {
		doc[k] = v
	}
	name := "workbuddy-" + authID + ".json"
	h.mu.Lock()
	defer h.mu.Unlock()
	h.docs[authIndex] = doc
	h.index[authID] = authIndex
	h.ids[authIndex] = authID
	h.names[authIndex] = name
	h.paths[authIndex] = "/tmp/host/" + name
}

// docOf 读取假盘上某账号当前的顶层键。
// [参数] authIndex：宿主 auth_index。
// [返回] 顶层键映射。
// 最近修改时间：2026-10-21；改动原因：新增。
func (h *failoverFakeHost) docOf(authIndex string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.docs[authIndex]
}

// writeCount 返回累计写盘次数。
// [参数] 无。
// [返回] 写盘次数。
// 最近修改时间：2026-10-21；改动原因：新增。
func (h *failoverFakeHost) writeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writes
}

// withCPADisableSync 把管理 API 注入点替换为记录器，返回调用记录与恢复函数。
//
// [参数] t：测试上下文；enabled：是否配置密钥（false 模拟旧部署）。
// [返回] 调用记录切片指针与恢复函数。
// 最近修改时间：2026-10-28；改动原因：新增，从 failover_disable_test.go 迁入。
func withCPADisableSync(t *testing.T, enabled bool) (*[]cpaAuthFileStatusRequest, func()) {
	t.Helper()
	origDo := cpaDisableSyncDo
	origURL, origKey := loadedCPAManagement()
	var calls []cpaAuthFileStatusRequest
	if enabled {
		setCPAManagement("http://127.0.0.1:8317", "test-key")
		cpaDisableSyncDo = func(req *http.Request) (*hostHTTPResponse, error) {
			var body cpaAuthFileStatusRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				return nil, err
			}
			calls = append(calls, body)
			return &hostHTTPResponse{StatusCode: http.StatusOK}, nil
		}
	} else {
		setCPAManagement("", "")
	}
	return &calls, func() {
		cpaDisableSyncDo = origDo
		setCPAManagement(origURL, origKey)
	}
}

// jsonMarshalForTest 把任意值序列化成 JSON 字节，供配置注入类用例复用。
//
// [参数] v：待序列化的值。
// [返回] JSON 字节与错误。
// 最近修改时间：2026-12-13；改动原因：新增，从 failover_disable_test.go 迁入。
func jsonMarshalForTest(v any) ([]byte, error) {
	return json.Marshal(v)
}

// mustMarshalMap 把映射序列化回字节，失败即终止用例。
//
// [参数] t：测试上下文；doc：待序列化映射。
// [返回] JSON 字节。
// 最近修改时间：2026-10-22；改动原因：新增，从 failover_disable_test.go 迁入。
func mustMarshalMap(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// hostMergedStorageJSON 复刻宿主 mergedStorageJSON：StorageJSON 为底，Metadata 逐键覆盖。
//
// [参数] t：测试上下文；storage：插件回传的凭据存储；meta：插件回传的元数据。
// [返回] 宿主重建出的顶层文档。
// 最近修改时间：2026-10-22；改动原因：新增，从 failover_disable_test.go 迁入。
func hostMergedStorageJSON(t *testing.T, storage []byte, meta map[string]any) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(storage, &out); err != nil {
		t.Fatalf("storage parse: %v", err)
	}
	for k, v := range meta {
		out[k] = v
	}
	return out
}

// clearPermanentBansForTest 清空永久封禁内存集合，仅供测试清场使用。
//
// 它与 sidecar 内存镜像是两回事：内存集合是路由热路径的快速判据，sidecar
// 才是真相源。清空内存集合不会动盘上文件（那是 clearFailoverStateForTest 的职责）。
//
// [参数] 无。
// [返回] 无。
// 最近修改时间：2026-12-13；改动原因：新增。
func clearPermanentBansForTest() {
	permanentBanMu.Lock()
	permanentBanned = make(map[string]struct{})
	permanentBanMu.Unlock()
}
