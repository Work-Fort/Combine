package cmd

import (
	"context"
	"errors"
	"net/http"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/arcade"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infraauth "github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/health"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
)

// startAppState opens the module for app state and adds its API and health check
// to the returned context. This file is all that connects it to Combine.
func startAppState(ctx context.Context, cfg *config.Config, builds *bundles.Service, checks *health.Registry, logger *log.Logger) (context.Context, *appstate.Module, error) {
	m, err := appstate.Open(ctx, appstate.Options{
		DSN:            cfg.DB.DataSource,
		Dir:            cfg.AppStateDir(),
		User:           signedInUser,
		Gateway:        appGateway(arcade.FromContext(ctx)),
		Access:         buildAccess{arcade.FromContext(ctx), builds},
		TrustedOrigins: cfg.HTTP.CORS.AllowedOrigins,
		Logger:         logger,
	})
	if err != nil {
		return ctx, nil, err
	}
	checks.Register("app-state", func(context.Context) health.Result {
		if problem := m.StorageProblem(); problem != "" {
			// The rest of Combine works, so this must not take it out of service.
			return health.Result{Severity: health.SeverityWarning, Message: problem + "; new app state is refused"}
		}
		return health.Result{Severity: health.SeverityOK}
	})
	m.Start()
	return web.WithModule(ctx, appstate.PathPrefix, m.Handler()), m, nil
}

// signedInUser accepts only the sign-in of a person, not an API key or a client
// certificate. The ID is the OIDC subject, which never changes.
func signedInUser(r *http.Request) (string, bool) {
	id, ok := infraauth.IdentityFromContext(r.Context())
	return id.Subject, ok && id.IsHuman()
}

// appGateway accepts only a service that may act for the users it names, never
// a person.
func appGateway(rule *arcade.Access) func(*http.Request) bool {
	return func(r *http.Request) bool {
		id, ok := infraauth.IdentityFromContext(r.Context())
		return ok && rule.ActsForUsers(r.Context(), id)
	}
}

// buildAccess gives the module Combine's answer to who may use a build: whoever
// may open it. A nil rule lets nobody.
type buildAccess struct {
	rule   *arcade.Access
	builds interface {
		Manifest(ctx context.Context, projectID, appID, digest string) (*combinev1.WebBundleManifest, error)
	}
}

func (a buildAccess) MayUse(ctx context.Context, userID, projectID, appID, bundleDigest string) (bool, error) {
	build := domain.GameBuild{ProjectID: projectID, GameID: appID, Digest: bundleDigest}
	if ok, err := a.rule.MayOpen(ctx, domain.Player{Subject: userID}, build); !ok || err != nil {
		return false, err
	}
	_, err := a.builds.Manifest(ctx, projectID, appID, bundleDigest)
	if errors.Is(err, bundles.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
