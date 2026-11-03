package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
	"gemrelay/internal/transport"
)

const signedMediaURL = "https://contribution.usercontent.google.com/download?c=cmVzcG9uc2VfZGF0YQ%3D%3D&signature=a+b%3D%3D&filename=artifact&opi=123"

type accountProtocolUpstream struct {
	version int
}

func (u *accountProtocolUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	index := 0
	if strings.HasPrefix(r.URL.Path, "/u/1/") || r.URL.Query().Get("authuser") == "1" {
		index = 1
	}
	headers := make(http.Header)
	var body string
	switch {
	case strings.HasSuffix(r.URL.Path, "/app"):
		body = fmt.Sprintf(`{"SNlM0e":"index-%d-version-%d","qKIAYe":"push-%d","Ylro7b":"context-%d"}`, index, u.version, index, index)
	case r.Header.Get("X-Goog-Upload-Command") == "start":
		if r.Header.Get("Push-ID") != fmt.Sprintf("push-%d", index) {
			return nil, fmt.Errorf("upload used another account's page parameters")
		}
		headers.Set("X-Goog-Upload-Url", fmt.Sprintf("https://push.clients6.google.com/finalize?authuser=%d", index))
	case r.Header.Get("X-Goog-Upload-Command") == "upload, finalize":
		body = fmt.Sprintf("/contrib_service/ttl_1d/account-%d", index)
	case r.URL.Host == "contribution.usercontent.google.com":
		want := strings.SplitN(signedMediaURL, "?", 2)[1]
		if index > 0 {
			want += "&authuser=1"
		}
		if r.URL.RawQuery != want {
			return nil, fmt.Errorf("download changed signed query: %s", r.URL.RawQuery)
		}
		headers.Set("Content-Type", "audio/mpeg")
		body = fmt.Sprintf("audio-account-%d", index)
	case r.URL.Query().Get("rpcids") == "jSf9Qc":
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		if r.Form.Get("at") != fmt.Sprintf("index-%d-version-%d", index, u.version) {
			return nil, fmt.Errorf("quota used another account's token")
		}
		if r.URL.Query().Get("source-path") != strings.TrimPrefix(gemini.AccountBase(index), "https://gemini.google.com")+"/usage" {
			return nil, fmt.Errorf("quota used another account's source path")
		}
		body = quotaFrame("jSf9Qc", `[[[100,0.25,1,[[1799999999,0]]]]]`)
	case r.URL.Query().Get("rpcids") == "hNvQHb":
		payload, _ := json.Marshal([]string{signedMediaURL})
		body = quotaFrame("hNvQHb", string(payload))
	default:
		return nil, fmt.Errorf("unexpected request: %s", r.URL)
	}
	return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestAccountTokensUploadsQuotaAndDownloads(t *testing.T) {
	old := config.Runtime()
	rt := old
	rt.RequestTimeout, rt.GeminiBLAuto = 5, false
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(old) })
	const proxy = "http://account-protocol.example:8080"
	const cookie = "SAPISID=shared-protocol; SID=x"
	u := &accountProtocolUpstream{version: 1}
	client := transport.ProxyClient(proxy)
	original := client.Transport
	client.Transport = u
	t.Cleanup(func() { client.Transport = original })
	gemini.InvalidateXSRF(cookie)
	for _, index := range []int{0, 1, 0} {
		token, err := gemini.GetXSRF(cookie, proxy, index)
		if err != nil || token != fmt.Sprintf("index-%d-version-1", index) {
			t.Fatalf("index %d token = %q, error=%v", index, token, err)
		}
		ref, err := gemini.UploadBytes(cookie, proxy, []byte("image"), "reference.png", index)
		if err != nil || ref != fmt.Sprintf("/contrib_service/ttl_1d/account-%d", index) {
			t.Fatalf("index %d upload = %q, error=%v", index, ref, err)
		}
		five, _, err := gemini.FetchQuota(cookie, proxy, index)
		if err != nil || five == nil || five.RemainPct != 75 {
			t.Fatalf("index %d quota = %+v, error=%v", index, five, err)
		}
		arts, err := gemini.FetchMediaArtifacts(gemini.ToolMusic, "", "c_test", cookie, "shared-protocol", token, proxy, "audio/mpeg", index)
		if err != nil || len(arts) != 1 || string(arts[0].Data) != fmt.Sprintf("audio-account-%d", index) {
			t.Fatalf("index %d download = %+v, error=%v", index, arts, err)
		}
	}
	u.version = 2
	gemini.InvalidateXSRF(cookie)
	for _, index := range []int{0, 1} {
		token, err := gemini.GetXSRF(cookie, proxy, index)
		if err != nil || token != fmt.Sprintf("index-%d-version-2", index) {
			t.Fatalf("index %d retained expired page token: %q, error=%v", index, token, err)
		}
	}
}
