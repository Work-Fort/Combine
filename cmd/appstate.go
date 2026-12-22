package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/arcade"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infraauth "github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/health"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
	"github.com/Work-Fort/Combine/internal/infra/stats"
)

// startAppState opens the module for app state and adds its API, health check and
// metrics to the returned context. This file is all that connects it to Combine.
func startAppState(ctx context.Context, cfg *config.Config, builds *bundles.Service, set *settings.Service, users userNames, checks *health.Registry, logger *log.Logger) (context.Context, *appstate.Module, error) {
	m, err := appstate.Open(ctx, appstate.Options{
		DSN:            cfg.DB.DataSource,
		Dir:            cfg.AppStateDir(),
		User:           signedInUser,
		Gateway:        appGateway(arcade.FromContext(ctx)),
		Access:         buildAccess{arcade.FromContext(ctx), builds},
		Name:           users.name,
		Limits:         appStateLimits(set),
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
	ctx = stats.WithAppState(ctx, m)
	return web.WithModule(ctx, appstate.PathPrefix, m.Handler()), m, nil
}

// appStateLimits reads the limits from Combine's settings, in the database.
func appStateLimits(set *settings.Service) func(context.Context) (appstate.Limits, error) {
	return func(ctx context.Context) (appstate.Limits, error) {
		var l appstate.Limits
		var days int
		for key, into := range map[string]*int{
			domain.SettingAppStateSnapshotFiles:   &l.SnapshotFiles,
			domain.SettingAppStateWritesPerMinute: &l.SlotWritesPerMinute,
			domain.SettingAppStateKeepSnapshots:   &l.KeepSnapshots,
			domain.SettingAppStateInvitationDays:  &days,
		} {
			v, err := set.Usable(ctx, key)
			if err != nil {
				return l, err
			}
			if *into, err = strconv.Atoi(v); err != nil {
				return l, fmt.Errorf("setting %s: %w", key, err)
			}
		}
		l.InvitationTTL = time.Duration(days) * 24 * time.Hour
		for key, into := range map[string]*int64{
			domain.SettingAppStateSnapshotSize: &l.SnapshotBytes,
			domain.SettingAppStateUserLimit:    &l.UserBytes,
			domain.SettingAppStateBudget:       &l.TotalBytes,
		} {
			v, err := set.Usable(ctx, key)
			if err != nil {
				return l, err
			}
			if *into, err = domain.ParseWebBundleBudget(v); err != nil {
				return l, fmt.Errorf("setting %s: %w", key, err)
			}
		}
		return l, nil
	}
}

// userNames finds the names of users that others get to see.
type userNames struct {
	store interface {
		GetIdentityByID(ctx context.Context, id string) (*domain.Identity, error)
		GetTeamDirectory(ctx context.Context) (*domain.TeamDirectory, error)
	}
}

// name returns the display name or username of a user, by OIDC subject. Hive
// also knows those who have not signed in yet.
func (n userNames) name(ctx context.Context, userID string) (string, error) {
	id, err := n.store.GetIdentityByID(ctx, userID)
	if err == nil {
		return cmp.Or(id.DisplayName, id.Username), nil
	}
	if !errors.Is(err, domain.ErrIdentityNotFound) {
		return "", err
	}
	dir, err := n.store.GetTeamDirectory(ctx)
	if err != nil {
		return "", err
	}
	for _, team := range dir.Teams {
		for _, member := range team.Members {
			if member.Kind == domain.PrincipalUser && member.ID == userID {
				return member.Username, nil
			}
		}
	}
	return "", nil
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
