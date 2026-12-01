package tests

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"gemrelay/internal/pool"
	"gemrelay/internal/storage"
	"gemrelay/tests/testutil"
)

func TestAdminCookieProxyBinding(t *testing.T) {
	testutil.ResetState(t)
	h := router(t, true)
	id, err := pool.AccountAdd("binding test", "SAPISID=test-binding", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	proxyID, err := pool.ProxyCreate("preferred", "http://binding.example:8080", 1)
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("/admin/api/cookies/%d", id)
	for _, step := range []struct {
		name  string
		body  string
		code  int
		proxy int64
		note  string
	}{
		{"bind", fmt.Sprintf(`{"proxy_id":%d}`, proxyID), 200, proxyID, ""},
		{"preserve if omitted", `{"note":"preserved"}`, 200, proxyID, "preserved"},
		{"unknown proxy rejects the whole edit", fmt.Sprintf(`{"proxy_id":%d,"note":"changed"}`, proxyID+1), 400, proxyID, "preserved"},
		{"negative id rejects the whole edit", `{"proxy_id":-1,"note":"changed"}`, 400, proxyID, "preserved"},
		{"clear binding", `{"proxy_id":0}`, 200, 0, "preserved"},
	} {
		t.Run(step.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("PATCH", url, strings.NewReader(step.body)))
			a := pool.AccountByID(id)
			if w.Code != step.code || a.ProxyID != step.proxy || a.Note != step.note {
				t.Fatalf("status=%d, proxy_id=%d, note=%q: %s", w.Code, a.ProxyID, a.Note, w.Body)
			}
		})
	}
}

func TestAccountIndexManagement(t *testing.T) {
	testutil.ResetState(t)
	h := router(t, true)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/admin/api/cookies", strings.NewReader(`{"label":"original","cookie":"SAPISID=shared","authuser":1}`)))
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || w.Code != 200 {
		t.Fatalf("create: %d %s (%v)", w.Code, w.Body.String(), err)
	}
	if got := pool.AccountByID(created.ID); got == nil || got.AuthUser != 1 {
		t.Fatalf("create did not save account index: %+v", got)
	}
	url := fmt.Sprintf("/admin/api/cookies/%d", created.ID)
	for _, body := range []string{
		`{"authuser":10,"label":"changed","status":"disabled"}`,
		`{"authuser":2,"label":"changed","status":"invalid"}`,
	} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("PATCH", url, strings.NewReader(body)))
		got := pool.AccountByID(created.ID)
		if w.Code != 400 || got.AuthUser != 1 || got.Label != "original" || got.Status != "enabled" {
			t.Fatalf("invalid edit must preserve all fields: status=%d account=%+v", w.Code, got)
		}
	}
	if _, err := storage.DB().Exec(`CREATE TRIGGER reject_index_edit BEFORE UPDATE ON accounts BEGIN SELECT RAISE(FAIL, 'edit blocked'); END`); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PATCH", url, strings.NewReader(`{"authuser":2,"label":"changed","status":"disabled"}`)))
	if _, err := storage.DB().Exec(`DROP TRIGGER reject_index_edit`); err != nil {
		t.Fatal(err)
	}
	got := pool.AccountByID(created.ID)
	if w.Code != 500 || got.AuthUser != 1 || got.Label != "original" || got.Status != "enabled" {
		t.Fatalf("failed write must preserve all fields: status=%d account=%+v", w.Code, got)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PATCH", url, strings.NewReader(`{"authuser":2,"label":"changed","status":"disabled"}`)))
	got = pool.AccountByID(created.ID)
	if w.Code != 200 || got.AuthUser != 2 || got.Label != "changed" || got.Status != "disabled" {
		t.Fatalf("valid edit: status=%d account=%+v", w.Code, got)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PATCH", url, strings.NewReader(`{"note":"kept index"}`)))
	if got = pool.AccountByID(created.ID); w.Code != 200 || got.AuthUser != 2 || got.Note != "kept index" {
		t.Fatalf("omitted index should remain unchanged: %+v", got)
	}
}
