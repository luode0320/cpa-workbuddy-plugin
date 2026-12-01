package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	usagestats "github.com/luode0320/cpa-workbuddy-plugin/token-usage-tracker/usage_stats"
)

// TestFeedIngestRotationRegrowsBeyondOldOffset 锁定「轮转后文件重新长到超过
// 旧 offset」的数据丢失缺陷。
//
// 场景：feed 读到 offset=N 后文件被轮转（截断重写），若在两次 5s 轮询之间
// 新内容已经超过 N 字节，那么 `offset <= size` 仍然成立 ⇒ 旧逻辑会从文件
// 中间继续读，前 N 字节的新记录被永久跳过。轮转测试原有用例只覆盖「截断后
// 文件比旧 offset 更小」，因此漏掉了这条路径。
//
// 判据：轮转并重新长到超过旧 offset 后，新文件里的**每一行**都必须进入统计。
func TestFeedIngestRotationRegrowsBeyondOldOffset(t *testing.T) {
	resetFeedState()
	defer resetFeedState()

	dir := t.TempDir()
	store, err := usagestats.Open(usagestats.Config{
		DataPath:       filepath.Join(dir, "s.db"),
		RetentionDays:  365,
		FlushInterval:  time.Second,
		FlushMaxRecords: 100,
		SyncOnRecord:   true,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	feedPath := filepath.Join(dir, "feed.ndjson")
	now := time.Now().UTC()
	trackerCfgMu.Lock()
	trackerCfg.FeedEnabled = true
	trackerCfg.FeedPath = feedPath
	trackerCfgMu.Unlock()
	storeMu.Lock()
	usageStore = store
	storeMu.Unlock()

	// 1. 第一代文件：3 行，读完后 offset = 3 行总长。
	gen1 := ""
	for i := 0; i < 3; i++ {
		gen1 += validFeedLine(now.Format(time.RFC3339Nano), "gen1-model", "u-1", 10, 10, 20) + "\n"
	}
	if err := os.WriteFile(feedPath, []byte(gen1), 0o644); err != nil {
		t.Fatalf("write gen1: %v", err)
	}
	syncUsageFeed()

	feedSyncMu.Lock()
	oldOffset := feedOffset
	feedSyncMu.Unlock()
	if oldOffset != int64(len(gen1)) {
		t.Fatalf("old offset = %d, want %d", oldOffset, len(gen1))
	}

	// 2. 轮转：整文件重写为**新内容**，并让它比旧 offset 更长。
	//    这正是原逻辑失效的边界：offset <= size 成立，但不是同一个文件。
	gen2 := ""
	for i := 0; i < 6; i++ {
		gen2 += validFeedLine(now.Format(time.RFC3339Nano), "gen2-model", "u-2", 1, 1, 2) + "\n"
	}
	if int64(len(gen2)) <= oldOffset {
		t.Fatalf("测试前提不成立：gen2(%d) 必须长于旧 offset(%d)", len(gen2), oldOffset)
	}
	if err := os.WriteFile(feedPath, []byte(gen2), 0o644); err != nil {
		t.Fatalf("write gen2: %v", err)
	}
	syncUsageFeed()

	// 3. 判据：第一代 3 条 + 第二代 6 条 = 9 条。若丢数据会少于 9。
	query := url.Values{}
	query.Set("range", "retention")
	result := store.HandleQuery(http.MethodGet, "/stats", query, nil, nil)
	if result.Status != http.StatusOK {
		t.Fatalf("/stats status = %d body=%s", result.Status, result.Body)
	}
	if got := jsonRequestsTotal(result.Body); got != 9 {
		t.Fatalf("total_requests = %d, want 9（轮转后新文件前 %d 字节被跳过 ⇒ 丢数据）", got, oldOffset)
	}
}
