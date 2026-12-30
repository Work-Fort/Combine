package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/transfers"
)

// The transfer routes read the service from the request, and answer 500 without it.
func TestContextHandlerPassesTransfers(t *testing.T) {
	want := transfers.New(transfers.Config{})
	var got *transfers.Service
	h := NewContextHandler(transfers.WithContext(t.Context(), want))(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = transfers.FromContext(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if got != want {
		t.Errorf("the request has %p, want %p", got, want)
	}
}
