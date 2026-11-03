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
