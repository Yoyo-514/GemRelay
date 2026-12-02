package gemini

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestParseAccountTier(t *testing.T) {
	for _, tc := range []struct {
		rpc, payload string
		want         int
	}{
		{"jSf9Qc", `[6,[[100,0,1,[[2000000000,0]]]],false]`, 6},
		{"jSf9Qc", `[1,[],false]`, 1},
		{"jSf9Qc", `[[6,1,2000000000]]`, 0},
		{"jSf9Qc", `[2.5,[],false]`, 0},
		{"jSf9Qc", `["6",[],false]`, 0},
		{"other", `[6,[],false]`, 0},
	} {
		frame, err := json.Marshal([]any{[]any{"wrb.fr", tc.rpc, tc.payload}})
		if err != nil {
			t.Fatal(err)
		}
		if got := parseAccountTier(string(frame)); got != tc.want {
			t.Errorf("%s %s: got tier %d, want %d", tc.rpc, tc.payload, got, tc.want)
		}
	}
}

func TestPaidAccountSlotKeepsAnonymousAndExplicitMedia(t *testing.T) {
	const cookie = "SAPISID=paid-slot-fixture"
	keys := []string{xsrfKey(cookie, 1), xsrfKey("", 0)}
	accountTierMu.Lock()
	for _, key := range keys {
		accountTierCache[key] = accountTierEntry{tier: 6, expires: time.Now().Add(time.Minute)}
	}
	accountTierMu.Unlock()
	t.Cleanup(func() {
		accountTierMu.Lock()
		for _, key := range keys {
			delete(accountTierCache, key)
		}
		accountTierMu.Unlock()
	})
	ctx := context.Background()
	mc := Models["gemini-3.6-flash"]
	anon := NewModelPayloadForSession(mc, false)
	ApplyPaidAccountSlot(ctx, anon, mc, "", "fixture-xsrf", "", 0)
	if anon[49] != nil || anon[79] != 6 {
		t.Fatalf("anonymous wire mode/slot=%v/%v", anon[79], anon[49])
	}
	media := Models["gemini-image"]
	inner := NewModelPayloadForSession(media, true)
	ApplyPaidAccountSlot(ctx, inner, media, cookie, "fixture-xsrf", "", 1)
	if inner[49] != ToolImage {
		t.Fatalf("image tool slot=%v", inner[49])
	}
}
