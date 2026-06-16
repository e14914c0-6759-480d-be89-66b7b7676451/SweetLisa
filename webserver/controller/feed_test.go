package controller

import "testing"

func TestFeedContentTypeForExtension(t *testing.T) {
	tests := map[string]string{
		".rss":  "application/rss+xml",
		".atom": "application/atom+xml",
		".json": "application/feed+json",
	}

	for ext, want := range tests {
		t.Run(ext, func(t *testing.T) {
			got, ok := feedContentType(ext)
			if !ok {
				t.Fatalf("feedContentType(%q) ok = false, want true", ext)
			}
			if got != want {
				t.Fatalf("feedContentType(%q) = %q, want %q", ext, got, want)
			}
		})
	}
}
