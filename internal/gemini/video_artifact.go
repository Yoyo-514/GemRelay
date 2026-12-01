package gemini

import (
	"encoding/binary"
	"fmt"
)

func isMP4(data []byte) bool { return len(data) >= 12 && string(data[4:8]) == "ftyp" }

// mp4InEnvelope 解析外部 protobuf 的有界字段树，提取完整 MP4 字节。
func mp4InEnvelope(data []byte, depth int) []byte {
	if depth > 6 {
		return nil
	}
	for len(data) > 0 {
		key, n := binary.Uvarint(data)
		if n <= 0 || key>>3 == 0 {
			return nil
		}
		data = data[n:]
		switch key & 7 {
		case 0:
			_, n = binary.Uvarint(data)
			if n <= 0 {
				return nil
			}
			data = data[n:]
		case 1:
			if len(data) < 8 {
				return nil
			}
			data = data[8:]
		case 5:
			if len(data) < 4 {
				return nil
			}
			data = data[4:]
		case 2:
			size, n := binary.Uvarint(data)
			if n <= 0 || size > uint64(len(data)-n) {
				return nil
			}
			payload := data[n : n+int(size)]
			data = data[n+int(size):]
			if isMP4(payload) {
				return payload
			}
			if video := mp4InEnvelope(payload, depth+1); video != nil {
				return video
			}
		default:
			return nil
		}
	}
	return nil
}

func pickVideoArtifact(artifacts []MediaArtifact) (MediaArtifact, error) {
	var best MediaArtifact
	for _, artifact := range artifacts {
		video := artifact.Data
		if !isMP4(video) {
			video = mp4InEnvelope(video, 0)
		}
		if len(video) > len(best.Data) {
			best = MediaArtifact{Mime: "video/mp4", Data: video}
		}
	}
	if len(best.Data) == 0 {
		return best, fmt.Errorf("video_artifact_invalid: download contained no MP4 artifact")
	}
	return best, nil
}

// MP4Duration 从电影头读取秒数；缺失或无效时省略时长。
func MP4Duration(data []byte) float64 {
	box := mp4Box(mp4Box(data, "moov"), "mvhd")
	if len(box) < 20 {
		return 0
	}
	var scale uint32
	var duration uint64
	switch box[0] {
	case 0:
		scale = binary.BigEndian.Uint32(box[12:16])
		duration = uint64(binary.BigEndian.Uint32(box[16:20]))
		if duration == 1<<32-1 {
			return 0
		}
	case 1:
		if len(box) < 32 {
			return 0
		}
		scale = binary.BigEndian.Uint32(box[20:24])
		duration = binary.BigEndian.Uint64(box[24:32])
		if duration == 1<<64-1 {
			return 0
		}
	}
	if scale == 0 {
		return 0
	}
	return float64(duration) / float64(scale)
}

func mp4Box(data []byte, kind string) []byte {
	for len(data) >= 8 {
		size := uint64(binary.BigEndian.Uint32(data[:4]))
		header := 8
		switch size {
		case 0:
			size = uint64(len(data))
		case 1:
			if len(data) < 16 {
				return nil
			}
			header, size = 16, binary.BigEndian.Uint64(data[8:16])
		}
		if size < uint64(header) || size > uint64(len(data)) {
			return nil
		}
		if string(data[4:8]) == kind {
			return data[header:size]
		}
		data = data[size:]
	}
	return nil
}

// VideoSubmissionError 表示提交结果未知，调用方应保留原任务并停止自动提交。
type VideoSubmissionError struct{ Cause error }

func (e *VideoSubmissionError) Error() string {
	return fmt.Sprintf("video_submission_unknown: %v", e.Cause)
}
func (e *VideoSubmissionError) Unwrap() error { return e.Cause }
