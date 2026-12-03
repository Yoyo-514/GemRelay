package gateway

import (
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxAttachmentBytes = 50 * 1024 * 1024
	maxAttachmentFiles = 10
)

// 常见扩展名固定映射，避免 Windows 和 Linux 对同一文件选出不同 MIME。
var attachmentMIMEs = map[string]string{
	".txt": "text/plain", ".md": "text/markdown", ".markdown": "text/markdown",
	".csv": "text/csv", ".tsv": "text/tab-separated-values", ".json": "application/json", ".jsonl": "application/jsonl",
	".py": "text/x-python", ".go": "text/x-go", ".ts": "text/typescript", ".tsx": "text/typescript",
	".js": "text/javascript", ".jsx": "text/javascript", ".yaml": "application/yaml", ".yml": "application/yaml",
	".pdf": "application/pdf", ".zip": "application/zip", ".doc": "application/msword", ".xls": "application/vnd.ms-excel",
	".ppt": "application/vnd.ms-powerpoint", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".wav":  "audio/wav", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".flac": "audio/flac",
	".ogg": "audio/ogg", ".aiff": "audio/aiff",
}

func NormalizeAttachmentMIME(value string) (string, error) {
	mt, _, err := mime.ParseMediaType(value)
	if err != nil || !strings.Contains(mt, "/") || strings.Contains(mt, "*") {
		return "", fmt.Errorf("invalid file MIME type")
	}
	return mt, nil
}

// InlineAttachmentName 为 Gemini inlineData 补文件名；优先选用固定扩展名。
func InlineAttachmentName(mt string) string {
	if mt == "audio/x-wav" {
		mt = "audio/wav"
	}
	var ext string
	for candidate, known := range attachmentMIMEs {
		if known == mt && (ext == "" || len(candidate) < len(ext) || len(candidate) == len(ext) && candidate < ext) {
			ext = candidate
		}
	}
	if ext == "" {
		if extensions, _ := mime.ExtensionsByType(mt); len(extensions) > 0 {
			ext = extensions[0]
		} else {
			ext = ".bin"
		}
	}
	return "attachment" + ext
}

func materializeDocument(part map[string]any, idx, budget int) (pendingUpload, error) {
	file := part
	fail := func(reason string) (pendingUpload, error) {
		return pendingUpload{}, fmt.Errorf("file %d: %s", idx, reason)
	}
	if GetStr(part, "type") == "file" {
		var ok bool
		if file, ok = part["file"].(map[string]any); !ok {
			return fail("expected a file object")
		}
	}
	if GetStr(file, "file_id") != "" || GetStr(file, "file_url") != "" {
		return fail("file_id and file_url are unsupported; supply filename and base64 file_data")
	}
	name := GetStr(file, "filename")
	if strings.TrimSpace(name) == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) || strings.ContainsFunc(name, unicode.IsControl) {
		return fail("invalid filename")
	}
	payload, declared := GetStr(file, "file_data"), GetStr(file, "mime_type")
	var err error
	if declared != "" {
		if declared, err = NormalizeAttachmentMIME(declared); err != nil {
			return fail(err.Error())
		}
	}
	if strings.HasPrefix(payload, "data:") {
		meta, encoded, ok := strings.Cut(payload[len("data:"):], ",")
		fromURL, encodedBase64 := strings.CutSuffix(meta, ";base64")
		if !ok || !encodedBase64 {
			return fail("expected a base64 data URL")
		}
		if fromURL != "" {
			mt, err := NormalizeAttachmentMIME(fromURL)
			if err != nil {
				return fail(err.Error())
			}
			if declared != "" && declared != mt {
				return fail("conflicting MIME types")
			}
			declared = mt
		}
		payload = encoded
	}
	tooLarge := fmt.Sprintf("attachments exceed the %d MiB total limit", maxAttachmentBytes>>20)
	if len(payload) > base64.StdEncoding.EncodedLen(budget) {
		return fail(tooLarge)
	}
	data, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil || len(data) == 0 {
		return fail("expected nonempty base64 file_data")
	}
	if len(data) > budget {
		return fail(tooLarge)
	}
	mt := declared
	if mt == "" || mt == "application/octet-stream" {
		ext := strings.ToLower(filepath.Ext(name))
		mt = attachmentMIMEs[ext]
		if mt == "" {
			mt = mime.TypeByExtension(ext)
			if mt == "" {
				mt = http.DetectContentType(data)
			}
			mt, _, _ = mime.ParseMediaType(mt)
		}
	}
	kind := 3
	switch media, _, _ := strings.Cut(mt, "/"); media {
	case "image":
		kind = 1
	case "video":
		kind = 2
	case "audio":
		kind = 4
	}
	return pendingUpload{Data: data, Name: name, Mime: mt, Kind: kind}, nil
}

func materializeAudio(part map[string]any, idx, budget int) (pendingUpload, error) {
	audio, ok := part["input_audio"].(map[string]any)
	if !ok {
		return pendingUpload{}, fmt.Errorf("audio %d: expected input_audio object", idx)
	}
	format := strings.ToLower(GetStr(audio, "format"))
	mt := attachmentMIMEs["."+format]
	if format != "wav" && format != "mp3" {
		return pendingUpload{}, fmt.Errorf("audio %d: input_audio format must be wav or mp3", idx)
	}
	return materializeDocument(map[string]any{
		"filename": fmt.Sprintf("audio%d.%s", idx, format), "mime_type": mt, "file_data": GetStr(audio, "data"),
	}, idx, budget)
}
