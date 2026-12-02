package httpapi

import "testing"

func TestMCPArtifactUsesDownloadedMIME(t *testing.T) {
	for _, tc := range []struct{ mime, kind string }{
		{"image/png", "image"}, {"audio/mpeg", "audio"}, {"video/mp4", "resource"},
	} {
		t.Run(tc.mime, func(t *testing.T) {
			got := mcpArtifact(tc.mime, []byte("fixture"))
			if got["type"] != tc.kind {
				t.Fatalf("content type = %v, want %s", got, tc.kind)
			}
			if tc.kind == "resource" {
				resource := got["resource"].(map[string]any)
				if resource["mimeType"] != tc.mime || resource["blob"] != "Zml4dHVyZQ==" || resource["uri"] == "" {
					t.Fatalf("invalid embedded resource: %v", resource)
				}
			} else if got["mimeType"] != tc.mime || got["data"] != "Zml4dHVyZQ==" {
				t.Fatalf("invalid media content: %v", got)
			}
		})
	}
}
