package web

import (
	"context"
	"net/http"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// mtlsListenerKey marks requests that arrived on the mTLS listener.
type mtlsListenerKey struct{}

// markMTLSListener marks every request handled by h as one that arrived on the
// mTLS listener.
func markMTLSListener(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mtlsListenerKey{}, true)))
	})
}

// viaMTLSListener reports whether the request arrived on the mTLS listener.
func viaMTLSListener(ctx context.Context) bool {
	v, _ := ctx.Value(mtlsListenerKey{}).(bool)
	return v
}

// mtlsFallbackWarning is logged once per process.
var mtlsFallbackWarning sync.Once

// linkBaseURL returns the base URL for links in the response to r. The Host
// header only selects a configured URL and never becomes part of a link.
func linkBaseURL(ctx context.Context, r *http.Request) string {
	settings := domain.ServerSettingsFromContext(ctx)
	base, fallback := settings.HTTP.LinkBaseURL(r.Host, viaMTLSListener(r.Context()))
	if fallback {
		mtlsFallbackWarning.Do(func() {
			log.FromContext(ctx).WithPrefix("http").Warn(
				"a request on the mTLS listener gets links to the public URL, which clients without a route to it or with only their certificate cannot use; set mtls.public_url (--mtls-public-url, COMBINE_MTLS_PUBLIC_URL) to the URL of the mTLS listener",
				"public_url", base)
		})
	}
	return base
}
