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
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
)

const videoURL = "https://contribution.usercontent.google.com/download?c=cmVzcG9uc2VfZGF0YQ&kind=video"

func videoAck() string { return videoAckFor("c_test123", "r_test123") }

func videoAckFor(cid, rid string) string {
	inner := make([]any, 2)
	inner[1] = []any{cid, rid}
	payload, _ := json.Marshal(inner)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
	return string(frame)
}
func videoHistory(reply string, urls ...string) string {
	return videoHistoryFor("c_test123", "r_test123", "rc_test123", reply, urls...)
}

func videoHistoryFor(cid, rid, rcid, reply string, urls ...string) string {
	return videoHistoryWithCandidate(cid, rid, rcid, reply, urls)
}

func videoHistoryWithCandidate(cid, rid, rcid, reply string, extra any) string {
	candidate := []any{rcid, []any{reply}, nil, extra}
	turn := []any{[]any{cid, rid}, nil, nil, []any{[]any{candidate}}, []any{1700000000}}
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
	base                                               *indexedUpstream
	raw, history                                       string
	histories                                          []string
	files                                              map[string][]byte
	submitError                                        error
	partial                                            bool
	submissions, polls                                 int
	accountID                                          int64
	inner                                              []any
	submitAuth, uploadAuth, submitCookie, uploadCookie string
	uploads                                            int
	uploadFailure                                      error
	deletes                                            chan string
}

func (u *videoUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var data []byte
	headers := http.Header{"Content-Type": []string{"application/octet-stream"}}
	switch {
	case strings.HasSuffix(r.URL.Path, "/app"):
		data = []byte(fmt.Sprintf(`{"SNlM0e":"account-%d-token:1234567890","qKIAYe":"video-push","Ylro7b":"video-context"}`, u.base.index))
	case r.Header.Get("X-Goog-Upload-Command") == "start":
		u.uploads++
		u.uploadAuth = r.URL.Query().Get("authuser")
		u.uploadCookie = r.Header.Get("Cookie")
		if u.uploadFailure != nil {
			return nil, u.uploadFailure
		}
		headers.Set("X-Goog-Upload-Url", "https://push.clients6.google.com/finalize")
	case r.Header.Get("X-Goog-Upload-Command") == "upload, finalize":
		data = []byte("/contrib_service/ttl_1d/video-reference")
	case strings.Contains(r.URL.Path, "StreamGenerate"):
		u.submissions++
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		var outer []any
		if err := json.Unmarshal([]byte(r.Form.Get("f.req")), &outer); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(outer[1].(string)), &u.inner); err != nil {
			return nil, err
		}
		u.submitAuth, u.submitCookie = r.Header.Get("X-Goog-AuthUser"), r.Header.Get("Cookie")
		if u.submitError != nil {
			return nil, u.submitError
		}
		data = []byte(u.raw)
	case r.URL.Query().Get("rpcids") == "GzXR5e":
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		u.deletes <- r.Form.Get("f.req")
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
	return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(reader), Request: r}, nil
}
func withVideoUpstream(t *testing.T) *videoUpstream {
	t.Helper()
	proxy, base := withIndexedUpstream(t)
	accountID := strictAccount(t, proxy, "video")
	rt := config.Runtime()
	rt.RetryAttempts = 3
	rt.RetryDelaySec = 0
	rt.VideoPollAttempts, rt.VideoPollIntervalSec = 2, 0
	config.ApplyRuntime(rt)
	u := &videoUpstream{base: base, accountID: accountID, raw: videoAck(), history: videoHistory("", videoURL), files: map[string][]byte{"video": sampleMP4()}, deletes: make(chan string, 2)}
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

func waitVideoJob(t *testing.T, id string) *gateway.VideoJob {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job := gateway.VideoJobByID(id)
		if job == nil {
			t.Fatal("created video job missing")
		}
		if job.Status == "failed" || job.Status == "completed" {
			return job
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("fixture video job did not finish")
	return nil
}

func TestVideoReferenceAndOrientationReachBoundAccount(t *testing.T) {
	for _, tc := range []struct {
		size   string
		aspect float64
	}{{"1280x720", 16}, {"720x1280", 17}} {
		t.Run(tc.size, func(t *testing.T) {
			u := withVideoUpstream(t)
			index := 1
			if err := pool.AccountUpdate(u.accountID, pool.AccountPatch{AuthUser: &index}); err != nil {
				t.Fatal(err)
			}
			u.base.index = 1
			images, err := gateway.PrepareVideoReference("data:image/png;base64,aW1hZ2U=", nil, "")
			if err != nil {
				t.Fatal(err)
			}
			job := gateway.StartVideoWithInput("reference", "gemini-video", tc.size, images)
			complete := waitVideoJob(t, job.ID)
			if complete.Status != "completed" {
				t.Fatalf("video job: %s", complete.Error)
			}
			if u.uploads != 1 || u.submissions != 1 || u.uploadAuth != "1" || u.submitAuth != "1" || cookies.CookieIdentity(u.uploadCookie) != cookies.CookieIdentity(u.submitCookie) {
				t.Fatalf("reference identity: uploads=%d submits=%d auth=%q/%q", u.uploads, u.submissions, u.uploadAuth, u.submitAuth)
			}
			shape := u.inner[55].([]any)[0].([]any)[0]
			if shape != tc.aspect {
				t.Fatalf("orientation=%v want=%v", shape, tc.aspect)
			}
			refs := u.inner[0].([]any)[3].([]any)
			file := refs[0].([]any)[0].([]any)
			if len(refs) != 1 || file[0] != "/contrib_service/ttl_1d/video-reference" || file[1] != float64(1) || file[3] != "image/png" {
				t.Fatalf("reference payload: %+v", refs)
			}
		})
	}
}

func TestVideoUploadFailureStopsBeforeGeneration(t *testing.T) {
	u := withVideoUpstream(t)
	u.uploadFailure = io.ErrUnexpectedEOF
	images, err := gateway.PrepareVideoReference("data:image/png;base64,aW1hZ2U=", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	job := gateway.StartVideoWithInput("reference", "gemini-video", "1280x720", images)
	complete := waitVideoJob(t, job.ID)
	if complete.Status != "failed" || u.uploads != 1 || u.submissions != 0 {
		t.Fatalf("upload failure: status=%s uploads=%d submissions=%d", complete.Status, u.uploads, u.submissions)
	}
}
