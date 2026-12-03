package gateway

import (
	"strings"
	"testing"
)

func TestInlineAttachmentValidation(t *testing.T) {
	for _, tc := range []struct {
		name, payload, declared, failure string
		budget                           int
	}{
		{"../notes.txt", "aGk=", "", "invalid filename", 2},
		{"notes.txt", "bad", "", "base64", 2},
		{"notes.txt", "", "", "nonempty", 2},
		{"notes.txt", "data:text/plain;base64,aGk=", "text/csv", "conflicting MIME", 2},
		{"notes.txt", "aGk=", "", "total limit", 1},
		{"notes.txt", "aGVsbG8=", "", "total limit", 2},
	} {
		_, err := materializeDocument(map[string]any{"filename": tc.name, "file_data": tc.payload, "mime_type": tc.declared}, 1, tc.budget)
		if err == nil || !strings.Contains(err.Error(), tc.failure) {
			t.Errorf("%q, %q: expected %q error, got %v", tc.name, tc.payload, tc.failure, err)
		}
	}
	part := map[string]any{"type": "input_file", "filename": "notes.txt", "file_data": "aGk="}
	parts := make([]any, maxAttachmentFiles+1)
	for i := range parts {
		parts[i] = part
	}
	if _, err := CollectImages([]map[string]any{{"content": parts}}, ""); err == nil || !strings.Contains(err.Error(), "at most 10 attachments") {
		t.Fatalf("expected attachment count limit, got %v", err)
	}
}
