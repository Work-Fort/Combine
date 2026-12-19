package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Combine/internal/config"
)

func TestLinkBaseURLByListener(t *testing.T) {
	cfg := &config.Config{
		HTTP: config.HTTPConfig{PublicURL: "https://combine.example"},
		MTLS: config.MTLSConfig{PublicURL: "https://combine:23234"},
	}
	var got string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = linkBaseURL(r.Context(), r) })
	for name, c := range map[string]struct {
		handler http.Handler
		want    string
	}{
		"main listener": {h, "https://combine.example"},
		"mTLS listener": {markMTLSListener(h), "https://combine:23234"},
	} {
		got = ""
		r := httptest.NewRequestWithContext(config.WithContext(context.Background(), cfg), http.MethodPost, "/app.git/info/lfs/objects/batch", nil)
		r.Host = "evil.example"
		c.handler.ServeHTTP(httptest.NewRecorder(), r)
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
