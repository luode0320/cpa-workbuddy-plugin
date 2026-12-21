package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// makeImageTestPNG 生成一张纯色测试 PNG，尺寸与颜色可控。
// [参数] t: 测试上下文；width: 宽度；height: 高度；r/g/b: 像素颜色。
// [返回] PNG 字节。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片输入用例夹具。
func makeImageTestPNG(t *testing.T, width, height int, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	fill := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if errEncode := png.Encode(&buf, img); errEncode != nil {
		t.Fatalf("生成测试 PNG 失败：%v", errEncode)
	}
	return buf.Bytes()
}

// imageTestDataURL 把图片字节包装成 base64 data URL。
// [参数] mimeType: 媒体类型；data: 图片字节。
// [返回] data URL。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片输入用例夹具。
func imageTestDataURL(mimeType string, data []byte) string {
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// marshalImageTestMessages 把消息结构编码成 json.RawMessage。
// [参数] t: 测试上下文；messages: 消息列表。
// [返回] JSON 原文。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，避免手写 JSON 转义出错。
func marshalImageTestMessages(t *testing.T, messages []map[string]any) json.RawMessage {
	t.Helper()
	raw, errMarshal := json.Marshal(messages)
	if errMarshal != nil {
		t.Fatalf("编码消息失败：%v", errMarshal)
	}
	return raw
}

// TestExtractImageInputsFromOpenAIDataURL 校验 Openai image_url data URL 的提取、尺寸与去重。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片提取主路径用例。
func TestExtractImageInputsFromOpenAIDataURL(t *testing.T) {
	bitmap := makeImageTestPNG(t, 4, 3, 200, 10, 10)
	dataURL := imageTestDataURL("image/png", bitmap)
	raw := marshalImageTestMessages(t, []map[string]any{{
		"role": "user",
		"content": []map[string]any{
			{"type": "text", "text": "看图"},
			{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
		},
	}})
	if !messageHasImages(raw) {
		t.Fatal("带图片片段的消息应被判定为带图")
	}
	images, errExtract := extractImageInputs(raw)
	if errExtract != nil {
		t.Fatalf("提取图片失败：%v", errExtract)
	}
	if len(images) != 1 {
		t.Fatalf("相同图片应去重后只剩 1 张，实际 %d 张", len(images))
	}
	if images[0].Format != "png" || images[0].Width != 4 || images[0].Height != 3 {
		t.Errorf("格式或尺寸识别错误：%+v", images[0])
	}
	if images[0].Name != "image.png" {
		t.Errorf("data URL 的默认文件名应为 image.png，实际 %q", images[0].Name)
	}
	wantDigest := fmt.Sprintf("%x", sha256.Sum256(bitmap))
	if images[0].Digest != wantDigest {
		t.Errorf("摘要应为 %s，实际 %s", wantDigest, images[0].Digest)
	}
}

// TestExtractImageInputsVariants 校验 input_image 与 Anthropic image source 变体。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，多协议图片片段兼容用例。
func TestExtractImageInputsVariants(t *testing.T) {
	first := makeImageTestPNG(t, 2, 5, 10, 20, 30)
	second := makeImageTestPNG(t, 6, 4, 40, 50, 60)
	raw := marshalImageTestMessages(t, []map[string]any{{
		"role": "user",
		"content": []map[string]any{
			{"type": "input_image", "image_url": imageTestDataURL("image/png", first)},
			{"type": "image", "source": map[string]any{
				"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(second),
			}},
		},
	}})
	images, errExtract := extractImageInputs(raw)
	if errExtract != nil {
		t.Fatalf("提取图片失败：%v", errExtract)
	}
	if len(images) != 2 {
		t.Fatalf("应提取到 2 张图片，实际 %d 张", len(images))
	}
	if images[0].Width != 2 || images[0].Height != 5 {
		t.Errorf("第一张尺寸错误：%+v", images[0])
	}
	if images[1].Width != 6 || images[1].Height != 4 {
		t.Errorf("第二张尺寸错误：%+v", images[1])
	}

	textOnly := marshalImageTestMessages(t, []map[string]any{{
		"role":    "user",
		"content": "只有文本",
	}})
	if messageHasImages(textOnly) {
		t.Fatal("纯文本消息不应被判定为带图")
	}
	if imagesText, errText := extractImageInputs(textOnly); errText != nil || len(imagesText) != 0 {
		t.Errorf("纯文本消息不应提取到图片：%v %v", imagesText, errText)
	}
}

// TestExtractImageInputsCapsCount 校验超过张数上限时保留最新的图片。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片上限截断用例。
func TestExtractImageInputsCapsCount(t *testing.T) {
	parts := make([]map[string]any, 0, maxImagesPerRequest+2)
	var lastBytes []byte
	for i := 0; i < maxImagesPerRequest+2; i++ {
		bitmap := makeImageTestPNG(t, 2, 2, uint8(10+i*20), uint8(i), uint8(255-i))
		lastBytes = bitmap
		parts = append(parts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": imageTestDataURL("image/png", bitmap)},
		})
	}
	raw := marshalImageTestMessages(t, []map[string]any{{"role": "user", "content": parts}})
	images, errExtract := extractImageInputs(raw)
	if errExtract != nil {
		t.Fatalf("提取图片失败：%v", errExtract)
	}
	if len(images) != maxImagesPerRequest {
		t.Fatalf("应截断到 %d 张，实际 %d 张", maxImagesPerRequest, len(images))
	}
	wantLast := fmt.Sprintf("%x", sha256.Sum256(lastBytes))
	if images[len(images)-1].Digest != wantLast {
		t.Error("截断后应保留最新的一张图片")
	}
}

// TestExtractImageInputsRejectsUnsupported 校验不支持的图片格式与缺失地址会报错。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，非法图片输入负向用例。
func TestExtractImageInputsRejectsUnsupported(t *testing.T) {
	badFormat := marshalImageTestMessages(t, []map[string]any{{
		"role": "user",
		"content": []map[string]any{{
			"type":      "image_url",
			"image_url": map[string]any{"url": imageTestDataURL("text/plain", []byte("hello"))},
		}},
	}})
	if _, errExtract := extractImageInputs(badFormat); errExtract == nil || !strings.Contains(errExtract.Error(), "不支持的图片格式") {
		t.Errorf("非图片字节应报格式不支持，实际 %v", errExtract)
	}

	notBase64 := marshalImageTestMessages(t, []map[string]any{{
		"role": "user",
		"content": []map[string]any{{
			"type":      "image_url",
			"image_url": map[string]any{"url": "data:image/png,abc"},
		}},
	}})
	if _, errExtract := extractImageInputs(notBase64); errExtract == nil || !strings.Contains(errExtract.Error(), "仅支持 base64") {
		t.Errorf("非 base64 data URL 应报错，实际 %v", errExtract)
	}

	missingURL := marshalImageTestMessages(t, []map[string]any{{
		"role":    "user",
		"content": []map[string]any{{"type": "image_url"}},
	}})
	if _, errExtract := extractImageInputs(missingURL); errExtract == nil || !strings.Contains(errExtract.Error(), "缺少 image_url") {
		t.Errorf("缺失 image_url 应报错，实际 %v", errExtract)
	}
}

// TestBuildCompletionRequestWithImages 校验图片附件块的顺序、字段与无图请求形状不变。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，附件块请求体形状用例。
func TestBuildCompletionRequestWithImages(t *testing.T) {
	sa := completionTestAccount()
	mode := textMode()
	body := buildCompletionRequest(newRequestInput(requestInput{
		Account: sa,
		Text:    "这两张图有什么区别",
		Mode:    mode,
		Images: []uploadedImage{
			{URI: "tos-uri-1", CDNURL: "https://cdn.example.com/a.png", Name: "a.png", Format: "png", Width: 128, Height: 64},
			{URI: "tos-uri-2", CDNURL: "https://cdn.example.com/b.png", Name: "b.png", Format: "png"},
		},
	}))
	if len(body.Messages) != 1 {
		t.Fatalf("应只有一条消息，实际 %d 条", len(body.Messages))
	}
	blocks := body.Messages[0].ContentBlock
	if len(blocks) != 3 {
		t.Fatalf("应有 2 个附件块 + 1 个文本块，实际 %d 块", len(blocks))
	}
	first := blocks[0]
	if first.BlockType != blockTypeAttachment {
		t.Errorf("第一个块应为附件块 %d，实际 %d（顺序错会被上游忽略）", blockTypeAttachment, first.BlockType)
	}
	if !first.IsFinish || first.PatchType != attachmentPatchType {
		t.Errorf("附件块应带 is_finish=true、patch_type=%d，实际 %+v", attachmentPatchType, first)
	}
	if first.Content.AttachmentBlock == nil || len(first.Content.AttachmentBlock.Attachments) != 1 {
		t.Fatalf("附件块缺少 attachments：%+v", first.Content.AttachmentBlock)
	}
	item := first.Content.AttachmentBlock.Attachments[0]
	if item.Type != attachmentTypeImage || item.Identifier == "" || item.Image.URI != "tos-uri-1" {
		t.Errorf("附件字段错误：%+v", item)
	}
	ori := item.Image.ImageOri
	if ori.URL != "https://cdn.example.com/a.png" || ori.Width != 128 || ori.Height != 64 || ori.Format != "png" {
		t.Errorf("image_ori 字段错误：%+v", ori)
	}
	if ori.URLFormats == nil {
		t.Error("image_ori.url_formats 应显式发空对象")
	}
	// 第二张未给宽高：应回落默认边长 64。
	secondOri := blocks[1].Content.AttachmentBlock.Attachments[0].Image.ImageOri
	if secondOri.Width != defaultImageDimension || secondOri.Height != defaultImageDimension {
		t.Errorf("缺省宽高应回落 %d，实际 %+v", defaultImageDimension, secondOri)
	}
	textBlock := blocks[2]
	if textBlock.BlockType != blockTypeText || textBlock.Content.TextBlock == nil || textBlock.Content.TextBlock.Text != "这两张图有什么区别" {
		t.Errorf("最后一个块应为文本块：%+v", textBlock)
	}
	if textBlock.IsFinish || textBlock.PatchType != 0 {
		t.Error("文本块不应带上 is_finish/patch_type（既有请求形状保持不变）")
	}

	// 无图请求的内容块不出现附件块与新增字段（只查 content_block：ext 扩展里
	// 本来就有 "is_finish": "1" 等键，不能对整份请求体做字符串匹配）。
	plain := buildCompletionRequest(newRequestInput(requestInput{Account: sa, Text: "纯文本", Mode: mode}))
	plainBlocks, errMarshal := json.Marshal(plain.Messages[0].ContentBlock)
	if errMarshal != nil {
		t.Fatalf("编码纯文本内容块失败：%v", errMarshal)
	}
	for _, absent := range []string{"attachment_block", "is_finish", "patch_type"} {
		if strings.Contains(string(plainBlocks), absent) {
			t.Errorf("纯文本内容块不应出现 %q：%s", absent, truncateText(string(plainBlocks), 200))
		}
	}

	// 视频确认轮即使传入图片也不组装附件块。
	videoMode := generationMode{Skill: skillVideoGen, Kind: "video"}
	videoResume := resumePoint{ConversationID: "conv-1"}
	confirm := buildCompletionRequest(newRequestInput(requestInput{
		Account: sa,
		Text:    "确认",
		Mode:    videoMode,
		Resume:  videoResume,
		Images:  []uploadedImage{{URI: "tos-uri-1", CDNURL: "https://cdn.example.com/a.png", Format: "png", Width: 1, Height: 1}},
	}))
	if len(confirm.Messages[0].ContentBlock) != 1 || confirm.Messages[0].ContentBlock[0].BlockType != blockTypeText {
		t.Errorf("视频确认轮不应带图片附件块：%+v", confirm.Messages[0].ContentBlock)
	}
}

// TestImageEndpointURLQuery 校验图片端点 query 参数集与 msToken 追加规则。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，端点拼装用例。
func TestImageEndpointURLQuery(t *testing.T) {
	sa := completionTestAccount()
	endpoint := imageEndpointURL(sa, "", imageUploadPath)
	if !strings.Contains(endpoint, imageUploadPath+"?") || !strings.Contains(endpoint, "aid="+doubaoAID) {
		t.Errorf("端点应使用业务参数集：%s", endpoint)
	}
	if strings.Contains(endpoint, "msToken=") {
		t.Errorf("账号没有 msToken 时不应带上该参数：%s", endpoint)
	}
	sa.MsToken = "real-token-value"
	withToken := imageEndpointURL(sa, "", imageFileURLPath)
	if !strings.Contains(withToken, "msToken=real-token-value") {
		t.Errorf("账号有 msToken 时应一并带上：%s", withToken)
	}
	if overridden := imageEndpointURL(sa, "http://127.0.0.1:1/upload", imageUploadPath); overridden != "http://127.0.0.1:1/upload" {
		t.Errorf("测试覆盖点应直接生效，实际 %s", overridden)
	}
}

// imageUploadTestServer 是图片两步上传的 httptest 服务端夹具。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，集中校验 multipart 与 JSON 请求。
type imageUploadTestServer struct {
	server         *httptest.Server
	mu             sync.Mutex
	uploadCalls    int
	fileURLCalls   int
	expectCSRF     string
	lastFileType   string
	lastPartType   string
	lastUploadBody []byte
}

// newImageUploadTestServer 启动图片两步上传测试服务端。
// [参数] t: 测试上下文；uploadCode: 上传端点业务码（0 表示成功）；uploadPayload: 上传端点响应；
// fileURLPayload: 换地址端点响应。
// [返回] 测试服务端夹具。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片上传链路夹具。
func newImageUploadTestServer(t *testing.T, uploadCode int, uploadPayload, fileURLPayload string) *imageUploadTestServer {
	t.Helper()
	fixture := &imageUploadTestServer{expectCSRF: "test_csrf_value"}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case imageUploadPath:
			fixture.mu.Lock()
			fixture.uploadCalls++
			fixture.mu.Unlock()
			if r.Method != http.MethodPost {
				t.Errorf("上传端点应为 POST，实际 %s", r.Method)
			}
			if got := r.Header.Get("x-tt-passport-csrf-token"); got != fixture.expectCSRF {
				t.Errorf("x-tt-passport-csrf-token 应为 %q，实际 %q", fixture.expectCSRF, got)
			}
			if errParse := r.ParseMultipartForm(1 << 20); errParse != nil {
				t.Errorf("上传请求不是合法 multipart：%v", errParse)
			}
			file, header, errFile := r.FormFile("data")
			if errFile != nil {
				t.Errorf("缺少 data 文件字段：%v", errFile)
			} else {
				body, _ := io.ReadAll(file)
				_ = file.Close()
				fixture.mu.Lock()
				fixture.lastUploadBody = body
				fixture.lastPartType = header.Header.Get("Content-Type")
				fixture.mu.Unlock()
			}
			fixture.mu.Lock()
			fixture.lastFileType = r.FormValue("file_type")
			fixture.mu.Unlock()
			if uploadCode != 0 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(uploadPayload))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(uploadPayload))
		case imageFileURLPath:
			fixture.mu.Lock()
			fixture.fileURLCalls++
			fixture.mu.Unlock()
			body, _ := io.ReadAll(r.Body)
			var parsed struct {
				Uris         []string `json:"uris"`
				Type         string   `json:"type"`
				Format       string   `json:"format"`
				ExpireSecond int      `json:"expire_second"`
			}
			if errJSON := json.Unmarshal(body, &parsed); errJSON != nil {
				t.Errorf("换地址请求不是合法 JSON：%v", errJSON)
			} else {
				if len(parsed.Uris) != 1 || parsed.Uris[0] != "tos-short-uri" {
					t.Errorf("uris 应为 [tos-short-uri]，实际 %v", parsed.Uris)
				}
				if parsed.Type != "image" || parsed.Format != "png" || parsed.ExpireSecond != imageFileURLExpireSeconds {
					t.Errorf("换地址请求字段错误：%+v", parsed)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fileURLPayload))
		default:
			http.NotFound(w, r)
		}
	}))
	return fixture
}

// TestUploadImagesForRequestTwoStepAndCache 校验两步上传链路、请求形状与缓存命中。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，上传链路主用例。
func TestUploadImagesForRequestTwoStepAndCache(t *testing.T) {
	restoreThrottle := swapThrottleSetting(testThrottleSetting(2, 0, time.Millisecond))
	defer restoreThrottle()

	bitmap := makeImageTestPNG(t, 3, 2, 1, 2, 3)
	fixture := newImageUploadTestServer(t, 0,
		`{"code":0,"data":{"uri":"tos-short-uri"}}`,
		`{"code":0,"data":{"file_urls":[{"uri":"tos-full-uri","main_url":"https://cdn.example.com/uploaded.png"}]}}`)
	defer fixture.server.Close()
	restoreUpload := swapImageUploadEndpoint(fixture.server.URL + imageUploadPath)
	defer restoreUpload()
	restoreFileURL := swapImageFileURLEndpoint(fixture.server.URL + imageFileURLPath)
	defer restoreFileURL()

	sa := completionTestAccount()
	sa.AuthID = doubaoAuthFilePrefix + "imageuploadtest"
	sa.CookieHeader = validCookieHeader + "; passport_csrf_token=test_csrf_value"
	images := []imageInput{{
		Data:   bitmap,
		Name:   "a.png",
		Format: "png",
		Digest: "image-test-digest-1",
		Width:  3,
		Height: 2,
	}}

	uploaded, errUpload := uploadImagesForRequest(context.Background(), sa, images)
	if errUpload != nil {
		t.Fatalf("上传图片失败：%v", errUpload)
	}
	if len(uploaded) != 1 {
		t.Fatalf("应返回 1 条附件元数据，实际 %d 条", len(uploaded))
	}
	if uploaded[0].URI != "tos-full-uri" || uploaded[0].CDNURL != "https://cdn.example.com/uploaded.png" {
		t.Errorf("附件元数据错误：%+v", uploaded[0])
	}
	if uploaded[0].Width != 3 || uploaded[0].Height != 2 || uploaded[0].Format != "png" || uploaded[0].Name != "a.png" {
		t.Errorf("附件元数据应保留原始尺寸与名称：%+v", uploaded[0])
	}
	fixture.mu.Lock()
	uploadCalls := fixture.uploadCalls
	fileURLCalls := fixture.fileURLCalls
	lastFileType := fixture.lastFileType
	lastPartType := fixture.lastPartType
	lastUploadBody := append([]byte(nil), fixture.lastUploadBody...)
	fixture.mu.Unlock()
	if uploadCalls != 1 || fileURLCalls != 1 {
		t.Fatalf("两步上传应各请求一次，实际上传 %d 次、换地址 %d 次", uploadCalls, fileURLCalls)
	}
	if lastFileType != "png" {
		t.Errorf("file_type 字段应为 png，实际 %q", lastFileType)
	}
	if lastPartType != "image/png" {
		t.Errorf("data 字段 Content-Type 应为 image/png，实际 %q", lastPartType)
	}
	if !bytes.Equal(lastUploadBody, bitmap) {
		t.Error("上传的字节应与原图一致")
	}

	// 同账号同内容再次请求：命中缓存，不再打上游。
	if _, errAgain := uploadImagesForRequest(context.Background(), sa, images); errAgain != nil {
		t.Fatalf("缓存命中时不应失败：%v", errAgain)
	}
	fixture.mu.Lock()
	if fixture.uploadCalls != 1 || fixture.fileURLCalls != 1 {
		t.Errorf("缓存命中后不应再次上传，实际上传 %d 次、换地址 %d 次", fixture.uploadCalls, fixture.fileURLCalls)
	}
	fixture.mu.Unlock()

	// 换账号后缓存不串号：同一图片应重新上传。
	otherAccount := completionTestAccount()
	otherAccount.AuthID = doubaoAuthFilePrefix + "imageuploadtest-other"
	otherAccount.CookieHeader = sa.CookieHeader
	if _, errOther := uploadImagesForRequest(context.Background(), otherAccount, images); errOther != nil {
		t.Fatalf("其他账号上传失败：%v", errOther)
	}
	fixture.mu.Lock()
	if fixture.uploadCalls != 2 {
		t.Errorf("不同账号应各自上传一次，实际上传 %d 次", fixture.uploadCalls)
	}
	fixture.mu.Unlock()
}

// TestUploadImagesForRequestSurfacesUpstreamErrors 校验上传与换地址失败会转成上游错误。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，上传失败路径用例。
func TestUploadImagesForRequestSurfacesUpstreamErrors(t *testing.T) {
	restoreThrottle := swapThrottleSetting(testThrottleSetting(2, 0, time.Millisecond))
	defer restoreThrottle()

	bitmap := makeImageTestPNG(t, 2, 2, 9, 9, 9)
	images := []imageInput{{
		Data:   bitmap,
		Name:   "b.png",
		Format: "png",
		Digest: "image-test-digest-error",
		Width:  2,
		Height: 2,
	}}

	t.Run("上传返回业务错误", func(t *testing.T) {
		fixture := newImageUploadTestServer(t, 1, `{"code":710012001,"msg":"login required"}`, `{}`)
		defer fixture.server.Close()
		restoreUpload := swapImageUploadEndpoint(fixture.server.URL + imageUploadPath)
		defer restoreUpload()
		restoreFileURL := swapImageFileURLEndpoint(fixture.server.URL + imageFileURLPath)
		defer restoreFileURL()

		sa := completionTestAccount()
		sa.AuthID = doubaoAuthFilePrefix + "imageuploadtest-error"
		sa.CookieHeader = validCookieHeader + "; passport_csrf_token=test_csrf_value"
		_, errUpload := uploadImagesForRequest(context.Background(), sa, images)
		if errUpload == nil {
			t.Fatal("上游业务码非 0 时应报错")
		}
		var up *upstreamError
		if !errors.As(errUpload, &up) || up.Code != 710012001 {
			t.Errorf("错误应携带上游业务码 710012001，实际 %v", errUpload)
		}
	})

	t.Run("换地址返回非法响应", func(t *testing.T) {
		fixture := newImageUploadTestServer(t, 0,
			`{"code":0,"data":{"uri":"tos-short-uri"}}`,
			`{"code":0,"data":{"file_urls":[]}}`)
		defer fixture.server.Close()
		restoreUpload := swapImageUploadEndpoint(fixture.server.URL + imageUploadPath)
		defer restoreUpload()
		restoreFileURL := swapImageFileURLEndpoint(fixture.server.URL + imageFileURLPath)
		defer restoreFileURL()

		sa := completionTestAccount()
		sa.AuthID = doubaoAuthFilePrefix + "imageuploadtest-error"
		sa.CookieHeader = validCookieHeader + "; passport_csrf_token=test_csrf_value"
		_, errUpload := uploadImagesForRequest(context.Background(), sa, images)
		if errUpload == nil || !strings.Contains(errUpload.Error(), "file_urls") {
			t.Errorf("缺少 file_urls 应报错，实际 %v", errUpload)
		}
	})
}

// TestExecutorExecuteImageInputEndToEnd 校验图片输入经 executor 全链路进入附件块。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，端到端接线用例。
func TestExecutorExecuteImageInputEndToEnd(t *testing.T) {
	restoreThrottle := swapThrottleSetting(testThrottleSetting(2, 0, time.Millisecond))
	defer restoreThrottle()

	bitmap := makeImageTestPNG(t, 5, 5, 123, 45, 67)
	dataURL := imageTestDataURL("image/png", bitmap)

	// 1. 图片上传与换地址服务端。
	fixture := newImageUploadTestServer(t, 0,
		`{"code":0,"data":{"uri":"tos-short-uri"}}`,
		`{"code":0,"data":{"file_urls":[{"uri":"tos-full-uri","main_url":"https://cdn.example.com/e2e.png"}]}}`)
	defer fixture.server.Close()
	restoreUpload := swapImageUploadEndpoint(fixture.server.URL + imageUploadPath)
	defer restoreUpload()
	restoreFileURL := swapImageFileURLEndpoint(fixture.server.URL + imageFileURLPath)
	defer restoreFileURL()

	// 2. /chat/completion 服务端：抓请求体后返回最小 SSE。
	stream := strings.Join([]string{
		"event: SSE_ACK",
		`data: {"ack_client_meta":{"conversation_id":"conv-img"}}`,
		"",
		"event: STREAM_MSG_NOTIFY",
		`data: {"content":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"看到了"}}}]}}`,
		"",
		"event: SSE_REPLY_END",
		"data: {}",
		"",
	}, "\n")
	var captured []byte
	var capturedMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capturedMu.Lock()
		captured = body
		capturedMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	defer srv.Close()
	restoreCompletion := swapCompletionEndpoint(srv.URL)
	defer restoreCompletion()

	sa := completionTestAccount()
	sa.AuthID = doubaoAuthFilePrefix + "imagee2etest"
	sa.CookieHeader = validCookieHeader + "; passport_csrf_token=test_csrf_value"
	storage, errMarshal := json.Marshal(sa)
	if errMarshal != nil {
		t.Fatalf("编码账号失败：%v", errMarshal)
	}
	payload, errPayload := json.Marshal(map[string]any{
		"model": "doubao/deepseek-v4-flash",
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "图里是什么"},
				{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			},
		}},
	})
	if errPayload != nil {
		t.Fatalf("编码请求体失败：%v", errPayload)
	}
	raw, errReq := json.Marshal(pluginapi.ExecutorRequest{StorageJSON: storage, Payload: payload})
	if errReq != nil {
		t.Fatalf("编码执行请求失败：%v", errReq)
	}
	if _, errRun := executorExecute(raw); errRun != nil {
		t.Fatalf("执行失败：%v", errRun)
	}

	capturedMu.Lock()
	sent := append([]byte(nil), captured...)
	capturedMu.Unlock()
	var request completionRequest
	if errUnmarshal := json.Unmarshal(sent, &request); errUnmarshal != nil {
		t.Fatalf("上游请求体不是合法 JSON：%v", errUnmarshal)
	}
	if len(request.Messages) != 1 || len(request.Messages[0].ContentBlock) != 2 {
		t.Fatalf("上游请求应含 1 个附件块 + 1 个文本块，实际 %+v", request.Messages)
	}
	if request.Messages[0].ContentBlock[0].BlockType != blockTypeAttachment || request.Messages[0].ContentBlock[1].BlockType != blockTypeText {
		t.Errorf("块顺序或类型错误：%+v", request.Messages[0].ContentBlock)
	}
	attachment := request.Messages[0].ContentBlock[0].Content.AttachmentBlock
	if attachment == nil || len(attachment.Attachments) != 1 || attachment.Attachments[0].Image.URI != "tos-full-uri" {
		t.Errorf("附件块未带上上传结果：%+v", attachment)
	}
	if attachment != nil && attachment.Attachments[0].Image.ImageOri.URL != "https://cdn.example.com/e2e.png" {
		t.Errorf("附件块 image_ori.url 应为换取到的 CDN 地址：%+v", attachment.Attachments[0].Image.ImageOri)
	}
	textBlock := request.Messages[0].ContentBlock[1].Content.TextBlock
	if textBlock == nil || !strings.Contains(textBlock.Text, "图里是什么") || !strings.Contains(textBlock.Text, imagePlaceholder) {
		t.Errorf("文本块应保留正文与图片占位：%+v", textBlock)
	}
}

// TestExecutorExecuteVideoRejectsImages 校验视频模型遇到图片输入直接报错而不是静默丢弃。
// [参数] t: 测试上下文。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，视频模型图片输入负向用例。
func TestExecutorExecuteVideoRejectsImages(t *testing.T) {
	bitmap := makeImageTestPNG(t, 2, 2, 3, 3, 3)
	dataURL := imageTestDataURL("image/png", bitmap)
	storage, _ := json.Marshal(completionTestAccount())
	payload, _ := json.Marshal(map[string]any{
		"model": "doubao/video",
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "做成视频"},
				{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			},
		}},
	})
	raw, _ := json.Marshal(pluginapi.ExecutorRequest{StorageJSON: storage, Payload: payload})
	if _, errRun := executorExecute(raw); errRun == nil || !strings.Contains(errRun.Error(), "视频模型不支持图片输入") {
		t.Errorf("视频模型带图应直接报错，实际 %v", errRun)
	}
	if _, errStream := executorExecuteStream(raw); errStream == nil || !strings.Contains(errStream.Error(), "视频模型不支持图片输入") {
		t.Errorf("视频模型流式带图应直接报错，实际 %v", errStream)
	}
}
