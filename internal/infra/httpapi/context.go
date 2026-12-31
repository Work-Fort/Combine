package web

import (
	"context"
	"net/http"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/domain"
)

// NewContextHandler returns a new context middleware.
// This middleware adds the settings, backend, store, logger, and health checks to
// the request context.
func NewContextHandler(ctx context.Context) func(http.Handler) http.Handler {
	settings := domain.ServerSettingsFromContext(ctx)
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("http")
	datastore := domain.StoreFromContext(ctx)
	httpAuth := httpAuthFromContext(ctx)
	policyProvider := policy.ProviderFromContext(ctx)
	access := appaccess.FromContext(ctx)
	gate := delegation.FromContext(ctx)
	setupGrants := delegation.SetupGrantsFromContext(ctx)
	provisioner := provisioning.FromContext(ctx)
	people := grants.FromContext(ctx)
	actions := workflow.FromContext(ctx)
	pushes := provisioning.PushesFromContext(ctx)
	builds := receipts.FromContext(ctx)
	moves := transfers.FromContext(ctx)
	reads := revisions.FromContext(ctx)
	healthChecks := health.FromContext(ctx)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			ctx = domain.WithServerSettings(ctx, settings)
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
			if policyProvider != nil {
				ctx = policy.WithProviderContext(ctx, policyProvider)
			}
			if access != nil {
				ctx = appaccess.WithContext(ctx, access)
			}
			if gate != nil {
				ctx = delegation.WithContext(ctx, gate)
			}
			if setupGrants != nil {
				ctx = delegation.WithSetupGrants(ctx, setupGrants)
			}
			if provisioner != nil {
				ctx = provisioning.WithContext(ctx, provisioner)
			}
			if people != nil {
				ctx = grants.WithContext(ctx, people)
			}
			if actions != nil {
				ctx = workflow.WithContext(ctx, actions)
			}
			if pushes != nil {
				ctx = provisioning.WithPushes(ctx, pushes)
			}
			if builds != nil {
				ctx = receipts.WithContext(ctx, builds)
			}
			if moves != nil {
				ctx = transfers.WithContext(ctx, moves)
			}
			if reads != nil {
				ctx = revisions.WithContext(ctx, reads)
			}
			if healthChecks != nil {
				ctx = health.WithContext(ctx, healthChecks)
			}
			r = r.WithContext(ctx)

			next.ServeHTTP(w, r)
		})
	}
}
