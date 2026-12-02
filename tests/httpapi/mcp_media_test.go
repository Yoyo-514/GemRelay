package tests

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"gemrelay/internal/gateway"
	"gemrelay/tests/testutil"
)

func TestMCPMediaToolsShareVideoJobs(t *testing.T) {
	testutil.ResetState(t)
	h := router(t, false)
	rpc := func(method string, params any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		r := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+apiKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var envelope struct{ Result map[string]any }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Result == nil {
			t.Fatalf("MCP %s status=%d body=%s", method, w.Code, w.Body)
		}
		return envelope.Result
	}
	call := func(name string, args map[string]any) map[string]any {
		return rpc("tools/call", map[string]any{"name": name, "arguments": args})
	}
	readJob := func(result map[string]any) gateway.VideoJob {
		t.Helper()
		items, ok := result["content"].([]any)
		if result["isError"] == true || !ok || len(items) != 1 {
			t.Fatalf("expected video job content: %v", result)
		}
		var job gateway.VideoJob
		if err := json.Unmarshal([]byte(items[0].(map[string]any)["text"].(string)), &job); err != nil || job.ID == "" {
			t.Fatalf("invalid video job content: %v", result)
		}
		return job
	}

	tools := rpc("tools/list", nil)["tools"].([]any)
	var names []string
	for _, item := range tools {
		def := item.(map[string]any)
		names = append(names, def["name"].(string))
		if def["inputSchema"].(map[string]any)["type"] != "object" {
			t.Fatalf("invalid tool schema: %v", def)
		}
	}
	if want := []string{"web_search", "generate_image", "generate_music", "create_video_task", "get_video_status"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("tool list = %v, want %v", names, want)
	}
	for _, tool := range []string{"generate_image", "generate_music", "create_video_task", "get_video_status"} {
		if got := call(tool, nil); got["isError"] != true {
			t.Errorf("%s with missing input returned %v", tool, got)
		}
	}
	if got := call("create_video_task", map[string]any{"prompt": "fixture", "size": "1x1"}); got["isError"] != true {
		t.Fatalf("invalid video size accepted: %v", got)
	}
	initial := readJob(call("create_video_task", map[string]any{"prompt": "fixture", "size": "720x1280", "input_reference": videoReferencePNG}))
	if initial.Size != "720x1280" || initial.Status != "queued" {
		t.Fatalf("wrong initial video state: %+v", initial)
	}
	waitVideoInputJob(t, initial.ID)
	mcp := readJob(call("get_video_status", map[string]any{"id": initial.ID, "include_video": true}))
	r := httptest.NewRequest("GET", "/v1/videos/"+initial.ID, nil)
	r.Header.Set("Authorization", "Bearer "+apiKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var rest gateway.VideoJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rest) != nil || !reflect.DeepEqual(mcp, rest) {
		t.Fatalf("REST %d %s differs from MCP %+v", w.Code, w.Body, mcp)
	}
}
