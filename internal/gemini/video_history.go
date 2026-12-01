package gemini

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gemrelay/internal/config"
)

type VideoQuotaError struct {
	ResetAt       int64
	Estimated     bool
	PoolExhausted bool
}

func (e *VideoQuotaError) Error() string {
	message := "video_quota_exhausted: account video generation limit reached"
	if e.PoolExhausted {
		message = "video_quota_exhausted: every enabled account is out of video quota"
	}
	if e.ResetAt > 0 {
		label := "reset at"
		if e.Estimated {
			label = "estimated retry at"
		}
		message += "; " + label + " " + time.Unix(e.ResetAt, 0).UTC().Format(time.RFC3339)
	}
	return message
}

type VideoRefusalError struct{ Reason string }

func (e *VideoRefusalError) Error() string { return "video_refused: " + Truncate(e.Reason, 200) }

// VideoContinuation 是网页视频续写的会话引用与轮次，不含账号或出口凭据。
type VideoContinuation struct {
	CID, RID, RCID string
	Turn           int
}

func (ref VideoContinuation) Apply(payload []any) {
	payload[2] = []any{ref.CID, ref.RID, ref.RCID, nil, nil, nil, nil, nil, nil, ""}
	payload[17] = []any{[]any{ref.Turn}}
}

// VideoTurn 是 hNvQHb 单轮中与视频有关的协议事实。
type VideoTurn struct {
	ConversationID, ResponseID, CandidateID string
	Kind, Text                              string
	At, ResetAt                             int64
	URLs                                    []string
}

func rpcPayloads(raw string) [][]any {
	var out [][]any
	for _, line := range strings.Split(raw, "\n") {
		var rows [][]any
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &rows) != nil {
			continue
		}
		for _, row := range rows {
			if len(row) < 3 || row[0] != "wrb.fr" {
				continue
			}
			text, ok := row[2].(string)
			if !ok {
				continue
			}
			var payload []any
			if json.Unmarshal([]byte(text), &payload) == nil {
				out = append(out, payload)
			}
		}
	}
	return out
}
func valueAt(value any, indices ...int) any {
	for _, i := range indices {
		list, ok := value.([]any)
		if !ok || i >= len(list) {
			return nil
		}
		value = list[i]
	}
	return value
}

var videoTimestamp = regexp.MustCompile(`\[([0-9]{10}),`)

// ParseVideoHistory 保留轮次边界；用户消息中的文字不参与视频拒绝判定。
func ParseVideoHistory(raw string) []VideoTurn {
	return parseVideoHistory(rpcPayloads(raw))
}

func parseVideoHistory(payloads [][]any) []VideoTurn {
	var out []VideoTurn
	for _, payload := range payloads {
		turns, _ := valueAt(payload, 0).([]any)
		for _, turn := range turns {
			cid, _ := valueAt(turn, 0, 0).(string)
			rid, _ := valueAt(turn, 0, 1).(string)
			if cid == "" || rid == "" {
				continue
			}
			entry := VideoTurn{ConversationID: cid, ResponseID: rid, Kind: "other"}
			entry.CandidateID, _ = valueAt(turn, 3, 0, 0, 0).(string)
			entry.Text, _ = valueAt(turn, 3, 0, 0, 1, 0).(string)
			if at, ok := valueAt(turn, 4, 0).(float64); ok {
				entry.At = int64(at)
			}
			candidate, _ := json.Marshal(valueAt(turn, 3))
			frame, _ := json.Marshal([]any{[]any{"wrb.fr", "hNvQHb", string(candidate)}})
			entry.URLs = pickResponseDataURLs(collectDownloadURLs(string(frame)))
			facts := strings.ToLower(string(candidate))
			switch {
			case len(entry.URLs) > 0:
				entry.Kind = "video"
			case strings.Contains(facts, "out of video generation quota") || strings.Contains(facts, "as soon as your limit resets"):
				entry.Kind = "quota_refused"
				for _, match := range videoTimestamp.FindAllStringSubmatch(string(candidate), -1) {
					at, _ := strconv.ParseInt(match[1], 10, 64)
					if at > entry.At+60 && at > entry.ResetAt {
						entry.ResetAt = at
					}
				}
			case strings.Contains(facts, "can't generate that video"):
				entry.Kind = "policy_refused"
			case strings.Contains(facts, "video_generation"):
				entry.Kind = "pending"
			case strings.TrimSpace(entry.Text) != "":
				entry.Kind = "text_refused"
			}
			out = append(out, entry)
		}
	}
	return out
}

type ConversationActivity struct {
	ID, Title string
	UpdatedAt int64
}

// ListConversationActivity 读取网页侧栏，返回最近修改的会话摘要。
func ListConversationActivity(limit int, cookie, sapisid, xsrf, proxyURL string, authUser int) ([]ConversationActivity, error) {
	raw, err := conversationRPC("MaZiqc", []any{limit, nil, []any{0, nil, 1}}, cookie, sapisid, xsrf, proxyURL, authUser)
	if err != nil {
		return nil, err
	}
	var activities []ConversationActivity
	valid := false
	for _, payload := range rpcPayloads(raw) {
		if len(payload) < 3 {
			continue
		}
		list, ok := payload[2].([]any)
		if !ok && payload[2] != nil {
			continue
		}
		valid = true
		for _, row := range list {
			id, _ := valueAt(row, 0).(string)
			title, _ := valueAt(row, 1).(string)
			updated, _ := valueAt(row, 5, 0).(float64)
			if id != "" && updated > 0 {
				activities = append(activities, ConversationActivity{ID: id, Title: title, UpdatedAt: int64(updated)})
			}
		}
	}
	if !valid {
		return nil, fmt.Errorf("MaZiqc returned no conversation list")
	}
	return activities, nil
}

// ReadVideoTurns 读取指定会话的历史，不轮询生成状态或下载视频。
func ReadVideoTurns(cid, cookie, sapisid, xsrf, proxyURL string, authUser int) ([]VideoTurn, error) {
	raw, err := pollHistoryRaw(cid, cookie, sapisid, xsrf, proxyURL, authUser)
	if err != nil {
		return nil, err
	}
	payloads := rpcPayloads(raw)
	if len(payloads) == 0 {
		return nil, fmt.Errorf("hNvQHb returned no conversation history")
	}
	return parseVideoHistory(payloads), nil
}

// FetchVideoArtifacts 仅轮询本次响应轮，返回续写所需的候选标识。
func FetchVideoArtifacts(raw, cid, cookie, sapisid, xsrf, proxyURL string, authUser int) ([]MediaArtifact, VideoTurn, error) {
	rid := ExtractResponseID(raw)
	rt := config.Runtime()
	var current VideoTurn
	if cid == "" || rid == "" {
		return nil, current, &VideoSubmissionError{Cause: fmt.Errorf("incomplete conversation or response reference")}
	}
	for i := 0; i < rt.VideoPollAttempts; i++ {
		body, err := pollHistoryRaw(cid, cookie, sapisid, xsrf, proxyURL, authUser)
		if err != nil {
			return nil, current, fmt.Errorf("video_poll_failed: submitted task history: %w", err)
		}
		for _, turn := range ParseVideoHistory(body) {
			if turn.ConversationID == cid && turn.ResponseID == rid {
				current = turn
				break
			}
		}
		switch current.Kind {
		case "quota_refused":
			return nil, current, &VideoQuotaError{ResetAt: current.ResetAt}
		case "policy_refused", "text_refused":
			return nil, current, &VideoRefusalError{Reason: current.Text}
		case "video":
			var artifacts []MediaArtifact
			for _, u := range current.URLs {
				if !strings.Contains(u, "opi=") {
					u += "&filename=artifact&opi=" + downloadOPI
				}
				mime, data, err := downloadBytes(u, cookie, proxyURL, "video/mp4", authUser)
				if err != nil {
					return nil, current, err
				}
				artifacts = append(artifacts, MediaArtifact{Mime: mime, Data: data})
			}
			video, err := pickVideoArtifact(artifacts)
			if err != nil {
				return nil, current, err
			}
			return []MediaArtifact{video}, current, nil
		}
		if i+1 < rt.VideoPollAttempts {
			time.Sleep(time.Duration(rt.VideoPollIntervalSec) * time.Second)
		}
	}
	return nil, current, fmt.Errorf("video_poll_failed: no artifact after %d history polls", rt.VideoPollAttempts)
}
