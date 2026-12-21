package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

// 本文件实现图片输入：从多模态消息里提取图片、上传到豆包并换成附件元数据，
// 供 /chat/completion 组装 block_type=10052 的附件块。
//
// 链路参考 wangchuxiaoji-oss/doubao2api 的 upload_image 实现（两步）：
//  1. POST /samantha/pages/upload_image（multipart：data=文件字节、file_type=扩展名）
//     → data.uri；
//  2. POST /alice/message/get_file_url（JSON：uris/type/format/expire_second）
//     → data.file_urls[0].{uri, main_url}。
//
// 上传接口要求 x-tt-passport-csrf-token（取自 Cookie 里的 passport_csrf_token）。
// 附件块必须排在文本块之前，否则上游不把图片当输入。

const (
	// imageUploadPath 是图片上传端点路径。
	imageUploadPath = "/samantha/pages/upload_image"
	// imageFileURLPath 是文件地址换取端点路径（把上传得到的 uri 换成可访问的 CDN 地址）。
	imageFileURLPath = "/alice/message/get_file_url"
	// imagePlaceholder 是折叠提示词里代替图片的占位说明。
	imagePlaceholder = "[图片内容]"
	// imageOnlyPrompt 是消息只有图片没有文本时的兜底提问。
	imageOnlyPrompt = "请看图片内容。"
	// defaultImageDimension 是取不到真实宽高时的兜底边长（与参考实现一致）。
	defaultImageDimension = 64
	// attachmentTypeImage 是附件块里图片附件的类型取值。
	attachmentTypeImage = 1
	// attachmentPatchType 是附件块的 patch_type 取值。
	attachmentPatchType = 2
	// imageFileURLExpireSeconds 是换取文件地址时申请的过期秒数。
	imageFileURLExpireSeconds = 3600
	// maxImagesPerRequest 是单次请求最多携带的图片张数。
	maxImagesPerRequest = 8
	// maxImageBytes 是单张图片的字节上限（10MB）。
	maxImageBytes = 10 << 20
	// maxImageTotalBytes 是单次请求图片总字节上限（20MB）。
	maxImageTotalBytes = 20 << 20
	// imageDownloadTimeout 是下载远程图片的超时时间。
	imageDownloadTimeout = 15 * time.Second
	// imageDownloadMaxRedirects 是下载远程图片时允许的最大重定向次数。
	imageDownloadMaxRedirects = 3
	// imageUploadTimeout 是图片上传与换取地址请求的超时时间。
	imageUploadTimeout = 60 * time.Second
	// imageCacheTTL 是上传结果缓存的有效期（CDN 地址申请了 1 小时，留 15 分钟余量）。
	imageCacheTTL = 45 * time.Minute
	// imageCacheMaxEntries 是上传结果缓存的最大条目数。
	imageCacheMaxEntries = 256
	// upstreamUnknownReason 是上游错误响应没有 msg 时的兜底说明。
	upstreamUnknownReason = "未知原因"
)

// imageInput 是从请求消息里提取出的一张待上传图片。
type imageInput struct {
	// Data 是图片原始字节。
	Data []byte
	// Name 是上传时使用的文件名。
	Name string
	// Format 是扩展名（png/jpg/gif/webp）。
	Format string
	// Digest 是图片内容的 sha256 摘要，用作去重与缓存键。
	Digest string
	// Width 是图片像素宽度，取不到真实值时回落 defaultImageDimension。
	Width int
	// Height 是图片像素高度，取不到真实值时回落 defaultImageDimension。
	Height int
}

// uploadedImage 是上传并换取地址后的图片附件元数据。
type uploadedImage struct {
	// URI 是附件引用的图片 uri。
	URI string
	// CDNURL 是图片可访问的 CDN 地址（image_ori.url）。
	CDNURL string
	// Name 是展示文件名。
	Name string
	// Format 是图片格式（png/jpg/gif/webp）。
	Format string
	// Width 是展示宽度。
	Width int
	// Height 是展示高度。
	Height int
}

// imageContentPart 是多模态 content 数组里的单个片段（兼容 OpenAI / Anthropic 形态）。
type imageContentPart struct {
	// Type 是片段类型（text / image_url / input_image / image）。
	Type string `json:"type"`
	// ImageURL 是 OpenAI 形态的图片地址：字符串或 {url: "…"} 对象。
	ImageURL json.RawMessage `json:"image_url"`
	// Source 是 Anthropic 形态的图片来源。
	Source *imageContentSource `json:"source"`
}

// imageContentSource 是 Anthropic 图片片段的 source 字段。
type imageContentSource struct {
	// Type 是来源类型：base64 或 url。
	Type string `json:"type"`
	// MediaType 是 base64 来源的媒体类型，如 image/png。
	MediaType string `json:"media_type"`
	// Data 是 base64 字节。
	Data string `json:"data"`
	// URL 是 url 来源的地址。
	URL string `json:"url"`
}

// messageHasImages 判断消息数组里是否存在图片片段。
//
// 只扫描 role=user 的消息：图片输入只从用户消息提取，与 extractImageInputs 同口径。
// 用途是通道选择：samantha 通道没有附件块，带图片的请求必须排除。
// [参数] raw: OpenAI messages 数组原文。
// [返回] 存在图片片段时返回 true。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，给通道选择提供图片判定。
func messageHasImages(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var msgs []chatMessage
	if json.Unmarshal(raw, &msgs) != nil {
		return false
	}
	for i := range msgs {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "user") {
			continue
		}
		var parts []imageContentPart
		if json.Unmarshal(msgs[i].Content, &parts) != nil {
			continue
		}
		for _, part := range parts {
			switch strings.ToLower(strings.TrimSpace(part.Type)) {
			case "image_url", "input_image", "image":
				return true
			}
		}
	}
	return false
}

// extractImageInputs 从 messages 里提取所有用户图片并规范化。
//
// 支持三种片段形态：OpenAI 的 image_url（对象或字符串）、Responses 的 input_image
// 与 Anthropic 的 image（source base64/url）。图片地址可以是 data URL 或 http(s)。
// 相同内容按 sha256 去重并保留最后一次出现；超过张数或总字节上限时丢弃最早的图片。
// [参数] raw: OpenAI messages 数组原文。
// [返回] 待上传图片列表（按出现顺序）与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片输入提取入口。
func extractImageInputs(raw json.RawMessage) ([]imageInput, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var msgs []chatMessage
	if errUnmarshal := json.Unmarshal(raw, &msgs); errUnmarshal != nil {
		return nil, fmt.Errorf("解析 messages 失败：%w", errUnmarshal)
	}
	client := newImageDownloadClient()
	var out []imageInput
	totalBytes := 0
	for i := range msgs {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "user") {
			continue
		}
		var parts []imageContentPart
		if json.Unmarshal(msgs[i].Content, &parts) != nil {
			continue
		}
		for _, part := range parts {
			kind := strings.ToLower(strings.TrimSpace(part.Type))
			if kind != "image_url" && kind != "input_image" && kind != "image" {
				continue
			}
			img, errImage := imageFromPart(client, part, kind)
			if errImage != nil {
				return nil, errImage
			}
			// 1. 按内容摘要去重：重复图片只保留最后一次出现的位置。
			if dup := indexImageByDigest(out, img.Digest); dup >= 0 {
				totalBytes -= len(out[dup].Data)
				out = append(out[:dup], out[dup+1:]...)
			}
			out = append(out, img)
			totalBytes += len(img.Data)
		}
	}
	// 2. 张数上限：保留最新的 maxImagesPerRequest 张。
	if len(out) > maxImagesPerRequest {
		drop := len(out) - maxImagesPerRequest
		for _, img := range out[:drop] {
			totalBytes -= len(img.Data)
		}
		out = out[drop:]
		log.Printf("doubao：单次请求图片超过 %d 张，已丢弃最早的 %d 张", maxImagesPerRequest, drop)
	}
	// 3. 总字节上限：保留最新的图片直到不超过上限。
	for len(out) > 1 && totalBytes > maxImageTotalBytes {
		totalBytes -= len(out[0].Data)
		out = out[1:]
		log.Printf("doubao：单次请求图片总大小超过 %d 字节，已丢弃最早的一张", maxImageTotalBytes)
	}
	return out, nil
}

// indexImageByDigest 查找指定摘要的图片下标。
// [参数] images: 图片列表；digest: 内容摘要。
// [返回] 下标；不存在时返回 -1。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，去重查找。
func indexImageByDigest(images []imageInput, digest string) int {
	for i := range images {
		if images[i].Digest == digest {
			return i
		}
	}
	return -1
}

// imageFromPart 把单个图片片段解析成待上传图片。
// [参数] client: 远程图片下载客户端；part: 内容片段；kind: 归一后的片段类型。
// [返回] 图片与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，片段到图片的转换。
func imageFromPart(client *http.Client, part imageContentPart, kind string) (imageInput, error) {
	// 1. 取出图片地址：兼容字符串、对象与 Anthropic source 三种形态。
	rawURL := partImageURL(part)
	if rawURL == "" && part.Source != nil {
		switch strings.ToLower(strings.TrimSpace(part.Source.Type)) {
		case "base64":
			mediaType := strings.ToLower(strings.TrimSpace(part.Source.MediaType))
			if mediaType == "" {
				mediaType = "image/png"
			}
			rawURL = "data:" + mediaType + ";base64," + strings.TrimSpace(part.Source.Data)
		case "url":
			rawURL = strings.TrimSpace(part.Source.URL)
		}
	}
	if rawURL == "" {
		if kind == "image" {
			return imageInput{}, fmt.Errorf("图片片段缺少 source")
		}
		return imageInput{}, fmt.Errorf("图片片段缺少 image_url")
	}

	// 2. 取字节：data URL 本地解码，http(s) 下载。
	data, nameHint, errBytes := fetchImageBytes(client, rawURL)
	if errBytes != nil {
		return imageInput{}, errBytes
	}
	if len(data) == 0 {
		return imageInput{}, fmt.Errorf("图片内容为空")
	}
	if len(data) > maxImageBytes {
		return imageInput{}, fmt.Errorf("图片超过单张 %d MB 上限", maxImageBytes>>20)
	}

	// 3. 识别格式与真实尺寸，生成摘要。
	format, width, height, errDetect := detectImageFormat(data)
	if errDetect != nil {
		return imageInput{}, errDetect
	}
	name := strings.TrimSpace(nameHint)
	if name == "" || name == "." || name == "/" {
		name = "image." + format
	}
	sum := sha256.Sum256(data)
	return imageInput{
		Data:   data,
		Name:   name,
		Format: format,
		Digest: fmt.Sprintf("%x", sum),
		Width:  width,
		Height: height,
	}, nil
}

// partImageURL 取出 OpenAI 形态片段里的图片地址。
// [参数] part: 内容片段。
// [返回] 图片地址；缺失时返回空串。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，image_url 多形态解析。
func partImageURL(part imageContentPart) string {
	if len(part.ImageURL) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(part.ImageURL, &plain) == nil {
		return strings.TrimSpace(plain)
	}
	var object struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(part.ImageURL, &object) == nil {
		return strings.TrimSpace(object.URL)
	}
	return ""
}

// fetchImageBytes 按地址取得图片字节与文件名提示。
// [参数] client: 下载客户端；rawURL: data URL 或 http(s) 地址。
// [返回] 图片字节、文件名提示与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，data URL 解码与远程下载。
func fetchImageBytes(client *http.Client, rawURL string) ([]byte, string, error) {
	if strings.HasPrefix(strings.ToLower(rawURL), "data:") {
		data, errDecode := decodeImageDataURL(rawURL)
		if errDecode != nil {
			return nil, "", errDecode
		}
		return data, "", nil
	}
	parsed, errParse := url.Parse(rawURL)
	if errParse != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, "", fmt.Errorf("不支持的图片地址：%s", truncateText(rawURL, 120))
	}
	resp, errGet := client.Get(rawURL)
	if errGet != nil {
		return nil, "", fmt.Errorf("下载图片失败：%s", truncateText(errGet.Error(), 200))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("下载图片失败：HTTP %d", resp.StatusCode)
	}
	data, errRead := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if errRead != nil {
		return nil, "", fmt.Errorf("读取图片内容失败：%w", errRead)
	}
	return data, path.Base(parsed.Path), nil
}

// decodeImageDataURL 解码 base64 编码的图片 data URL。
// [参数] raw: 以 data: 开头的地址。
// [返回] 解码后的字节与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，data URL 解码。
func decodeImageDataURL(raw string) ([]byte, error) {
	comma := strings.Index(raw, ",")
	if comma < 0 {
		return nil, fmt.Errorf("图片 data URL 格式非法")
	}
	if !strings.Contains(strings.ToLower(raw[:comma]), ";base64") {
		return nil, fmt.Errorf("图片 data URL 仅支持 base64 编码")
	}
	payload := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, raw[comma+1:])
	decoded, errDecode := base64.StdEncoding.DecodeString(payload)
	if errDecode != nil {
		decoded, errDecode = base64.RawStdEncoding.DecodeString(payload)
	}
	if errDecode != nil {
		decoded, errDecode = base64.URLEncoding.DecodeString(payload)
	}
	if errDecode != nil {
		return nil, fmt.Errorf("图片 data URL 解码失败：%w", errDecode)
	}
	return decoded, nil
}

// newImageDownloadClient 构造远程图片下载客户端（限制超时与重定向次数）。
// [参数] 无。
// [返回] HTTP 客户端。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，避免图片地址无限重定向。
func newImageDownloadClient() *http.Client {
	return &http.Client{
		Timeout: imageDownloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= imageDownloadMaxRedirects {
				return fmt.Errorf("图片地址重定向次数过多")
			}
			return nil
		},
	}
}

// detectImageFormat 按魔数识别图片格式并读取像素尺寸。
//
// 只接受 png/jpg/gif/webp 四类；尺寸优先用标准库解码头读取真实值，
// 标准库没有解码器的格式（webp）回落 defaultImageDimension。
// [参数] data: 图片字节。
// [返回] 格式、宽度、高度与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，格式与尺寸识别。
func detectImageFormat(data []byte) (string, int, int, error) {
	format := ""
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		format = "png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		format = "jpg"
	case len(data) >= 6 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))):
		format = "gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		format = "webp"
	default:
		return "", 0, 0, fmt.Errorf("不支持的图片格式（仅支持 png/jpg/gif/webp）")
	}
	width, height := defaultImageDimension, defaultImageDimension
	if cfg, _, errDecodeConfig := image.DecodeConfig(bytes.NewReader(data)); errDecodeConfig == nil && cfg.Width > 0 && cfg.Height > 0 {
		width, height = cfg.Width, cfg.Height
	}
	return format, width, height, nil
}

// imageContentType 返回图片格式对应的 MIME 类型。
// [参数] format: 图片格式（png/jpg/gif/webp）。
// [返回] MIME 类型。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，jpeg 的 MIME 不是 image/jpg。
func imageContentType(format string) string {
	if format == "jpg" {
		return "image/jpeg"
	}
	return "image/" + format
}

// imageUploadCacheEntry 是一条上传结果缓存。
type imageUploadCacheEntry struct {
	// image 是缓存的上传结果。
	image uploadedImage
	// expiresAt 是缓存过期时间。
	expiresAt time.Time
}

// imageUploadCache 是上传结果的内存缓存：同一账号重复发送同一张图片时不再重复上传。
var imageUploadCache = struct {
	mu      sync.Mutex
	entries map[string]imageUploadCacheEntry
}{entries: map[string]imageUploadCacheEntry{}}

// imageCacheKey 拼接上传缓存键（账号 + 内容摘要）。
// [参数] sa: 账号；digest: 图片内容摘要。
// [返回] 缓存键。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，缓存键构造。
func imageCacheKey(sa *StoredAuth, digest string) string {
	return accountAuthID(sa) + "|" + digest
}

// lookupUploadedImage 查询上传缓存。
// [参数] key: 缓存键。
// [返回] 缓存的上传结果与是否命中。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，缓存读取。
func lookupUploadedImage(key string) (uploadedImage, bool) {
	imageUploadCache.mu.Lock()
	defer imageUploadCache.mu.Unlock()
	entry, ok := imageUploadCache.entries[key]
	if !ok {
		return uploadedImage{}, false
	}
	if time.Now().After(entry.expiresAt) {
		delete(imageUploadCache.entries, key)
		return uploadedImage{}, false
	}
	return entry.image, true
}

// storeUploadedImage 写入上传缓存并做过期与容量控制。
// [参数] key: 缓存键；img: 上传结果。
// [返回] 无。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，缓存写入。
func storeUploadedImage(key string, img uploadedImage) {
	imageUploadCache.mu.Lock()
	defer imageUploadCache.mu.Unlock()
	now := time.Now()
	for k, entry := range imageUploadCache.entries {
		if now.After(entry.expiresAt) {
			delete(imageUploadCache.entries, k)
		}
	}
	if len(imageUploadCache.entries) >= imageCacheMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, entry := range imageUploadCache.entries {
			if oldestKey == "" || entry.expiresAt.Before(oldest) {
				oldestKey = k
				oldest = entry.expiresAt
			}
		}
		if oldestKey != "" {
			delete(imageUploadCache.entries, oldestKey)
		}
	}
	imageUploadCache.entries[key] = imageUploadCacheEntry{image: img, expiresAt: now.Add(imageCacheTTL)}
}

// uploadImagesForRequest 把提取好的图片逐张上传并换取附件元数据。
//
// 命中缓存（同一账号 + 同一内容摘要）的图片不重复上传；未命中时整批只取一次
// 上游闸门许可、复用同一个 HTTP 客户端与 Cookie Jar，上传结束后统一落盘滚动 Cookie。
// [参数] ctx: 上下文；sa: 执行账号；images: 待上传图片。
// [返回] 与入参顺序一致的附件元数据与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片上传总入口。
func uploadImagesForRequest(ctx context.Context, sa *StoredAuth, images []imageInput) ([]uploadedImage, error) {
	if len(images) == 0 {
		return nil, nil
	}
	if sa == nil {
		return nil, fmt.Errorf("上传图片缺少执行账号")
	}
	result := make([]uploadedImage, len(images))
	var pending []int
	for i, img := range images {
		if cached, ok := lookupUploadedImage(imageCacheKey(sa, img.Digest)); ok {
			result[i] = cached
			continue
		}
		pending = append(pending, i)
	}
	if len(pending) == 0 {
		return result, nil
	}

	// 1. 与对话请求共用同一账号闸门：避免上传绕过节流把账号打进限流。
	ticket, errTicket := acquireUpstream(ctx, sa.AuthID, upstreamKindChat)
	if errTicket != nil {
		return nil, errTicket
	}
	var gateErr error
	defer func() {
		releaseUpstream(ticket, gateErr)
	}()

	client, jar := newUpstreamClient(sa, imageUploadTimeout)
	defer func() {
		_ = jar.persist(sa)
	}()

	// 2. 逐张完成两步上传：先取 uri，再换 CDN 地址。
	for _, i := range pending {
		img := images[i]
		uploaded, errUpload := uploadOneImage(ctx, client, sa, img)
		if errUpload != nil {
			gateErr = errUpload
			return nil, errUpload
		}
		storeUploadedImage(imageCacheKey(sa, img.Digest), uploaded)
		result[i] = uploaded
	}
	return result, nil
}

// uploadOneImage 完成一张图片的两步上传并组装附件元数据。
// [参数] ctx: 上下文；client: 上游客户端；sa: 执行账号；img: 待上传图片。
// [返回] 附件元数据与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，单张上传编排。
func uploadOneImage(ctx context.Context, client *http.Client, sa *StoredAuth, img imageInput) (uploadedImage, error) {
	shortURI, errUpload := uploadImageBytes(ctx, client, sa, img)
	if errUpload != nil {
		return uploadedImage{}, errUpload
	}
	fileURI, cdnURL, errFileURL := fetchImageFileURL(ctx, client, sa, shortURI, img.Format)
	if errFileURL != nil {
		return uploadedImage{}, errFileURL
	}
	name := strings.TrimSpace(img.Name)
	if name == "" {
		name = "image." + img.Format
	}
	return uploadedImage{
		URI:    fileURI,
		CDNURL: cdnURL,
		Name:   name,
		Format: img.Format,
		Width:  img.Width,
		Height: img.Height,
	}, nil
}

// imageUploadEndpointOverride 与 imageFileURLEndpointOverride 是图片链路两个端点的测试覆盖点；
// 生产路径下始终为空，端点由 doubaoSiteHost + 路径常量拼装。
var (
	imageUploadEndpointOverride  string
	imageFileURLEndpointOverride string
)

// swapImageUploadEndpoint 临时覆盖图片上传端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，让图片上传链路可在 httptest 下验证。
func swapImageUploadEndpoint(endpoint string) func() {
	prev := imageUploadEndpointOverride
	imageUploadEndpointOverride = endpoint
	return func() { imageUploadEndpointOverride = prev }
}

// swapImageFileURLEndpoint 临时覆盖文件地址换取端点，返回恢复函数（仅测试使用）。
// [参数] endpoint: 替换后的完整 URL；空串表示恢复默认。
// [返回] 恢复原值的函数。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，让文件地址换取链路可在 httptest 下验证。
func swapImageFileURLEndpoint(endpoint string) func() {
	prev := imageFileURLEndpointOverride
	imageFileURLEndpointOverride = endpoint
	return func() { imageFileURLEndpointOverride = prev }
}

// imageEndpointURL 拼接图片链路端点地址（支持测试覆盖）。
//
// query 参数集与业务端点同源；参考实现会在有真实 msToken 时一并带上，
// 空值或假值会触发限流，因此只在非空时追加。
// [参数] sa: 账号；override: 测试覆盖值；path: 端点路径。
// [返回] 完整 URL。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片端点地址拼装。
func imageEndpointURL(sa *StoredAuth, override, path string) string {
	if override != "" {
		return override
	}
	var extra map[string]string
	if token := strings.TrimSpace(sa.MsToken); token != "" {
		extra = map[string]string{"msToken": token}
	}
	return endpointURL(sa, path, extra)
}

// csrfTokenOf 取图片上传所需的 x-tt-passport-csrf-token 令牌。
//
// 先查原始 Cookie 快照里的 passport_csrf_token，没有时退回 passport_csrf_token_default，
// 再查滚动 Cookie 快照；都没有时返回空串（请求仍会发出，由上游判定）。
// [参数] sa: 账号。
// [返回] CSRF 令牌或空串。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，上传接口要求 CSRF 头。
func csrfTokenOf(sa *StoredAuth) string {
	if sa == nil {
		return ""
	}
	names := []string{"passport_csrf_token", "passport_csrf_token_default"}
	for _, name := range names {
		if v := cookieValue(sa.CookieHeader, name); v != "" {
			return v
		}
	}
	for _, c := range sa.Cookies {
		if c.Cookie.Value == "" {
			continue
		}
		for _, name := range names {
			if c.Cookie.Name == name {
				return c.Cookie.Value
			}
		}
	}
	return ""
}

// escapeFormFilename 把文件名里的引号与反斜杠替换掉，避免破坏 multipart 头。
// [参数] name: 文件名。
// [返回] 转义后的文件名。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，表单头转义。
func escapeFormFilename(name string) string {
	return strings.NewReplacer("\\", "_", "\"", "_").Replace(name)
}

// uploadImageBytes 上传图片字节并返回上游分配的短 uri。
//
// multipart 字段与参考实现一致：data=文件字节（Content-Type 为图片 MIME）、file_type=扩展名；
// 请求头带 x-tt-passport-csrf-token。
// [参数] ctx: 上下文；client: 上游客户端；sa: 执行账号；img: 待上传图片。
// [返回] 短 uri 与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，上传第一步。
func uploadImageBytes(ctx context.Context, client *http.Client, sa *StoredAuth, img imageInput) (string, error) {
	name := strings.TrimSpace(img.Name)
	if name == "" {
		name = "image." + img.Format
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="data"; filename="%s"`, escapeFormFilename(name)))
	header.Set("Content-Type", imageContentType(img.Format))
	part, errPart := writer.CreatePart(header)
	if errPart != nil {
		return "", fmt.Errorf("构造图片上传表单失败：%w", errPart)
	}
	if _, errWrite := part.Write(img.Data); errWrite != nil {
		return "", fmt.Errorf("写入图片内容失败：%w", errWrite)
	}
	if errField := writer.WriteField("file_type", img.Format); errField != nil {
		return "", fmt.Errorf("写入图片类型字段失败：%w", errField)
	}
	if errClose := writer.Close(); errClose != nil {
		return "", fmt.Errorf("结束图片上传表单失败：%w", errClose)
	}

	endpoint := imageEndpointURL(sa, imageUploadEndpointOverride, imageUploadPath)
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if errReq != nil {
		return "", fmt.Errorf("构造图片上传请求失败：%w", errReq)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	applyUpstreamHeaders(req)
	if token := csrfTokenOf(sa); token != "" {
		req.Header.Set("x-tt-passport-csrf-token", token)
	}
	resp, errDo := client.Do(req)
	if errDo != nil {
		return "", fmt.Errorf("上传图片失败：%w", errDo)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("上传图片失败：上游返回 HTTP %d：%s", resp.StatusCode, truncateText(string(payload), 200)),
		}
	}
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			URI string `json:"uri"`
		} `json:"data"`
	}
	if errJSON := json.Unmarshal(payload, &parsed); errJSON != nil {
		return "", &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("上传图片失败：响应不是合法 JSON：%s", truncateText(string(payload), 200)),
		}
	}
	if parsed.Code != 0 {
		message := strings.TrimSpace(parsed.Msg)
		if message == "" {
			message = upstreamUnknownReason
		}
		return "", &upstreamError{
			StatusCode: resp.StatusCode,
			Code:       parsed.Code,
			Message:    fmt.Sprintf("上传图片失败：上游错误 %d：%s", parsed.Code, message),
		}
	}
	uri := strings.TrimSpace(parsed.Data.URI)
	if uri == "" {
		return "", &upstreamError{StatusCode: resp.StatusCode, Message: "上传图片失败：上游未返回图片 uri"}
	}
	return uri, nil
}

// fetchImageFileURL 用上传得到的短 uri 换取可访问的 CDN 地址。
// [参数] ctx: 上下文；client: 上游客户端；sa: 执行账号；shortURI: 上传返回的短 uri；format: 图片格式。
// [返回] 附件 uri、CDN 地址与错误。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，上传第二步。
func fetchImageFileURL(ctx context.Context, client *http.Client, sa *StoredAuth, shortURI, format string) (string, string, error) {
	body, errMarshal := json.Marshal(map[string]any{
		"uris":          []string{shortURI},
		"type":          "image",
		"format":        format,
		"expire_second": imageFileURLExpireSeconds,
	})
	if errMarshal != nil {
		return "", "", fmt.Errorf("编码换取图片地址请求失败：%w", errMarshal)
	}
	endpoint := imageEndpointURL(sa, imageFileURLEndpointOverride, imageFileURLPath)
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if errReq != nil {
		return "", "", fmt.Errorf("构造换取图片地址请求失败：%w", errReq)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Accept", "application/json")
	applyUpstreamHeaders(req)
	resp, errDo := client.Do(req)
	if errDo != nil {
		return "", "", fmt.Errorf("换取图片地址失败：%w", errDo)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", "", &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("换取图片地址失败：上游返回 HTTP %d：%s", resp.StatusCode, truncateText(string(payload), 200)),
		}
	}
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			FileURLs []struct {
				URI     string `json:"uri"`
				MainURL string `json:"main_url"`
			} `json:"file_urls"`
		} `json:"data"`
	}
	if errJSON := json.Unmarshal(payload, &parsed); errJSON != nil {
		return "", "", &upstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("换取图片地址失败：响应不是合法 JSON：%s", truncateText(string(payload), 200)),
		}
	}
	if parsed.Code != 0 {
		message := strings.TrimSpace(parsed.Msg)
		if message == "" {
			message = upstreamUnknownReason
		}
		return "", "", &upstreamError{
			StatusCode: resp.StatusCode,
			Code:       parsed.Code,
			Message:    fmt.Sprintf("换取图片地址失败：上游错误 %d：%s", parsed.Code, message),
		}
	}
	if len(parsed.Data.FileURLs) == 0 {
		return "", "", &upstreamError{StatusCode: resp.StatusCode, Message: "换取图片地址失败：上游未返回 file_urls"}
	}
	info := parsed.Data.FileURLs[0]
	uri := strings.TrimSpace(info.URI)
	if uri == "" {
		uri = shortURI
	}
	mainURL := strings.TrimSpace(info.MainURL)
	if mainURL == "" {
		return "", "", &upstreamError{StatusCode: resp.StatusCode, Message: "换取图片地址失败：上游未返回 main_url"}
	}
	return uri, mainURL, nil
}

// buildImageAttachmentBlock 组装一条图片附件块（block_type=10052）。
//
// 字段形状与参考实现一致：attachment_block.attachments[0] 带 type=1、identifier 与
// image{name, uri, image_ori{url, width, height, format, url_formats}}，
// 块顶层额外带 is_finish=true 与 patch_type=2。
// [参数] img: 已上传图片的附件元数据。
// [返回] 请求内容块。
// 最近修改时间：2026-12-21 10:40:00；改动原因：新增，图片附件块构造。
func buildImageAttachmentBlock(img uploadedImage) requestBlock {
	width, height := img.Width, img.Height
	if width <= 0 {
		width = defaultImageDimension
	}
	if height <= 0 {
		height = defaultImageDimension
	}
	name := strings.TrimSpace(img.Name)
	if name == "" {
		name = "image." + img.Format
	}
	return requestBlock{
		BlockType:    blockTypeAttachment,
		BlockID:      randomUUID(),
		ParentID:     "",
		MetaInfo:     []any{},
		AppendFields: []any{},
		ExtraInfo:    map[string]any{},
		IsFinish:     true,
		PatchType:    attachmentPatchType,
		Content: requestBlockBody{
			AttachmentBlock: &attachmentBlockPayload{
				Attachments: []attachmentItem{{
					Type:        attachmentTypeImage,
					Identifier:  randomUUID(),
					ParseState:  0,
					ReviewState: 0,
					Image: attachmentImage{
						Name: name,
						URI:  img.URI,
						ImageOri: attachmentImageOri{
							URL:        img.CDNURL,
							Width:      width,
							Height:     height,
							Format:     img.Format,
							URLFormats: map[string]any{},
						},
					},
				}},
			},
			PCEventBlock: "",
		},
	}
}
