package tests

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
)

type rotationUpstream struct {
	rotateStatus, pageStatus int
	rotateBody, pageBody     string
	rotateCalls, pageCalls   int
}

func (u *rotationUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var status int
	var body string
	if r.URL.Host == "accounts.google.com" {
		if r.Method == http.MethodGet {
			status, body = http.StatusOK, `init('12345', 658.0, 0.0, 0.0, 600.0)`
		} else {
			u.rotateCalls++
			status, body = u.rotateStatus, u.rotateBody
		}
	} else {
		u.pageCalls++
		status, body = u.pageStatus, u.pageBody
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func rotationFixture(t *testing.T) (int64, *rotationUpstream) {
	t.Helper()
	proxyID, _ := withIndexedUpstream(t)
	proxyURL := "http://" + strings.ToLower(t.Name()) + ".example:8080"
	u := new(rotationUpstream)
	transport.ProxyClient(proxyURL).Transport = u
	// 上游复核必须复用已占用的唯一出口名额。
	rt := config.Runtime()
	rt.PerIPConcurrent = 1
	config.ApplyRuntime(rt)
	return proxyID, u
}

func TestRotateAccountSIDCCBacksOffPerAccount(t *testing.T) {
	proxyID, upstream := rotationFixture(t)
	upstream.rotateStatus, upstream.rotateBody = 429, ")]}'\n\n[[\"identity.hfcr\",120],[\"di\",12]]"
	first := strictAccount(t, proxyID, "rotation-backoff-first")
	second := strictAccount(t, proxyID, "rotation-backoff-second")
	_, _, err := gateway.RotateAccount(*pool.AccountByID(first))
	var status *gemini.RotationStatusError
	if !errors.As(err, &status) || status.Status != 429 || status.RetryAfter != 120*time.Second {
		t.Fatalf("expected 120s backoff from SIDCC response, got %v", err)
	}
	_, _, err = gateway.RotateAccount(*pool.AccountByID(first))
	if err == nil || upstream.rotateCalls != 1 {
		t.Fatalf("second attempt should skip SIDCC, calls=%d err=%v", upstream.rotateCalls, err)
	}
	upstream.rotateBody = `[["identity.hfcr",5]]`
	_, _, err = gateway.RotateAccount(*pool.AccountByID(second))
	if !errors.As(err, &status) || status.RetryAfter != gemini.DefaultRotateInterval || upstream.rotateCalls != 2 {
		t.Fatalf("second account should attempt SIDCC with default interval, calls=%d err=%v", upstream.rotateCalls, err)
	}
	if upstream.pageCalls != 0 || pool.AccountByID(first).FailCount != 0 || pool.AccountByID(second).FailCount != 0 {
		t.Fatal("SIDCC throttling should leave account health unchanged")
	}
}

func TestRotateAccountRechecksLoginAfterAuthFailure(t *testing.T) {
	proxyID, upstream := rotationFixture(t)
	id := strictAccount(t, proxyID, "rotation-auth")
	pool.MarkCookieByStatus(id, 401, "previous failure")
	for _, step := range []struct {
		name       string
		rotateCode int
		pageCode   int
		pageBody   string
		pageCalls  int
		failures   int64
	}{
		{"active login clears prior failure", 403, 200, `{"SNlM0e":"still-signed-in:123"}`, 1, 0},
		{"ambiguous probe preserves health", 401, 429, "limited", 2, 0},
		{"expired login increments failure", 401, 200, "signed out", 3, 1},
		{"other errors skip the probe", 500, 200, "signed out", 3, 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			upstream.rotateStatus, upstream.pageStatus, upstream.pageBody = step.rotateCode, step.pageCode, step.pageBody
			_, _, err := gateway.RotateAccount(*pool.AccountByID(id))
			var status *gemini.RotationStatusError
			if !errors.As(err, &status) || status.Status != step.rotateCode {
				t.Fatalf("unexpected rotate error: %v", err)
			}
			if actual := pool.AccountByID(id).FailCount; upstream.pageCalls != step.pageCalls || actual != step.failures {
				t.Fatalf("probe calls=%d, fail_count=%d", upstream.pageCalls, actual)
			}
		})
	}
}
