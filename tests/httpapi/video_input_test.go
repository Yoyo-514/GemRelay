package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gemrelay/internal/gateway"
	"gemrelay/tests/testutil"
)

const videoReferencePNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aWQAAAABJRU5ErkJggg=="

func waitVideoInputJob(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		j := gateway.VideoJobByID(id)
		if j == nil {
			t.Fatal("created video job missing")
		}
		if j.Status == "failed" || j.Status == "completed" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("video fixture job did not finish")
}

func TestVideoJSONInputs(t *testing.T) {
	testutil.ResetState(t)
	handler := router(t, true)
	for _, tc := range []struct {
		name      string
		size      any
		reference any
		status    int
		canonical string
	}{
		{"legacy", "", nil, 200, "1280x720"},
		{"portrait", "9:16", videoReferencePNG, 200, "720x1280"},
		{"nested", "1920x1080", map[string]any{"image_url": map[string]any{"url": videoReferencePNG}}, 200, "1280x720"},
		{"bad size", "1x1", nil, 400, ""},
		{"size type", 12, nil, 400, ""},
		{"bad reference", "", map[string]any{"path": "local.png"}, 400, ""},
		{"empty reference", "", "", 400, ""},
		{"bad base64", "", "data:image/png;base64,!!", 400, ""},
		{"video reference", "", "data:video/mp4;base64,YWJj", 400, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"prompt": "test", "size": tc.size}
			if tc.reference != nil {
				body["input_reference"] = tc.reference
			}
			encoded, _ := json.Marshal(body)
			req := httptest.NewRequest("POST", "/v1/videos", bytes.NewReader(encoded))
			req.Header.Set("Authorization", "Bearer "+apiKey)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if tc.status == 200 {
				var job struct{ ID, Size, Status string }
				if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
					t.Fatal(err)
				}
				waitVideoInputJob(t, job.ID)
				if job.Size != tc.canonical {
					t.Fatalf("size=%q, want %q", job.Size, tc.canonical)
				}
			}
		})
	}
}

func TestVideoExtendAndRemixRouteValidation(t *testing.T) {
	testutil.ResetState(t)
	handler := router(t, false)
	parent := gateway.StartVideo("parent", "gemini-video")
	waitVideoInputJob(t, parent.ID)
	for _, tc := range []struct {
		path, body, message string
		status              int
	}{
		{"/v1/videos/missing/extend", `{"prompt":"next"}`, "video job not found", 404},
		{"/v1/videos/missing/remix", `{"prompt":"next"}`, "video job not found", 404},
		{"/v1/videos/missing/extend", `{"prompt":" "}`, "missing prompt", 400},
		{"/v1/videos/" + parent.ID + "/extend", `{"prompt":"next"}`, "only completed videos can be extended", 409},
	} {
		t.Run(tc.path+tc.body, func(t *testing.T) {
			req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+apiKey)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestVideoMultipartReference(t *testing.T) {
	testutil.ResetState(t)
	handler := router(t, true)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("prompt", "reference frame"); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("aspect_ratio", "9:16"); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("input_reference", "reference.png")
	if err != nil {
		t.Fatal(err)
	}
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
	if _, err = file.Write(png); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/videos", &body)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("multipart input: %d %s", w.Code, w.Body.String())
	}
	var job struct{ ID, Size string }
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	waitVideoInputJob(t, job.ID)
	if job.Size != "720x1280" {
		t.Fatalf("portrait multipart size=%q", job.Size)
	}
}

func TestVideoReferenceURLUsesExistingImageContract(t *testing.T) {
	testutil.ResetState(t)
	handler := router(t, true)
	var calls atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "image/png")
		io.WriteString(w, "image fixture")
	}))
	defer source.Close()
	body := `{"prompt":"reference","input_reference":{"url":"` + source.URL + `"}}`
	req := httptest.NewRequest("POST", "/v1/videos", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+apiKey)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("image source: %d %s", w.Code, w.Body.String())
	}
	var job struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	waitVideoInputJob(t, job.ID)
	if calls.Load() != 1 {
		t.Fatalf("reference downloads=%d", calls.Load())
	}
}

type videoBodyBytes struct{ remaining, read int }

func (b *videoBodyBytes) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.remaining)
	clear(p[:n])
	b.remaining -= n
	b.read += n
	return n, nil
}

func TestVideoMultipartImageBudgetStopsReading(t *testing.T) {
	testutil.ResetState(t)
	handler := router(t, true)
	var parts bytes.Buffer
	form := multipart.NewWriter(&parts)
	if err := form.WriteField("prompt", "budget"); err != nil {
		t.Fatal(err)
	}
	if _, err := form.CreateFormFile("input_reference", "large.png"); err != nil {
		t.Fatal(err)
	}
	start := parts.Len()
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	source := &videoBodyBytes{remaining: gateway.MaxImageBytes * 2}
	body := io.MultiReader(bytes.NewReader(parts.Bytes()[:start]), source, bytes.NewReader(parts.Bytes()[start:]))
	req := httptest.NewRequest("POST", "/v1/videos", body)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 400 || source.read >= gateway.MaxImageBytes*2 {
		t.Fatalf("reference budget: status=%d bytes=%d", w.Code, source.read)
	}
}
