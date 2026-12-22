package web

import (
	"context"
	"net/http"

	"charm.land/log/v2"
	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/config"
)

// NewRouter returns a new HTTP router.
func NewRouter(ctx context.Context, httpAuth *HTTPAuth) http.Handler {
	logger := log.FromContext(ctx).WithPrefix("http")
	router := mux.NewRouter()

	if httpAuth != nil {
		ctx = WithHTTPAuthContext(ctx, httpAuth)
	}

	// Health routes (no auth required)
	router.HandleFunc("/v1/health", handleHealth).Methods("GET")
	// Web UI (no auth required): /ui/health and the embedded MFE at /ui/*,
	// registered before GitController whose /{repo:.*} routes are greedy.
	registerUIRoutes(router, embeddedUI(), uiVersion())

	// REST API routes (auth required)
	if httpAuth != nil {
		api := router.PathPrefix("/api/v1").Subrouter()
		api.Use(httpAuth.Middleware)
		// Issue routes MUST be registered before repo routes — the {repo:.+} pattern
		// is greedy and will swallow /repos/{repo}/issues paths otherwise.
		RegisterPolicyRoutes(api)
		RegisterSharedPolicyRoutes(api)
		RegisterSettingRoutes(api)
		RegisterNetworkRoutes(api)
		RegisterBundleRoutes(api)
		RegisterUserRoutes(api)
		RegisterIssueRoutes(api)
		RegisterPullRequestRoutes(api)
		RegisterAllPullRequestRoutes(api)
		RegisterWebhookRoutes(api)
		RegisterRepoRoutes(api)
		RegisterKeyRoutes(api)
		RegisterTokenRoutes(api)
		RegisterAPIKeyRoutes(api)
	}

	// Git routes
	GitController(ctx, router)

	router.PathPrefix("/").HandlerFunc(renderNotFound)

	// Context handler
	// Adds context to the request
	h := NewLoggingMiddleware(router, logger)
	h = NewContextHandler(ctx)(h)
	h = bundleFileHandler(h, handlers.CompressHandler(h))
	h = handlers.RecoveryHandler()(h)

	cfg := config.FromContext(ctx)

	h = handlers.CORS(handlers.AllowedHeaders(cfg.HTTP.CORS.AllowedHeaders),
		handlers.AllowedOrigins(cfg.HTTP.CORS.AllowedOrigins),
		handlers.AllowedMethods(cfg.HTTP.CORS.AllowedMethods),
	)(h)

	return h
}
