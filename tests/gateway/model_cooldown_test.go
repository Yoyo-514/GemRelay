package tests

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
)

func strictAccount(t *testing.T, proxyID int64, name string) int64 {
	t.Helper()
	cookie := "SAPISID=" + t.Name() + name + "; SID=x"
	gemini.InvalidateXSRF(cookie)
	t.Cleanup(func() { gemini.InvalidateXSRF(cookie) })
	id, err := pool.AccountAdd(name, cookie, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	return id
}

func TestAccountReplacementPreservesBindingAndCooldown(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, quotaAware := range []bool{false, true} {
			for _, loginFailure := range []bool{false, true} {
				t.Run(fmt.Sprintf("native=%v/quota=%v/login=%v", native, quotaAware, loginFailure), func(t *testing.T) {
					proxyID, bad := withIndexedUpstream(t)
					rt := config.Runtime()
					rt.StrictModel = true
					rt.StrictModelCooldownMin = 300
					rt.QuotaAwarePick = quotaAware
					rt.PerIPConcurrent = 1
					config.ApplyRuntime(rt)
					url := "http://replacement.example:8080"
					nextProxy, err := pool.ProxyCreate("replacement", url, 1)
					if err != nil {
						t.Fatal(err)
					}
					good := &indexedUpstream{frames: []string{modelFrame("accepted", "", "4 Argon")}}
					client := transport.ProxyClient(url)
					original := client.Transport
					client.Transport = good
					t.Cleanup(func() { client.Transport = original })
					first, second := strictAccount(t, proxyID, "bad"), strictAccount(t, nextProxy, "good")
					if quotaAware {
						for _, id := range []int64{first, second} {
							if snap := gateway.GetQuota(false, id); !snap.OK {
								t.Fatal(snap)
							}
						}
					}
					bad.frames = []string{modelFrame("rejected", "", "3.5 Flash-Lite")}
					expectedCalls, expectedFailures := 1, 0
					if loginFailure {
						expectedCalls, expectedFailures = 0, 1
						cookie := pool.AccountByID(first).Cookie
						bad.loginFailures = map[string]bool{cookie: true}
						gemini.InvalidateXSRF(cookie)
					}
					mc := gemini.Models["gemini-4-argon-thinking"]
					for n := 0; n < 2; n++ {
						var emitted strings.Builder
						var text string
						var res *gemini.StreamResult
						if native {
							text, _, res, err = gateway.CallGeminiConv([]map[string]interface{}{{"role": "user", "content": fmt.Sprintf("%s-%d", t.Name(), n)}}, mc, nil, nil, func(s string) { emitted.WriteString(s) }, nil)
						} else {
							text, _, res, err = gateway.CallGemini("test", "", mc, nil, nil, func(s string) { emitted.WriteString(s) }, nil)
						}
						if err != nil || text != "accepted" || emitted.String() != "accepted" || res.AccountID != second || res.ProxyID != nextProxy {
							t.Fatalf("replacement result: %q %q %+v %v", text, emitted.String(), res, err)
						}
					}
					if bad.generationCalls != expectedCalls || good.generationCalls != 2 {
						t.Fatalf("cooled identity selected: bad=%d good=%d", bad.generationCalls, good.generationCalls)
					}
					if a := pool.AccountByID(first); a.FailCount != int64(expectedFailures) || a.ProxyID != proxyID {
						t.Fatalf("downgrade changed credentials or binding: %+v", a)
					}
					if _, ok, err := pool.AcquireSlot(proxyID); !ok {
						t.Fatalf("abandoned slot retained: %v", err)
					} else {
						pool.ReleaseSlot(proxyID)
					}
				})
			}
		}
	}
}

func TestCooldownZeroAndIdentityScope(t *testing.T) {
	for _, minutes := range []int{0, 300} {
		t.Run(fmt.Sprint(minutes), func(t *testing.T) {
			proxyID, u := withIndexedUpstream(t)
			rt := config.Runtime()
			rt.StrictModel = true
			rt.StrictModelCooldownMin = minutes
			config.ApplyRuntime(rt)
			id := strictAccount(t, proxyID, "indexed")
			mc := gemini.Models["gemini-3.6-flash"]
			u.frames = []string{modelFrame("rejected", "", "3.5 Flash-Lite")}
			_, _, _, err := gateway.CallGemini("test", "", mc, nil, nil, nil, nil)
			var mismatch *gateway.ModelDowngradeError
			if !errors.As(err, &mismatch) || u.generationCalls != 1 {
				t.Fatalf("initial downgrade: %v calls=%d", err, u.generationCalls)
			}
			u.frames = []string{modelFrame("accepted", "", "3.6 Flash")}
			_, _, _, err = gateway.CallGemini("test", "", mc, nil, nil, nil, nil)
			if minutes == 0 {
				if err != nil || u.generationCalls != 2 {
					t.Fatalf("zero retained cross-request cooldown: %v", err)
				}
			} else {
				if !errors.As(err, &mismatch) || u.generationCalls != 1 {
					t.Fatalf("cooled model sent upstream: %v calls=%d", err, u.generationCalls)
				}
			}
			u.frames = []string{modelFrame("accepted", "", "3.1 Pro")}
			if _, _, _, err = gateway.CallGemini("test", "", gemini.Models["gemini-3.1-pro"], nil, nil, nil, nil); err != nil {
				t.Fatalf("another model was cooled: %v", err)
			}
			index := 1
			if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
				t.Fatal(err)
			}
			u.index = 1
			u.frames = []string{modelFrame("accepted", "", "3.6 Flash")}
			if _, _, _, err = gateway.CallGemini("test", "", mc, nil, nil, nil, nil); err != nil {
				t.Fatalf("another Google identity was cooled: %v", err)
			}
			index = 0
			if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
				t.Fatal(err)
			}
			u.index = 0
			rt.StrictModel = false
			config.ApplyRuntime(rt)
			if _, _, _, err = gateway.CallGemini("test", "", mc, nil, nil, nil, nil); err != nil {
				t.Fatalf("disabled strict model kept exclusions: %v", err)
			}
		})
	}
}

func TestDowngradeDoesNotRetryAfterCallback(t *testing.T) {
	for _, kind := range []string{"reasoning", "tool buffer"} {
		t.Run(kind, func(t *testing.T) {
			proxyID, u := withIndexedUpstream(t)
			rt := config.Runtime()
			rt.StrictModel = true
			rt.StrictModelCooldownMin = 300
			config.ApplyRuntime(rt)
			first := strictAccount(t, proxyID, "bad")
			strictAccount(t, proxyID, "good")
			text, reason := "", "thinking"
			gate := &gateway.ToolFenceGate{}
			if kind == "tool buffer" {
				text, reason = "```tool_call\n{\"name\":\"lookup\"", ""
			}
			u.frames = []string{modelFrame(text, reason, "4 Argon"), modelFrame("rejected", "rejected", "3.5 Flash-Lite")}
			_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-4-argon"], nil, nil, func(s string) { gate.Push(s) }, func(string) {})
			var mismatch *gateway.ModelDowngradeError
			if !errors.As(err, &mismatch) || u.generationCalls != 1 || res.AccountID != first {
				t.Fatalf("retried after callback: %+v %v calls=%d", res, err, u.generationCalls)
			}
		})
	}
}

func TestLoginAndDowngradeShareAccountBudget(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprint(native), func(t *testing.T) {
			proxyID, u := withIndexedUpstream(t)
			rt := config.Runtime()
			rt.StrictModel = true
			rt.StrictModelCooldownMin = 300
			config.ApplyRuntime(rt)
			ids := make([]int64, 4)
			for n := range ids {
				ids[n] = strictAccount(t, proxyID, fmt.Sprintf("account%d", n))
			}
			u.loginFailures = map[string]bool{pool.AccountByID(ids[0]).Cookie: true, pool.AccountByID(ids[2]).Cookie: true}
			u.framesByCookie = map[string][]string{pool.AccountByID(ids[1]).Cookie: {modelFrame("rejected", "", "3.5 Flash-Lite")}, pool.AccountByID(ids[3]).Cookie: {modelFrame("accepted", "", "4 Argon")}}
			var err error
			if native {
				_, _, _, err = gateway.CallGeminiConv([]map[string]interface{}{{"role": "user", "content": t.Name()}}, gemini.Models["gemini-4-argon"], nil, nil, nil, nil)
			} else {
				_, _, _, err = gateway.CallGemini("test", "", gemini.Models["gemini-4-argon"], nil, nil, nil, nil)
			}
			if err == nil {
				t.Fatal("fourth account exceeded request budget")
			}
			if a := pool.AccountByID(ids[3]); a.LastUsedAt != 0 {
				t.Fatalf("fourth account selected: %+v", a)
			}
			if u.generationCalls != 1 {
				t.Fatalf("unexpected generation count: %d", u.generationCalls)
			}
			if a := pool.AccountByID(ids[2]); a.FailCount != 1 {
				t.Fatalf("third account did not consume the shared budget: %+v", a)
			}
		})
	}
}

func TestBoundConversationInvalidatesOnDowngrade(t *testing.T) {
	proxyID, u := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.MultiTurn = true
	rt.StrictModel = true
	rt.StrictModelCooldownMin = 300
	config.ApplyRuntime(rt)
	first, second := strictAccount(t, proxyID, "first"), strictAccount(t, proxyID, "second")
	u.frames = []string{modelFrame("accepted", "", "4 Argon")}
	messages := []map[string]interface{}{{"role": "user", "content": t.Name()}}
	mc := gemini.Models["gemini-4-argon"]
	text, _, res, err := gateway.CallGeminiConv(messages, mc, nil, nil, nil, nil)
	if err != nil || res.AccountID != first {
		t.Fatalf("initial conversation: %+v %v", res, err)
	}
	messages = append(messages, map[string]interface{}{"role": "assistant", "content": text}, map[string]interface{}{"role": "user", "content": "continue"})
	u.framesByCookie = map[string][]string{pool.AccountByID(first).Cookie: {modelFrame("rejected", "", "3.5 Flash-Lite")}}
	_, _, res, err = gateway.CallGeminiConv(messages, mc, nil, nil, nil, nil)
	var mismatch *gateway.ModelDowngradeError
	if !errors.As(err, &mismatch) || res.AccountID != first || u.generationCalls != 2 {
		t.Fatalf("bound conversation switched accounts: %+v %v", res, err)
	}
	_, _, res, err = gateway.CallGeminiConv(messages, mc, nil, nil, nil, nil)
	if err != nil || res.AccountID != second || u.generationCalls != 3 {
		t.Fatalf("invalidated conversation was reused: %+v %v", res, err)
	}
}

func TestDowngradeBudgetLeavesUntestedAccountReady(t *testing.T) {
	proxyID, u := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.StrictModel = true
	rt.StrictModelCooldownMin = 300
	config.ApplyRuntime(rt)
	var fourth int64
	for n := 0; n < 4; n++ {
		fourth = strictAccount(t, proxyID, fmt.Sprint(n))
	}
	u.frames = []string{modelFrame("rejected", "", "3.5 Flash-Lite")}
	_, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-4-argon"], nil, nil, nil, nil)
	var mismatch *gateway.ModelDowngradeError
	if !errors.As(err, &mismatch) || u.generationCalls != 3 {
		t.Fatalf("budget = %d error=%v", u.generationCalls, err)
	}
	if !mismatch.RetryAt.IsZero() {
		t.Fatalf("ready candidate got waiting advice: %v", mismatch.RetryAt)
	}
	if pool.AccountByID(fourth).LastUsedAt != 0 {
		t.Fatal("fourth account consumed by exhausted request")
	}
}

func TestModelCooldownUsesLatestExhaustedQuotaReset(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.StrictModel, rt.StrictModelCooldownMin = true, 300
	config.ApplyRuntime(rt)
	strictAccount(t, proxyID, "only")
	now := time.Now()
	fiveHour := now.Add(2 * time.Hour).Unix()
	weekly := now.Add(24 * time.Hour).Unix()
	upstream.usagePayload = fmt.Sprintf(`[4,[[null,0.4,1,[[%d,0]]],[3,0.99,2,[[%d,0]]]],false]`, fiveHour, weekly)
	upstream.frames = []string{modelFrame("downgraded", "", "3.5 Flash-Lite")}
	mc := gemini.Models["gemini-4-argon-thinking"]
	want := time.Unix(weekly, 0).Add(time.Minute)
	for range 2 {
		_, _, _, err := gateway.CallGemini("quota fixture", "quota fixture", mc, nil, nil, nil, nil)
		var mismatch *gateway.ModelDowngradeError
		if !errors.As(err, &mismatch) || !mismatch.RetryAt.Equal(want) {
			t.Fatalf("want cooldown until %v; got %v", want, err)
		}
	}
	if upstream.usageCalls != 1 || upstream.generationCalls != 1 {
		t.Fatalf("cooled account sent additional requests: usage=%d generation=%d", upstream.usageCalls, upstream.generationCalls)
	}
}

func TestLoginFailureDoesNotCreateModelCooldown(t *testing.T) {
	proxyID, u := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.StrictModel = true
	rt.StrictModelCooldownMin = 300
	config.ApplyRuntime(rt)
	first, second := strictAccount(t, proxyID, "downgraded"), strictAccount(t, proxyID, "expired")
	cookie := pool.AccountByID(second).Cookie
	u.frames = []string{modelFrame("accepted", "", "4 Argon")}
	u.framesByCookie = map[string][]string{pool.AccountByID(first).Cookie: {modelFrame("rejected", "", "3.5 Flash-Lite")}}
	u.loginFailures = map[string]bool{cookie: true}
	if _, _, _, err := gateway.CallGemini("test", "", gemini.Models["gemini-4-argon"], nil, nil, nil, nil); err == nil {
		t.Fatal("expected failed generation")
	}
	if err := pool.AccountSetStatus(first, "disabled"); err != nil {
		t.Fatal(err)
	}
	u.loginFailures = nil
	gemini.InvalidateXSRF(cookie)
	_, _, res, err := gateway.CallGemini("test", "", gemini.Models["gemini-4-argon"], nil, nil, nil, nil)
	if err != nil || res.AccountID != second {
		t.Fatalf("credential failure was cooled as a model downgrade: %+v %v", res, err)
	}
}

func TestCooldownUsesGeneratingAccountIndex(t *testing.T) {
	proxyID, u := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.StrictModel = true
	rt.StrictModelCooldownMin = 300
	config.ApplyRuntime(rt)
	id := strictAccount(t, proxyID, "indexed")
	index := 1
	if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	u.index = 1
	u.frames = []string{modelFrame("rejected", "", "3.5 Flash-Lite")}
	mc := gemini.Models["gemini-3.6-flash"]
	_, _, res, err := gateway.CallGemini("test", "", mc, nil, nil, nil, nil)
	if err == nil || res.AuthUser != 1 {
		t.Fatalf("generating identity lost: %+v %v", res, err)
	}
	index = 0
	if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	u.index = 0
	u.frames = []string{modelFrame("accepted", "", "3.6 Flash")}
	if _, _, _, err = gateway.CallGemini("test", "", mc, nil, nil, nil, nil); err != nil {
		t.Fatalf("wrong identity received cooldown: %v", err)
	}
}

func TestCooldownUsesEarliestRecoveryAcrossAliases(t *testing.T) {
	proxyID, u := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.StrictModel = true
	rt.StrictModelCooldownMin = 300
	config.ApplyRuntime(rt)
	strictAccount(t, proxyID, "first")
	u.frames = []string{modelFrame("rejected", "", "3.5 Flash-Lite")}
	mc := gemini.Models["gemini-4-argon"]
	_, _, _, err := gateway.CallGemini("test", "", mc, nil, nil, nil, nil)
	var first *gateway.ModelDowngradeError
	if !errors.As(err, &first) || first.RetryAt.IsZero() {
		t.Fatalf("first recovery time: %v", err)
	}
	strictAccount(t, proxyID, "second")
	_, _, _, err = gateway.CallGemini("test", "", mc, nil, nil, nil, nil)
	var next *gateway.ModelDowngradeError
	if !errors.As(err, &next) || !next.RetryAt.Equal(first.RetryAt) {
		t.Fatalf("earliest recovery changed: first=%v next=%v", first, err)
	}
	_, _, _, err = gateway.CallGemini("test", "", gemini.Models["gemini-4-argon-thinking"], nil, nil, nil, nil)
	if !errors.As(err, &next) || u.generationCalls != 2 {
		t.Fatalf("alias escaped model cooldown: %v calls=%d", err, u.generationCalls)
	}
}
