package web

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"charm.land/log/v2"
	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/domain"
)

type moduleContextKey struct{}

type module struct {
	prefix  string
	handler http.Handler
}

// WithModule makes NewRouter serve handler under the path prefix, to
// authenticated callers. Answers are never compressed, because a module can
// send files. Modules are separate from the rest of the API: handler
// makes all other decisions about access.
func WithModule(ctx context.Context, prefix string, handler http.Handler) context.Context {
	modules, _ := ctx.Value(moduleContextKey{}).([]module)
	return context.WithValue(ctx, moduleContextKey{}, append(slices.Clip(modules), module{prefix, handler}))
}

// newRoutes registers every route.
func newRoutes(ctx context.Context, httpAuth *HTTPAuth, modules []module) *mux.Router {
	router := mux.NewRouter()

	// Health routes (no auth required)
	router.HandleFunc("/v1/health", handleHealth).Methods("GET")
	// Web UI (no auth required): /ui/health and the embedded MFE at /ui/*,
	// registered before GitController whose /{repo:.*} routes are greedy.
	registerUIRoutes(router, embeddedUI(), uiVersion())

	// REST API routes (auth required)
	if httpAuth != nil {
		registerBuildReceiptRoutes(router, httpAuth)
		registerRevisionTransferRoutes(router, httpAuth)
		registerRevisionReadRoutes(router, httpAuth)
		registerStorageUsageRoute(router, httpAuth)
		api := router.PathPrefix("/api/v1").Subrouter()
		api.Use(httpAuth.Middleware)
		// Issue routes MUST be registered before repo routes — the {repo:.+} pattern
		// is greedy and will swallow /repos/{repo}/issues paths otherwise.
		RegisterPolicyRoutes(api)
		RegisterSharedPolicyRoutes(api)
		RegisterSetupGrantRoutes(api)
		RegisterSettingRoutes(api)
		RegisterNetworkRoutes(api)
		RegisterBundleRoutes(api)
		RegisterUserRoutes(api)
		RegisterCommandRoutes(api)
		RegisterIssueRoutes(api)
		RegisterPullRequestRoutes(api)
		RegisterAllPullRequestRoutes(api)
		RegisterWebhookRoutes(api)
		RegisterRepoRoutes(api)
		RegisterMergePolicyRoutes(api)
		RegisterProvisioningRoutes(api)
		RegisterForgeGrantRoutes(api)
		RegisterWorkflowActionRoutes(api)
		RegisterImportSourceRoutes(api)
		RegisterKeyRoutes(api)
		RegisterTokenRoutes(api)
		RegisterAPIKeyRoutes(api)

		for _, m := range modules {
			router.PathPrefix(m.prefix).Handler(httpAuth.Middleware(m.handler))
		}
	}

	// Git routes
	GitController(ctx, router)

	router.PathPrefix("/").HandlerFunc(renderNotFound)
	return router
}

// NewRouter returns a new HTTP router.
func NewRouter(ctx context.Context, httpAuth *HTTPAuth) http.Handler {
	logger := log.FromContext(ctx).WithPrefix("http")
	if httpAuth != nil {
		ctx = WithHTTPAuthContext(ctx, httpAuth)
	}
	modules, _ := ctx.Value(moduleContextKey{}).([]module)
	router := newRoutes(ctx, httpAuth, modules)

	// Context handler
	// Adds context to the request
	h := NewLoggingMiddleware(router, logger)
	h = NewContextHandler(ctx)(h)
	h = transferBundleHandler(h, bundleFileHandler(h, compressExcept(modules, h)))
	h = recoverPanics(logger, h)

	settings := domain.ServerSettingsFromContext(ctx)

	h = handlers.CORS(handlers.AllowedHeaders(settings.HTTP.AllowedHeaders),
		handlers.AllowedOrigins(settings.HTTP.AllowedOrigins),
		handlers.AllowedMethods(settings.HTTP.AllowedMethods),
	)(h)

	return h
}

// recoverPanics answers a panic of h with an internal server error. It passes
// http.ErrAbortHandler on, with which a handler makes the server cut the response off.
func recoverPanics(logger *log.Logger, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			switch err := recover(); err {
			case nil:
			case http.ErrAbortHandler:
				panic(err)
			default:
				w.WriteHeader(http.StatusInternalServerError)
				logger.Error("panic in an HTTP handler", "err", err)
			}
		}()
		h.ServeHTTP(w, r)
	})
}

// compressExcept compresses the answers of h, but not those of modules.
func compressExcept(modules []module, h http.Handler) http.Handler {
	compressed := handlers.CompressHandler(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.ContainsFunc(modules, func(m module) bool { return strings.HasPrefix(r.URL.Path, m.prefix) }) {
			h.ServeHTTP(w, r)
			return
		}
		compressed.ServeHTTP(w, r)
	})
}
