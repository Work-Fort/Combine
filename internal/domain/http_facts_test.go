package domain_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The domain can't use net/http, so what it knows itself must be the same.

func TestForgeUnavailableText(t *testing.T) {
	for status := 500; status < 600; status++ {
		want := fmt.Sprintf("GitHub answered %s; try again shortly", strings.TrimSpace(fmt.Sprintf("%d %s", status, http.StatusText(status))))
		if got := (&domain.ForgeUnavailableError{Forge: "GitHub", Status: status}).Error(); got != want {
			t.Errorf("%d: %q, want %q", status, got, want)
		}
	}
}

func TestWebBundleCoverType(t *testing.T) {
	for _, content := range []string{
		"", "\x89PNG", "\x89PNG\r\n\x1a\n", "\x89PNG\r\n\x1a\nmore", " \x89PNG\r\n\x1a\n", "\xff\xd8", "\xff\xd8\xff", "\xff\xd8\xff\xe0..",
		"RIFF\x01\x02\x03\x04WEBPVP", "RIFF\x01\x02\x03\x04WEBPVP8L", "RIFF\x01\x02\x03\x04WEBPV", "RIFF\x01\x02\x03\x04WAVEfmt ",
		"GIF89a", "<svg xmlns='http://www.w3.org/2000/svg'/>", "<html>", "text",
	} {
		want := http.DetectContentType([]byte(content))
		if want != "image/png" && want != "image/jpeg" && want != "image/webp" {
			want = ""
		}
		if got := domain.WebBundleCoverType([]byte(content)); got != want {
			t.Errorf("%q is %q, want %q", content, got, want)
		}
	}
}
