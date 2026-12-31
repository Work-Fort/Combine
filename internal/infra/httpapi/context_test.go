package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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

// contextService is a service that the daemon puts into its context.
type contextService struct {
	name string
	put  func(context.Context) context.Context
	has  func(context.Context) bool
}

func serviceInContext[T any](name string, want T, with func(context.Context, T) context.Context, from func(context.Context) T) contextService {
	return contextService{
		name: name,
		put:  func(ctx context.Context) context.Context { return with(ctx, want) },
		has:  func(ctx context.Context) bool { return any(from(ctx)) == any(want) },
	}
}

// The routes read these services from the request, and most answer 500 without them. Every
// service that runDaemon puts into its context for the routes belongs in this list.
func TestContextHandlerPassesServices(t *testing.T) {
	services := []contextService{
		serviceInContext("store", domain.Store(&pingStore{}), domain.WithStoreContext, domain.StoreFromContext),
		serviceInContext("policy provider", &policy.Provider{}, policy.WithProviderContext,
			func(ctx context.Context) *policy.Provider { return policy.ProviderFromContext(ctx) }),
		serviceInContext("backend", &backend.Backend{}, backend.WithContext, backend.FromContext),
		serviceInContext("app access", &appaccess.Access{}, appaccess.WithContext, appaccess.FromContext),
		serviceInContext("health", health.NewRegistry(), health.WithContext, health.FromContext),
		serviceInContext("delegation", &delegation.Gate{}, delegation.WithContext, delegation.FromContext),
		serviceInContext("setup grants", &delegation.SetupGrants{}, delegation.WithSetupGrants, delegation.SetupGrantsFromContext),
		serviceInContext("grants", &grants.Service{}, grants.WithContext, grants.FromContext),
		serviceInContext("provisioning", &provisioning.Service{}, provisioning.WithContext, provisioning.FromContext),
		serviceInContext("workflow", &workflow.Service{}, workflow.WithContext, workflow.FromContext),
		serviceInContext("receipts", receipts.New(receipts.Config{}), receipts.WithContext, receipts.FromContext),
		serviceInContext("transfers", transfers.New(transfers.Config{}), transfers.WithContext, transfers.FromContext),
		serviceInContext("revisions", revisions.New(revisions.Config{}), revisions.WithContext, revisions.FromContext),
		serviceInContext("pushes", &provisioning.Pushes{}, provisioning.WithPushes, provisioning.PushesFromContext),
		serviceInContext("HTTP auth", &HTTPAuth{}, WithHTTPAuthContext, httpAuthFromContext),
	}
	const publicURL = "https://combine.example.test"
	var settings domain.ServerSettings
	settings.HTTP.PublicURL = publicURL
	ctx := domain.WithServerSettings(t.Context(), settings)
	for _, s := range services {
		ctx = s.put(ctx)
	}

	served := false
	h := NewContextHandler(ctx)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		served = true
		for _, s := range services {
			if !s.has(r.Context()) {
				t.Errorf("the request doesn't have the daemon's %s", s.name)
			}
		}
		if got := domain.ServerSettingsFromContext(r.Context()).HTTP.PublicURL; got != publicURL {
			t.Errorf("the request has settings with the public URL %q, want %q", got, publicURL)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if !served {
		t.Error("the request wasn't served")
	}
}
