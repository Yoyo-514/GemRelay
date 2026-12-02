package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/transport"
	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/google/uuid"
)

const wcEndpoint = "https://geminiweb-pa.clients6.google.com/v1/processSession"

// WebChannelEligible 目前只接入正常思考档的文本模型。
func WebChannelEligible(mc ModelConfig) bool {
	return mc.Tool == 0 && ModelThinkingValue(mc) == thinkingNormal
}

var wcPageKey = regexp.MustCompile(`"d2zJAe":"(AIza[0-9A-Za-z_-]{35})"`)
var wcKeyCache struct {
	sync.Mutex
	key string
	at  time.Time
}

func webChannelAPIKey(ctx context.Context, proxyURL string) (string, error) {
	wcKeyCache.Lock()
	key, at := wcKeyCache.key, wcKeyCache.at
	wcKeyCache.Unlock()
	if key != "" && time.Since(at) < 6*time.Hour {
		return key, nil
	}
	page, err := wcSend(ctx, http.MethodGet, AccountBase(0)+"/app", "", "", proxyURL)
	if err != nil {
		return "", fmt.Errorf("processSession page key: %w", err)
	}
	defer page.body.Close()
	if page.status != http.StatusOK {
		return "", fmt.Errorf("processSession page key HTTP %d", page.status)
	}
	data, err := io.ReadAll(page.body)
	if err != nil {
		return "", fmt.Errorf("processSession page key: %w", err)
	}
	m := wcPageKey.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("processSession page key is missing")
	}
	key = string(m[1])
	wcKeyCache.Lock()
	wcKeyCache.key, wcKeyCache.at = key, time.Now()
	wcKeyCache.Unlock()
	return key, nil
}

func wcHeaders(apiKey string, mc ModelConfig, cookie, sapisid string, authUser int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "X-Goog-Api-Key:%s\r\nx-goog-ext-525001261-bin:%s\r\nX-WebChannel-Content-Type:application/json+protobuf\r\n",
		apiKey, wcModelHeaderBin(mc.HexID, mc.WireMode(cookie != ""), ModelThinkingValue(mc)))
	if cookie != "" && sapisid != "" {
		fmt.Fprintf(&b, "Authorization:%s\r\nX-Goog-AuthUser:%d\r\n", makeSAPISIDHash(sapisid), authUser)
	}
	return b.String()
}

type wcResponse struct {
	status    int
	setCookie []string
	sessionID string
	body      io.ReadCloser
}

func wcSend(ctx context.Context, method, endpoint, body, cookie, proxyURL string) (*wcResponse, error) {
	headers := map[string]string{
		"Accept": "*/*", "Origin": "https://gemini.google.com", "Referer": "https://gemini.google.com/",
	}
	var reader io.Reader
	if method == http.MethodPost {
		headers["Content-Type"] = "application/x-www-form-urlencoded"
		reader = strings.NewReader(body)
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	if proxyURL != "" {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, wcRedactErr(err)
		}
		transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := transport.ProxyClient(proxyURL).Do(req)
		if err != nil {
			return nil, wcRedactErr(err)
		}
		return &wcResponse{resp.StatusCode, resp.Header.Values("Set-Cookie"), resp.Header.Get("X-HTTP-Session-Id"), resp.Body}, nil
	}
	req, err := fhttp.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, wcRedactErr(err)
	}
	transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := transport.TLSClient().Do(req)
	if err != nil {
		return nil, wcRedactErr(err)
	}
	return &wcResponse{resp.StatusCode, resp.Header.Values("Set-Cookie"), resp.Header.Get("X-HTTP-Session-Id"), resp.Body}, nil
}

func wcRedactErr(err error) error {
	// 握手 URL 的查询参数包含凭证，只保留错误类型、方法与路径。
	var ue *url.Error
	if errors.As(err, &ue) {
		safe := *ue
		safe.URL, _, _ = strings.Cut(ue.URL, "?")
		return &safe
	}
	return err
}

type wcStatusError struct {
	Code int
	Msg  string
}

func (e *wcStatusError) Error() string {
	return fmt.Sprintf("processSession status %d: %s", e.Code, e.Msg)
}

func (e *wcStatusError) httpStatus() int {
	switch e.Code {
	case 16, 401:
		return http.StatusUnauthorized
	case 8, 429:
		return http.StatusTooManyRequests
	case 400:
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

func wcSessionURL(session, rid string, aid int64) string {
	return fmt.Sprintf("%s?VER=8&%s&RID=%s&AID=%d&zx=%s&t=1", wcEndpoint, session, rid, aid, strconv.FormatUint(rand.Uint64(), 36))
}

// DoWebChannelRequest 只变更传输。将下行 JSPB 包装为原来的 wrb.fr 行，交给同一生成解析器。
func DoWebChannelRequest(parent context.Context, inner []any, prompt string, mc ModelConfig, cookie, sapisid, proxyURL string,
	authUser int, onLine func(string) error) (int, []byte, int64, []string, error) {
	rt := config.Runtime()
	ctx, cancel := context.WithTimeout(parent, time.Duration(rt.RequestTimeout)*time.Second)
	defer cancel()
	start := time.Now()
	key, err := webChannelAPIKey(ctx, proxyURL)
	if err != nil {
		return 0, nil, 0, nil, err
	}
	rid := rand.IntN(80000) + 10000
	hsURL := fmt.Sprintf("%s?VER=8&RID=%d&CVER=22&X-HTTP-Session-Id=gsessionid&$httpHeaders=%s&zx=%s&t=1",
		wcEndpoint, rid, url.QueryEscape(wcHeaders(key, mc, cookie, sapisid, authUser)), strconv.FormatUint(rand.Uint64(), 36))
	hs, err := wcSend(ctx, http.MethodPost, hsURL, "count=0", cookie, proxyURL)
	if err != nil {
		return 0, nil, 0, nil, err
	}
	var sid string
	if hs.status == http.StatusOK {
		err = wcReadFrames(io.LimitReader(hs.body, 1<<20), func(item wcItem) bool {
			var parts []any
			if json.Unmarshal(item.Payload, &parts) == nil && len(parts) >= 2 && parts[0] == "c" {
				sid, _ = parts[1].(string)
			}
			return sid == ""
		})
	}
	hs.body.Close()
	if err != nil {
		return 0, nil, 0, hs.setCookie, err
	}
	if hs.status != http.StatusOK {
		return hs.status, []byte("processSession handshake failed"), 0, hs.setCookie, nil
	}
	if sid == "" || hs.sessionID == "" {
		return 0, nil, 0, hs.setCookie, fmt.Errorf("processSession handshake omitted SID or gsessionid")
	}
	session := url.Values{"gsessionid": {hs.sessionID}, "SID": {sid}}.Encode()

	var aid atomic.Int64
	aid.Store(-1)
	var mu sync.Mutex
	setCookie := hs.setCookie
	keep := func(values []string) {
		mu.Lock()
		setCookie = append(setCookie, values...)
		mu.Unlock()
	}
	events := make(chan wcEvent, 16)
	ready, downDone := make(chan struct{}), make(chan struct{})
	var downErr error
	go func() {
		defer close(downDone)
		defer close(events)
		downErr = wcDownlink(ctx, session, cookie, proxyURL, time.Duration(rt.StreamIdleTimeoutSec)*time.Second, &aid, ready, events, keep)
	}()
	var raw strings.Builder
	ttfb := int64(-1)
	finish := func(status int, err error) (int, []byte, int64, []string, error) {
		cancel()
		<-downDone
		if ttfb < 0 {
			ttfb = time.Since(start).Milliseconds()
		}
		return status, []byte(raw.String()), ttfb, setCookie, err
	}
	post := func(offset int, payload []any) error {
		j, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		rid++
		path := wcSessionURL(session, strconv.Itoa(rid), max(0, aid.Load()))
		form := url.Values{"count": {"1"}, "ofs": {strconv.Itoa(offset)}, "req0___data__": {string(j)}}
		resp, err := wcSend(ctx, http.MethodPost, path, form.Encode(), cookie, proxyURL)
		if err != nil {
			return err
		}
		defer resp.body.Close()
		keep(resp.setCookie)
		_, err = io.Copy(io.Discard, io.LimitReader(resp.body, 4096))
		if err != nil {
			return err
		}
		if resp.status != http.StatusOK {
			return fmt.Errorf("processSession upload ofs=%d HTTP %d", offset, resp.status)
		}
		return nil
	}
	select {
	case <-ready:
	case <-downDone:
		return finish(0, downErr)
	case <-ctx.Done():
		return finish(0, ctx.Err())
	}
	seed := append([]any(nil), inner...)
	head := append([]any(nil), inner[0].([]any)...)
	head[0], seed[0] = "", head
	meta := []any{1, mc.HexID, "en", uuid.NewString()}
	ofs0 := []any{[]any{meta, 0, nil, nil, nil, nil, nil, []any{nil, nil, nil, nil, []any{seed, nil, nil, 1}}}}
	if err := post(0, ofs0); err != nil {
		return finish(0, err)
	}
	ack := time.NewTimer(time.Duration(rt.WebChannelAckTimeoutMs) * time.Millisecond)
	defer ack.Stop()
	promptSent, ended := false, false
	for {
		select {
		case <-ctx.Done():
			return finish(0, ctx.Err())
		case <-ack.C:
			return finish(0, fmt.Errorf("processSession seed acknowledgement timed out: %w", context.DeadlineExceeded))
		case event, ok := <-events:
			if !ok {
				<-downDone
				return finish(0, downErr)
			}
			if event.Err != nil {
				raw.WriteString(event.Err.Error())
				return finish(event.Err.httpStatus(), nil)
			}
			if event.Ack && !promptSent {
				ack.Stop()
				gap := time.NewTimer(time.Duration(rt.WebChannelPromptGapMs) * time.Millisecond)
				select {
				case <-gap.C:
				case <-ctx.Done():
					gap.Stop()
					return finish(0, ctx.Err())
				}
				if err := post(1, []any{nil, []any{1, nil, nil, nil, nil, nil, nil, nil, []any{prompt}}}); err != nil {
					return finish(0, err)
				}
				promptSent = true
			}
			if event.Line != "" {
				if ttfb < 0 {
					ttfb = time.Since(start).Milliseconds()
				}
				raw.WriteString(event.Line)
				raw.WriteByte('\n')
				if onLine != nil {
					if err := onLine(event.Line); err != nil {
						return finish(http.StatusOK, err)
					}
				}
			}
			if event.Done && promptSent && !ended {
				if err := post(2, []any{nil, nil, nil, []any{1}}); err != nil {
					return finish(0, err)
				}
				ended = true
			}
			if event.End {
				if !ended {
					return finish(0, fmt.Errorf("processSession ended before generation finished"))
				}
				return finish(http.StatusOK, nil)
			}
		}
	}
}

func wcDownlink(ctx context.Context, session, cookie, proxyURL string, idle time.Duration, aid *atomic.Int64,
	ready chan<- struct{}, events chan<- wcEvent, keep func([]string)) error {
	readySent := false
	emptyReads := 0
	for ctx.Err() == nil {
		before := aid.Load()
		path := wcSessionURL(session, "rpc", max(0, before)) + "&CI=0&TYPE=xmlhttp"
		r, err := wcSend(ctx, http.MethodGet, path, "", cookie, proxyURL)
		if err != nil {
			return err
		}
		keep(r.setCookie)
		if r.status != http.StatusOK {
			r.body.Close()
			return fmt.Errorf("processSession downlink HTTP %d", r.status)
		}
		if !readySent {
			close(ready)
			readySent = true
		}
		closeBody := sync.OnceFunc(func() { _ = r.body.Close() })
		var reader io.Reader = r.body
		if idle > 0 {
			reader = &idleReader{body: r.body, idle: idle, closeBody: closeBody, expired: make(chan struct{})}
		}
		terminal := false
		err = wcReadFrames(reader, func(item wcItem) bool {
			if item.ID <= aid.Load() {
				return true
			}
			aid.Store(item.ID)
			event := wcClassify(item.Payload)
			if event == (wcEvent{}) {
				return true
			}
			select {
			case events <- event:
			case <-ctx.Done():
				return false
			}
			terminal = event.End || event.Err != nil
			return !terminal
		})
		closeBody()
		if terminal || (err != nil && !errors.Is(err, io.ErrUnexpectedEOF)) {
			return err
		}
		if aid.Load() == before {
			emptyReads++
			if emptyReads == 3 {
				return fmt.Errorf("processSession downlink reconnected without progress")
			}
		} else {
			emptyReads = 0
		}
	}
	return ctx.Err()
}
