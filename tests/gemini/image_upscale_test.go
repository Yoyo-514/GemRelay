package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
	"gemrelay/internal/transport"
)

type imageFixtureTransport func(*http.Request) (*http.Response, error)

func (f imageFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func imageFixtureFrame(payload any) string {
	data, _ := json.Marshal(payload)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(data)}})
	return string(frame) + "\n"
}

func TestOriginalImageUsesGenerationIdentityAndCurrentTurn(t *testing.T) {
	previous := config.Runtime()
	rt := previous
	rt.ImageUpscale, rt.GeminiBLAuto = true, false
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(previous) })
	const proxy = "http://original-image.test:8080"
	client := transport.ProxyClient(proxy)
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	const cookie = "SAPISID=original-fixture; __Host-GAPS=not-for-cdn"
	const image = "\xff\xd8\xff\xe0fixture"
	block := func(n string) []any {
		return []any{
			[]any{nil, nil, nil, []any{nil, nil, nil, "https://lh3.googleusercontent.com/gg-dl/preview", nil, n}},
			[]any{"http://googleusercontent.com/image_generation_content/0_480"}, nil,
			[]any{23, nil, nil}, nil, nil, nil, nil, "im_fixture", nil,
		}
	}
	turn := func(id, rcid, token string) []any {
		return []any{[]any{"c_image", id}, nil, nil, []any{[]any{[]any{rcid, []any{"done"}, block(token)}}}}
	}
	var visited []string
	client.Transport = imageFixtureTransport(func(r *http.Request) (*http.Response, error) {
		var content string
		q := r.URL.Query()
		switch rpc := q.Get("rpcids"); rpc {
		case "hNvQHb", "c8o8Fe":
			visited = append(visited, rpc)
			if r.URL.Path != "/u/2/_/BardChatUi/data/batchexecute" || r.Header.Get("X-Goog-AuthUser") != "2" || r.Header.Get("Cookie") != cookie {
				return nil, fmt.Errorf("wrong RPC identity: %s %v", r.URL, r.Header)
			}
			if err := r.ParseForm(); err != nil || r.Form.Get("at") != "fixture-xsrf" {
				return nil, errors.New("missing RPC XSRF")
			}
			if rpc == "hNvQHb" {
				content = imageFixtureFrame([]any{[]any{turn("r_old", "rc_old", "old-token"), turn("r_image", "rc_image", "new-token")}})
			} else {
				var envelope [][][]json.RawMessage
				var params string
				if json.Unmarshal([]byte(r.Form.Get("f.req")), &envelope) != nil || len(envelope) != 1 || len(envelope[0]) != 1 || len(envelope[0][0]) < 2 ||
					json.Unmarshal(envelope[0][0][1], &params) != nil || !strings.Contains(params, `"r_image","rc_image","c_image"`) ||
					!strings.Contains(params, `"new-token"`) || !strings.Contains(params, `[23,null,null]`) || strings.Contains(params, `"old-token"`) ||
					q.Get("source-path") != "/u/2/app/image" {
					return nil, fmt.Errorf("wrong original image params: %s (%s)", params, r.URL)
				}
				content = imageFixtureFrame([]any{"https://lh3.googleusercontent.com/gg-dl/original=s0?check=keep"})
			}
		case "":
			visited = append(visited, r.URL.Path)
			if q.Get("authuser") != "2" || r.Header.Get("Cookie") != "SAPISID=original-fixture" {
				return nil, errors.New("wrong CDN identity")
			}
			switch r.URL.Path {
			case "/gg-dl/original=d-I":
				if q.Get("alr") != "yes" || q.Get("check") != "keep" {
					return nil, fmt.Errorf("wrong original download query: %s", r.URL)
				}
				content = "https://work.fife.usercontent.google.com/rd-gg-dl/next"
			case "/rd-gg-dl/next", "/gg-dl/preview=s0":
				content = image
			default:
				return nil, fmt.Errorf("unexpected image URL: %s", r.URL)
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(content)), Request: r}, nil
	})
	raw := imageFixtureFrame([]any{nil, []any{"c_image", "r_image"}, nil, nil, []any{[]any{"rc_image", []any{"done"}}}})
	arts, err := gemini.FetchMediaArtifacts(gemini.ToolImage, raw, "c_image", cookie, "signing-cookie", "fixture-xsrf", proxy, "image/png", 2)
	const want = "hNvQHb,c8o8Fe,/gg-dl/original=d-I,/rd-gg-dl/next"
	if err != nil || len(arts) != 1 || arts[0].Mime != "image/jpeg" || string(arts[0].Data) != image || strings.Join(visited, ",") != want {
		t.Fatalf("original artifacts=%v error=%v calls=%v", arts, err, visited)
	}

	visited = nil
	rt.ImageUpscale = false
	config.ApplyRuntime(rt)
	raw = imageFixtureFrame([]any{"https://lh3.googleusercontent.com/gg-dl/preview"})
	arts, err = gemini.FetchMediaArtifacts(gemini.ToolImage, raw, "c_image", cookie, "signing-cookie", "fixture-xsrf", proxy, "image/png", 2)
	if err != nil || len(arts) != 1 || strings.Join(visited, ",") != "/gg-dl/preview=s0" {
		t.Fatalf("default artifacts=%v error=%v calls=%v", arts, err, visited)
	}
}

func TestOriginalImageReturnsRPCErrorWithoutPreview(t *testing.T) {
	previous := config.Runtime()
	rt := previous
	rt.ImageUpscale, rt.GeminiBLAuto = true, false
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(previous) })
	const proxy = "http://original-image-denied.test:8080"
	client := transport.ProxyClient(proxy)
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	var requests int
	client.Transport = imageFixtureTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.Query().Get("rpcids") != "c8o8Fe" {
			return nil, fmt.Errorf("unexpected preview request %s", r.URL)
		}
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("forbidden")), Header: make(http.Header), Request: r}, nil
	})
	block := []any{[]any{nil, nil, nil, []any{nil, nil, nil, "https://lh3.googleusercontent.com/gg-dl/preview", nil, "token"}},
		[]any{"http://googleusercontent.com/image_generation_content/1"}, nil, []any{20}}
	raw := imageFixtureFrame([]any{nil, []any{"c_image", "r_image"}, nil, nil, []any{[]any{"rc_image", nil, block}}})
	arts, err := gemini.FetchMediaArtifacts(gemini.ToolImage, raw, "c_image", "SAPISID=fixture", "fixture", "xsrf", proxy, "image/png", 0)
	if err == nil || !strings.Contains(err.Error(), "c8o8Fe HTTP 403") || len(arts) != 0 || requests != 1 {
		t.Fatalf("original artifacts=%v error=%v calls=%d", arts, err, requests)
	}
}
