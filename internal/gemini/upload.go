package gemini

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"

	"gemrelay/internal/transport"
)

// 两步 resumable，对齐浏览器抓包。也存在单次 multipart 打 content-push.googleapis.com
// 那条路（同样能传成功），选两步只为跟浏览器一致。
const uploadHost = "https://push.clients6.google.com/upload/"

// UploadBytes 上传字节并按内容检测 MIME。
func UploadBytes(cookie, proxyURL string, data []byte, filename string, authUser int) (string, error) {
	contentType, _, _ := strings.Cut(http.DetectContentType(data), ";")
	return UploadFile(cookie, proxyURL, data, filename, contentType, authUser)
}

// UploadFile 按附件 MIME 原样上传并返回引用路径。引用需要登录态，上传与生成使用同一出口。
func UploadFile(cookie, proxyURL string, data []byte, filename, contentType string, authUser int) (string, error) {
	pushID, pctx, err := getUploadTokens(cookie, proxyURL, authUser)
	if err != nil {
		return "", fmt.Errorf("取上传页面参数失败: %w", err)
	}
	base := map[string]string{
		"Origin":         "https://gemini.google.com",
		"Referer":        "https://gemini.google.com/",
		"X-Tenant-Id":    "bard-storage",
		"Push-ID":        pushID,
		"Accept":         "*/*",
		"Sec-Fetch-Site": "same-site",
		"Sec-Fetch-Mode": "cors",
		"Sec-Fetch-Dest": "empty",
	}
	if pctx != "" {
		base["X-Client-Pctx"] = pctx
	}
	if cookie != "" {
		base["Cookie"] = cookie
	}
	with := func(extra map[string]string) map[string]string {
		h := make(map[string]string, len(base)+len(extra))
		for k, v := range base {
			h[k] = v
		}
		for k, v := range extra {
			h[k] = v
		}
		return h
	}

	// start 拿一次性上传 URL。body 是纯文本 "File name: xxx"——尽管 Content-Type
	// 写的是 urlencoded，别按它去猜 body 形态。
	startHeaders := with(map[string]string{
		"Content-Type":                        "application/x-www-form-urlencoded;charset=UTF-8",
		"X-Goog-Upload-Command":               "start",
		"X-Goog-Upload-Protocol":              "resumable",
		"X-Goog-Upload-Header-Content-Length": strconv.Itoa(len(data)),
		"X-Goog-Upload-Header-Content-Type":   contentType,
	})
	status, respHead, body, err := uploadPost(withAuthUserQuery(uploadHost, authUser), startHeaders,
		[]byte("File name: "+sanitizeUploadName(filename)), proxyURL)
	if err != nil {
		return "", fmt.Errorf("上传 start 失败: %w", err)
	}
	if status != 200 {
		return "", fmt.Errorf("上传 start 返回 HTTP %d: %s", status, Truncate(string(body), 160))
	}
	putURL := respHead["x-goog-upload-url"]
	if putURL == "" {
		return "", fmt.Errorf("上传 start 没返回 x-goog-upload-url")
	}

	// 发字节并 finalize
	upHeaders := with(map[string]string{
		"Content-Type":          contentType,
		"X-Goog-Upload-Command": "upload, finalize",
		"X-Goog-Upload-Offset":  "0",
	})
	status, _, body, err = uploadPost(putURL, upHeaders, data, proxyURL)
	if err != nil {
		return "", fmt.Errorf("上传 finalize 失败: %w", err)
	}
	if status != 200 {
		return "", fmt.Errorf("上传 finalize 返回 HTTP %d: %s", status, Truncate(string(body), 160))
	}
	// 响应体就是引用路径。不以 "/" 开头说明拿到的是错误页，填进 payload 服务端
	// 未必报错，但模型看到的附件是空的。
	ref := strings.TrimSpace(string(body))
	if !strings.HasPrefix(ref, "/") {
		return "", fmt.Errorf("上传返回的不是引用路径: %s", Truncate(ref, 160))
	}
	return ref, nil
}

// sanitizeUploadName 去掉会破坏请求体的字符——文件名原样进 start 的 body。
func sanitizeUploadName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "upload.bin"
	}
	return strings.NewReplacer("\r", "", "\n", "").Replace(name)
}

// uploadPost 走跟主请求相同的出口发 POST，响应头一起带回（start 要取 x-goog-upload-url）。
func uploadPost(url string, headers map[string]string, body []byte, proxyURL string) (
	int, map[string]string, []byte, error) {
	return uploadPostContext(context.Background(), url, headers, body, proxyURL)
}

func uploadPostContext(ctx context.Context, url string, headers map[string]string, body []byte, proxyURL string) (
	int, map[string]string, []byte, error) {
	if proxyURL != "" {
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
		if err != nil {
			return 0, nil, nil, err
		}
		transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := transport.ProxyClient(proxyURL).Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		h := map[string]string{}
		for k := range resp.Header {
			h[strings.ToLower(k)] = resp.Header.Get(k)
		}
		return resp.StatusCode, h, b, err
	}
	req, err := fhttp.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := transport.TLSClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	h := map[string]string{}
	for k := range resp.Header {
		h[strings.ToLower(k)] = resp.Header.Get(k)
	}
	return resp.StatusCode, h, b, err
}
