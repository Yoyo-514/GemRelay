package tests

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/transport"
)

const videoURL = "https://contribution.usercontent.google.com/download?c=cmVzcG9uc2VfZGF0YQ&kind=video"

func videoAck() string {
	inner := make([]any, 2)
	inner[1] = []any{"c_test123", "r_test123"}
	payload, _ := json.Marshal(inner)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
	return string(frame)
}
func videoHistory(reply string, urls ...string) string {
	candidate := []any{"rc_test123", []any{reply}, nil, urls}
	turn := []any{[]any{"c_test123", "r_test123"}, nil, nil, []any{[]any{candidate}}, []any{1700000000}}
	payload, _ := json.Marshal([]any{[]any{turn}})
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", "hNvQHb", string(payload)}})
	return string(frame)
}
func sampleMP4() []byte {
	data := make([]byte, 28)
	binary.BigEndian.PutUint32(data, 20)
	copy(data[4:], "ftypisom")
	copy(data[20:], []byte{0, 0, 0, 8, 'm', 'd', 'a', 't'})
	return data
}

type videoUpstream struct {
	base               *indexedUpstream
	raw, history       string
	histories          []string
	files              map[string][]byte
	submitError        error
	partial            bool
	submissions, polls int
}

func (u *videoUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var data []byte
	switch {
	case strings.Contains(r.URL.Path, "StreamGenerate"):
		u.submissions++
		if u.submitError != nil {
			return nil, u.submitError
		}
		data = []byte(u.raw)
	case r.URL.Query().Get("rpcids") == "hNvQHb":
		u.polls++
		data = []byte(u.history)
		if len(u.histories) > 0 {
			data = []byte(u.histories[min(u.polls-1, len(u.histories)-1)])
		}
	case r.URL.Host == "contribution.usercontent.google.com":
		data = u.files[r.URL.Query().Get("kind")]
		if data == nil {
			return nil, fmt.Errorf("unexpected download %s", r.URL)
		}
	default:
		return u.base.RoundTrip(r)
	}
	var reader io.Reader = bytes.NewReader(data)
	if u.partial && strings.Contains(r.URL.Path, "StreamGenerate") {
		reader = &partialVideoReader{strings.NewReader(string(data))}
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/octet-stream"}}, Body: io.NopCloser(reader), Request: r}, nil
}
func withVideoUpstream(t *testing.T) *videoUpstream {
	t.Helper()
	proxy, base := withIndexedUpstream(t)
	strictAccount(t, proxy, "video")
	rt := config.Runtime()
	rt.RetryAttempts = 3
	rt.RetryDelaySec = 0
	rt.VideoPollAttempts, rt.VideoPollIntervalSec = 2, 0
	config.ApplyRuntime(rt)
	u := &videoUpstream{base: base, raw: videoAck(), history: videoHistory("", videoURL), files: map[string][]byte{"video": sampleMP4()}}
	transport.ProxyClient("http://" + strings.ToLower(t.Name()) + ".example:8080").Transport = u
	return u
}
func TestVideoAcknowledgementSubmitsOnce(t *testing.T) {
	u := withVideoUpstream(t)
	_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err != nil || len(res.Artifacts) != 1 || !bytes.Equal(res.Artifacts[0].Data, sampleMP4()) {
		t.Fatalf("acknowledged generation: %+v %v", res, err)
	}
	if u.submissions != 1 || u.polls != 1 {
		t.Fatalf("submission/polls=%d/%d", u.submissions, u.polls)
	}
}
func TestVideoUnknownSubmissionIsNotRepeated(t *testing.T) {
	u := withVideoUpstream(t)
	u.submitError = io.ErrUnexpectedEOF
	_, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err == nil || u.submissions != 1 {
		t.Fatalf("unknown submission retried %d times: %v", u.submissions, err)
	}
}
func TestVideoSelectsActualMP4(t *testing.T) {
	u := withVideoUpstream(t)
	u.raw = modelFrame("accepted", "", "3.6 Flash")
	u.history = videoHistory("video_generation", videoURL, videoURL+"-envelope")
	u.files["video-envelope"] = bytes.Repeat([]byte{1}, 1024)
	_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err != nil || len(res.Artifacts) != 1 || !bytes.Equal(res.Artifacts[0].Data, sampleMP4()) || res.Artifacts[0].Mime != "video/mp4" {
		t.Fatalf("selected unplayable artifact: error=%v artifacts=%d", err, len(res.Artifacts))
	}
}

func TestVideoRefusalStopsPolling(t *testing.T) {
	for _, reply := range []string{"video_generation: out of video generation quota", "I can't generate that video", "I'm having a hard time fulfilling your request"} {
		t.Run(reply, func(t *testing.T) {
			u := withVideoUpstream(t)
			u.histories = []string{videoHistory(reply), videoHistory("video_generation", videoURL)}
			_, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
			if strings.Contains(reply, "quota") {
				var quota *gemini.VideoQuotaError
				if !errors.As(err, &quota) {
					t.Fatalf("quota rejection lost error type: %v", err)
				}
			}
			if err == nil || u.polls != 1 || u.submissions != 1 {
				t.Fatalf("refusal kept polling: err=%v submissions=%d polls=%d", err, u.submissions, u.polls)
			}
		})
	}
}

func TestVideoExtractsMP4FromEnvelope(t *testing.T) {
	u := withVideoUpstream(t)
	mp4 := sampleMP4()
	inner := append([]byte{0x12, byte(len(mp4))}, mp4...)
	u.files["video"] = append([]byte{0x0a, byte(len(inner))}, inner...)
	_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err != nil || len(res.Artifacts) != 1 || !bytes.Equal(res.Artifacts[0].Data, mp4) {
		t.Fatalf("envelope extraction: %v", err)
	}
}

func TestVideoScopesHistoryToCurrentTurn(t *testing.T) {
	u := withVideoUpstream(t)
	var rows [][]any
	json.Unmarshal([]byte(videoHistory("video_generation", videoURL)), &rows)
	var payload []any
	json.Unmarshal([]byte(rows[0][2].(string)), &payload)
	turns := payload[0].([]any)
	old := turns[0].([]any)
	old[0] = []any{"c_test123", "r_previous"}
	var refusal [][]any
	json.Unmarshal([]byte(videoHistory("I can't generate that video")), &refusal)
	var current []any
	json.Unmarshal([]byte(refusal[0][2].(string)), &current)
	turns = append(turns, current[0].([]any)...)
	body, _ := json.Marshal([]any{turns})
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", "hNvQHb", string(body)}})
	u.history = string(frame)
	_, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	var refusalErr *gemini.VideoRefusalError
	if !errors.As(err, &refusalErr) || u.polls != 1 {
		t.Fatalf("old turn supplied current artifact: %v polls=%d", err, u.polls)
	}
}

func TestVideoRejectsInvalidArtifactWithoutResubmission(t *testing.T) {
	u := withVideoUpstream(t)
	u.files["video"] = []byte("invalid envelope")
	_, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err == nil || u.submissions != 1 || u.polls != 1 {
		t.Fatalf("invalid artifact: %v submit=%d poll=%d", err, u.submissions, u.polls)
	}
}

type partialVideoReader struct{ *strings.Reader }

func (r *partialVideoReader) Read(p []byte) (int, error) {
	if r.Len() > 0 {
		return r.Reader.Read(p)
	}
	return 0, io.ErrUnexpectedEOF
}

func TestVideoAcceptedBeforeReadFailureStillPollsOriginal(t *testing.T) {
	u := withVideoUpstream(t)
	u.partial = true
	_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-video"], nil, nil, nil, nil)
	if err != nil || len(res.Artifacts) != 1 || u.submissions != 1 || u.polls != 1 {
		t.Fatalf("accepted partial response: %v submit=%d poll=%d", err, u.submissions, u.polls)
	}
}
