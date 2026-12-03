package gemini

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestXSRFRefreshUsesCachedTokenAndCoalesces(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "invalidated"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const cookie = "SAPISID=synthetic-refresh-test"
				key := xsrfKey(cookie, 0)
				old := xsrfEntry{token: "old", fetched: time.Now().Add(-xsrfRefreshAge)}
				xsrfMu.Lock()
				xsrfCache[key] = old
				xsrfMu.Unlock()
				t.Cleanup(func() { InvalidateXSRF(cookie) })

				release := make(chan struct{})
				calls := 0
				fetch := func() (xsrfEntry, error) {
					<-release
					calls++
					if outcome == "failure" {
						return xsrfEntry{}, errors.New("fixture refresh failed")
					}
					return xsrfEntry{token: "new", fetched: time.Now()}, nil
				}
				first, firstErr := getXSRF(key, fetch)
				synctest.Wait()
				second, secondErr := getXSRF(key, fetch)
				if outcome == "invalidated" {
					InvalidateXSRF(cookie)
				}
				close(release)
				synctest.Wait()
				if firstErr != nil || secondErr != nil || first != "old" || second != "old" || calls != 1 {
					t.Fatalf("cached calls = %q, %v and %q, %v; fetches = %d", first, firstErr, second, secondErr, calls)
				}
				xsrfMu.Lock()
				entry, ok := xsrfCache[key]
				xsrfMu.Unlock()
				switch outcome {
				case "success":
					if !ok || entry.token != "new" || entry.refreshing {
						t.Fatalf("refresh did not install new token: %+v", entry)
					}
				case "failure":
					if !ok || entry != old {
						t.Fatalf("failed refresh should preserve old token: %+v", entry)
					}
				case "invalidated":
					if ok {
						t.Fatalf("refresh resurrected invalidated token: %+v", entry)
					}
				}
			})
		})
	}
}

func TestXSRFRejectsUploadOnlyTokens(t *testing.T) {
	key := xsrfKey("SAPISID=upload-only-fixture", 0)
	_, err := getXSRF(key, func() (xsrfEntry, error) {
		return xsrfEntry{pushID: "push-id", fetched: time.Now()}, nil
	})
	if !IsLoginError(err) {
		t.Fatalf("XSRF lookup should reject an upload-only page: %v", err)
	}
	xsrfMu.Lock()
	_, cached := xsrfCache[key]
	xsrfMu.Unlock()
	if cached {
		t.Fatal("upload-only tokens entered the signed-in XSRF cache")
	}
}
