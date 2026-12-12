package web

import (
	"context"
	"net/http"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// NewContextHandler returns a new context middleware.
// This middleware adds the config, backend, store, and logger to the request context.
func NewContextHandler(ctx context.Context) func(http.Handler) http.Handler {
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("http")
	datastore := domain.StoreFromContext(ctx)
	httpAuth := httpAuthFromContext(ctx)
	policyReloader := policy.ReloaderFromContext(ctx)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			ctx = config.WithContext(ctx, cfg)
			ctx = backend.WithContext(ctx, be)
			ctx = log.WithContext(ctx, logger.With(
				"method", r.Method,
				"path", r.URL,
				"addr", r.RemoteAddr,
			))
			ctx = domain.WithStoreContext(ctx, datastore)
			if httpAuth != nil {
				ctx = WithHTTPAuthContext(ctx, httpAuth)
			}
			if policyReloader != nil {
				ctx = policy.WithReloaderContext(ctx, policyReloader)
			}
			r = r.WithContext(ctx)

			next.ServeHTTP(w, r)
		})
	}
}
