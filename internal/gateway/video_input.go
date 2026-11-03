package gateway

import (
	"fmt"
	"strings"
)

// PrepareVideoReference 使用现有图片契约解析 JSON 来源或 multipart 字节。
func PrepareVideoReference(source any, data []byte, mime string) ([]pendingUpload, error) {
	var image pendingUpload
	var err error
	if data != nil {
		image, err = newMediaUpload(data, mime, 1)
	} else {
		if source == nil {
			return nil, nil
		}
		src := ""
		switch value := source.(type) {
		case string:
			src = strings.TrimSpace(value)
		case map[string]any:
			for _, key := range []string{"image_url", "url", "data"} {
				if s, ok := value[key].(string); ok && strings.TrimSpace(s) != "" {
					src = strings.TrimSpace(s)
					break
				}
				if object, ok := value[key].(map[string]any); ok {
					if s, ok := object["url"].(string); ok && strings.TrimSpace(s) != "" {
						src = strings.TrimSpace(s)
						break
					}
				}
			}
		}
		if src == "" {
			return nil, fmt.Errorf("input_reference must contain an image data URL or http(s) URL")
		}
		image, err = materializeImage(src, "", 1)
	}
	if err != nil {
		return nil, err
	}
	if image.Kind != 1 || !strings.HasPrefix(strings.ToLower(image.Mime), "image/") {
		return nil, fmt.Errorf("input_reference must be an image")
	}
	return []pendingUpload{image}, nil
}
