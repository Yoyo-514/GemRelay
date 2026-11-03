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

// VideoSubmissionError 表示提交结果未知，调用方应保留原任务并停止自动提交。
type VideoSubmissionError struct{ Cause error }

func (e *VideoSubmissionError) Error() string {
	return fmt.Sprintf("video_submission_unknown: %v", e.Cause)
}
func (e *VideoSubmissionError) Unwrap() error { return e.Cause }
