package gemini

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const imagePlaceholderPrefix = "http://googleusercontent.com/image_generation_content/"

// imageBlocks 保留首次出现顺序，使用最后一帧中同一占位链接的元数据。
func imageBlocks(payloads [][]any) [][]any {
	var blocks [][]any
	positions := map[string]int{}
	var visit func(any)
	visit = func(v any) {
		arr, ok := v.([]any)
		if !ok {
			return
		}
		uri, _ := valueAt(arr, 1, 0).(string)
		token, _ := valueAt(arr, 0, 3, 5).(string)
		if _, ok := valueAt(arr, 3).([]any); ok && token != "" && strings.HasPrefix(uri, imagePlaceholderPrefix) {
			if i, seen := positions[uri]; seen {
				blocks[i] = arr
			} else {
				positions[uri] = len(blocks)
				blocks = append(blocks, arr)
			}
			return
		}
		for _, child := range arr {
			visit(child)
		}
	}
	for _, payload := range payloads {
		visit(payload)
	}
	return blocks
}

func imageUpscaleArgs(block []any, rid, rcid, cid string) []any {
	image := append([]any(nil), block[:min(len(block), 9)]...)
	image[0] = []any{nil, nil, nil, []any{nil, nil, nil, nil, nil, valueAt(block, 0, 3, 5)}}
	image[1] = []any{valueAt(block, 1, 0), 0}
	return []any{image, []any{rid, rcid, cid}, 1, 0, 1}
}

func fetchUpscaledImages(raw, cid, cookie, sapisid, xsrf, proxyURL string, authUser int) ([]MediaArtifact, error) {
	rid := ExtractResponseID(raw)
	if cid == "" || rid == "" || xsrf == "" {
		return nil, fmt.Errorf("image_upscale: missing conversation ID, response ID or XSRF token")
	}
	payloads := rpcPayloads(raw)
	blocks := imageBlocks(payloads)
	var rcid string
	for _, payload := range payloads {
		if id, _ := valueAt(payload, 4, 0, 0).(string); strings.HasPrefix(id, "rc_") {
			rcid = id
		}
	}
	if len(blocks) == 0 || rcid == "" {
		history, err := pollHistoryRaw(cid, cookie, sapisid, xsrf, proxyURL, authUser)
		if err != nil {
			return nil, fmt.Errorf("image_upscale: read image turn: %w", err)
		}
		for _, payload := range rpcPayloads(history) {
			turns, _ := valueAt(payload, 0).([]any)
			for _, turn := range turns {
				if valueAt(turn, 0, 0) != cid || valueAt(turn, 0, 1) != rid {
					continue
				}
				candidates, _ := valueAt(turn, 3).([]any)
				if id, _ := valueAt(candidates, 0, 0, 0).(string); strings.HasPrefix(id, "rc_") {
					rcid = id
				}
				if found := imageBlocks([][]any{candidates}); len(found) > 0 {
					blocks = found
				}
			}
		}
	}
	if len(blocks) == 0 || rcid == "" {
		return nil, fmt.Errorf("image_upscale: no image metadata for the current response")
	}
	var arts []MediaArtifact
	for _, block := range blocks {
		link, err := requestUpscaledImage(imageUpscaleArgs(block, rid, rcid, cid), cid, cookie, sapisid, xsrf, proxyURL, authUser)
		if err != nil {
			return nil, fmt.Errorf("image_upscale: %w", err)
		}
		artifact, err := downloadUpscaledImage(link, cookie, proxyURL, authUser)
		if err != nil {
			return nil, fmt.Errorf("image_upscale: %w", err)
		}
		if !artifactSeen(arts, artifact.Data) {
			arts = append(arts, artifact)
		}
	}
	return arts, nil
}

func requestUpscaledImage(args []any, cid, cookie, sapisid, xsrf, proxyURL string, authUser int) (string, error) {
	const rpc = "c8o8Fe"
	inner, _ := json.Marshal(args)
	outer, _ := json.Marshal([]any{[]any{[]any{rpc, string(inner), nil, "generic"}}})
	form := url.Values{"f.req": {string(outer)}, "at": {xsrf}}
	source := "/app/" + strings.TrimPrefix(cid, "c_")
	if authUser > 0 {
		source = fmt.Sprintf("/u/%d%s", authUser, source)
	}
	endpoint := fmt.Sprintf("%s/_/BardChatUi/data/batchexecute?rpcids=%s&source-path=%s&bl=%s&hl=en&_reqid=%d&rt=c",
		AccountBase(authUser), rpc, url.QueryEscape(source), CurrentBL(proxyURL), time.Now().UnixNano()%1000000)
	headers := BuildGeminiHeaders(cookie, sapisid, "")
	SetAuthUserHeaders(headers, authUser)
	delete(headers, "x-goog-ext-525001261-jspb")
	status, _, body, err := uploadPost(endpoint, headers, []byte(form.Encode()), proxyURL)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("%s HTTP %d", rpc, status)
	}
	links := walkFramesForURLs(string(body), func(s string) bool {
		u, err := url.Parse(s)
		return err == nil && u.Scheme == "https" && u.Host == "lh3.googleusercontent.com" &&
			(strings.HasPrefix(u.Path, "/gg-dl/") || strings.HasPrefix(u.Path, "/gg/"))
	})
	if len(links) == 0 {
		return "", fmt.Errorf("%s returned no image download URL", rpc)
	}
	u, _ := url.Parse(links[0])
	nameStart := strings.LastIndexByte(u.Path, '/') + 1
	base, _, _ := strings.Cut(u.Path[nameStart:], "=")
	u.Path = u.Path[:nameStart] + base + "=d-I"
	u.RawPath = ""
	q := u.Query()
	q.Set("alr", "yes")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func downloadUpscaledImage(link, cookie, proxyURL string, authUser int) (MediaArtifact, error) {
	// 限定 Cookie 只传给图片 CDN；普通 302 和 alr 返回的文本地址共用 5 跳预算。
	for range 5 {
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || !(u.Host == "lh3.googleusercontent.com" || strings.HasSuffix(u.Host, ".fife.usercontent.google.com")) {
			return MediaArtifact{}, fmt.Errorf("unexpected image download destination")
		}
		status, headers, data, err := mediaGetOnce(withAuthUserQuery(link, authUser), downloadHeaders(cookie), proxyURL)
		if err != nil {
			return MediaArtifact{}, err
		}
		if status >= 300 && status < 400 && headers["location"] != "" {
			link, err = resolveRef(link, headers["location"])
			if err != nil {
				return MediaArtifact{}, err
			}
			continue
		}
		if status != http.StatusOK {
			return MediaArtifact{}, fmt.Errorf("original image download HTTP %d", status)
		}
		mime := http.DetectContentType(data)
		if strings.HasPrefix(mime, "image/") {
			return MediaArtifact{Mime: mime, Data: data}, nil
		}
		if len(data) < 4096 {
			next := strings.TrimSpace(string(data))
			if strings.HasPrefix(next, "https://") && !strings.ContainsAny(next, " \r\n\t<") {
				link = next
				continue
			}
		}
		return MediaArtifact{}, fmt.Errorf("original image download returned %s, not image bytes", mime)
	}
	return MediaArtifact{}, fmt.Errorf("original image download exceeded its redirect limit")
}
