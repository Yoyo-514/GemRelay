package tests

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/logging"
)

func TestAdminLogsQueryClearAndRedaction(t *testing.T) {
	handler := router(t, true)
	config.Startup().AdminToken = "logs-admin-token"
	before := config.Runtime()
	rt := before
	rt.LogRequests = false
	config.ApplyRuntime(rt)
	logging.Clear()
	t.Cleanup(func() { config.ApplyRuntime(before); logging.Clear() })

	const path = "/admin/api/logs"
	request := func(method, target string, authorized bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		if authorized {
			r.Header.Set("Authorization", "Bearer logs-admin-token")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	read := func(query string) []logging.Entry {
		w := request("GET", path+query, true)
		var data struct {
			Total int             `json:"total"`
			Items []logging.Entry `json:"items"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Items == nil || data.Total != len(data.Items) {
			t.Fatalf("read: %d %s", w.Code, w.Body.String())
		}
		return data.Items
	}
	for i := 0; i < 1003; i++ {
		config.Logf("[db] 保留 %d 个条目", i)
	}
	config.Logf("[rotate] 账号 #%d 正常，用了 %d 字节", 401, 500)
	config.Logf("[rotate] 账号 #%d 返回 HTTP %d：%v", 41, 429, errors.New("private-query-token"))
	config.Logf("[rotate] 请求失败：%q", "private-upstream-body")

	if code := request("GET", path, false).Code; code != 401 {
		t.Fatalf("unauthenticated get = %d", code)
	}
	if code := request("DELETE", path, false).Code; code != 401 {
		t.Fatalf("unauthenticated delete = %d", code)
	}
	if code := request("POST", path, true).Code; code != 405 {
		t.Fatalf("post = %d", code)
	}
	if got := read("?tail=1000000000000000000000&since_id=1000000000000000000000"); len(got) != 100 {
		t.Fatalf("overflowing filter parameters should use defaults: %d", len(got))
	}
	all := read("?tail=2000")
	if len(all) != 1000 || all[0].Message != "保留 6 个条目" || all[len(all)-1].Level != "ERROR" {
		t.Fatalf("ring did not keep latest 1000 entries")
	}
	info := read("?source=ROTATE&level=info")
	warn := read("?source=rotate&level=warn&q=429&tail=1")
	if len(info) != 1 || !strings.Contains(info[0].Message, "#401") || len(warn) != 1 || strings.Contains(warn[0].Raw, "private-query-token") {
		t.Fatalf("unexpected logs: info=%+v, warn=%+v", info, warn)
	}
	afterWarn := read("?since_id=" + strconv.FormatInt(warn[0].ID, 10))
	if len(afterWarn) != 1 || strings.Contains(afterWarn[0].Raw, "private-upstream-body") {
		t.Fatalf("unexpected logs after warning: %+v", afterWarn)
	}
	text := request("GET", path+"?format=text&tail=2", true)
	if text.Code != 200 || !strings.HasPrefix(text.Header().Get("Content-Type"), "text/plain") || !strings.Contains(text.Body.String(), "[已省略]") || strings.Contains(text.Body.String(), "private-") {
		t.Fatalf("unexpected text export: %s", text.Body.String())
	}
	lastID := afterWarn[0].ID
	if clear := request("DELETE", path, true); clear.Code != 200 || !strings.Contains(clear.Body.String(), `"ok":true`) || len(read("")) != 0 {
		t.Fatalf("clear failed: %s", clear.Body.String())
	}
	config.Logf("[db] 新日志")
	if afterClear := read("?since_id=" + strconv.FormatInt(lastID, 10)); len(afterClear) != 1 || afterClear[0].ID != lastID+1 {
		t.Fatalf("clear reset running IDs: %+v", afterClear)
	}
}
