package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/database"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/folder"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/httpapi"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/app/storageusage"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
	"github.com/Work-Fort/Combine/internal/infra/stats"
)

// startAppState opens the module for app state and adds its API, health check and
// metrics to the returned context, and its files to the storage usage. This file is all that connects it to Combine.
func startAppState(ctx context.Context, cfg *config.Config, builds *bundles.Service, set *settings.Service, users userNames, usage *storageusage.Service, checks *health.Registry, logger *log.Logger) (context.Context, *appstate.Module, error) {
	store, err := database.Open(ctx, cfg.DB.DataSource)
	if err != nil {
		return ctx, nil, fmt.Errorf("appstate: %w", err)
	}
	m, err := appstate.Open(ctx, appstate.Options{
		Store:  store,
		Files:  folder.New(cfg.AppStateDir(), logger),
		Access: buildAccess{appaccess.FromContext(ctx), builds},
		Name:   users.name,
		Limits: appStateLimits(set),
		Logger: logger,
	})
	if err != nil {
		return ctx, nil, err
	}
	handler, err := httpapi.New(m, httpapi.Options{
		User:           signedInUser,
		Gateway:        appGateway(appaccess.FromContext(ctx)),
		TrustedOrigins: cfg.HTTP.CORS.AllowedOrigins,
		Logger:         logger,
	})
	if err != nil {
		return ctx, nil, errors.Join(err, m.Close())
	}
	checks.Register("app-state", func(context.Context) domain.HealthResult {
		if problem := m.StorageProblem(); problem != "" {
			// The rest of Combine works, so this must not take it out of service.
			return domain.HealthResult{Severity: domain.HealthWarning, Message: problem + "; new app state is refused"}
		}
		return domain.HealthResult{Severity: domain.HealthOK}
	})
	usage.SetAppState(appStateUsage{m})
	m.Start()
	ctx = stats.WithAppState(ctx, m)
	return web.WithModule(ctx, httpapi.PathPrefix, handler), m, nil
}

// appStateUsage tells the report on storage usage what the module stores.
type appStateUsage struct {
	module interface {
		StoredBytes(ctx context.Context) (*appstate.StoredBytes, error)
	}
}

func (a appStateUsage) AppStateUsage(ctx context.Context) (*storageusage.AppStateUsage, error) {
	stored, err := a.module.StoredBytes(ctx)
	if err != nil {
		return nil, err
	}
	out := &storageusage.AppStateUsage{
		Users:       make(map[string]storageusage.UserAppState, len(stored.Users)),
		Pending:     stored.Pending,
		Unavailable: stored.Problem != "",
	}
	for id, user := range stored.Users {
		apps := make(map[storageusage.App]int64, len(user.Apps))
		for app, size := range user.Apps {
			apps[storageusage.App(app)] = size
		}
		out.Users[id] = storageusage.UserAppState{Apps: apps, Size: user.Total}
	}
	return out, nil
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
			if *into, err = settings.ParseWebBundleBudget(v); err != nil {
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
	id, ok := domain.CallerFromContext(r.Context())
	return id.Subject, ok && id.IsHuman()
}

// appGateway accepts only a service that may act for the users it names, never
// a person.
func appGateway(rule *appaccess.Access) func(*http.Request) bool {
	return func(r *http.Request) bool {
		id, ok := domain.CallerFromContext(r.Context())
		return ok && rule.ActsForUsers(r.Context(), id)
	}
}

// buildAccess gives the module Combine's answer to who may use a build: whoever
// may open it. A nil rule lets nobody.
type buildAccess struct {
	rule   *appaccess.Access
	builds interface {
		Manifest(ctx context.Context, projectID, appID, digest string) (*combinev1.WebBundleManifest, error)
	}
}

func (a buildAccess) MayUse(ctx context.Context, userID, projectID, appID, bundleDigest string) (bool, error) {
	build := domain.AppBuild{ProjectID: projectID, AppID: appID, Digest: bundleDigest}
	if ok, err := a.rule.MayOpen(ctx, domain.AppUser{Subject: userID}, build); !ok || err != nil {
		return false, err
	}
	_, err := a.builds.Manifest(ctx, projectID, appID, bundleDigest)
	if errors.Is(err, bundles.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// NewAppStateCmd creates the commands that work on app state without a server.
func NewAppStateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app-state",
		Short: "Export, import and clean up app state on the server's host",
		Long: "Work on the app state of this host, with the same configuration as the server. " +
			"No server may use it meanwhile: stop Combine, or run it without --app-state-enabled.",
	}

	var skipDamaged bool
	export := &cobra.Command{
		Use:   "export <file>",
		Short: "Write the app state of all users to a new file",
		Long: "Write the app state of all users, with its tables and files, to a new tar file. " +
			"It has private data of the users in plain form.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) (err error) {
			f, err := os.OpenFile(args[0], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer func() {
				if err = errors.Join(err, f.Close()); err != nil {
					err = errors.Join(err, os.Remove(args[0]))
				}
			}()
			total, err := offlineAppState(c).Export(c.Context(), f, skipDamaged)
			if err != nil {
				return err
			}
			if n := len(total.Damaged); n > 0 {
				c.PrintErrf("warning: %d files were missing or damaged and are not in the export\n", n)
			}
			fmt.Fprintf(c.OutOrStdout(), "exported %d rows and %d files (%s)\n", total.Rows, total.Files, humanize.IBytes(uint64(total.Bytes)))
			return f.Sync()
		},
	}
	export.Flags().BoolVar(&skipDamaged, "skip-damaged", false, "Export the rest if stored files are missing or damaged, instead of failing")

	load := &cobra.Command{
		Use:   "import <file>",
		Short: "Add an export to a server without app state",
		Long: "Add an export to a server that has no app state yet. If it fails, nothing is imported. " +
			"Use the same version of Combine as for the export.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			total, err := offlineAppState(c).Import(c.Context(), f)
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "imported %d rows and %d files (%s)\n", total.Rows, total.Files, humanize.IBytes(uint64(total.Bytes)))
			return nil
		},
	}

	var remove bool
	cleanup := &cobra.Command{
		Use:   "cleanup",
		Short: "Find stored files that the database does not know",
		Long: "Find stored files that the database does not know, as after restoring the folder from an older backup. " +
			"Without --delete it only counts them.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			n, size, err := offlineAppState(c).Cleanup(c.Context(), remove)
			if err != nil {
				return err
			}
			verb := "found"
			if remove {
				verb = "deleted"
			}
			fmt.Fprintf(c.OutOrStdout(), "%s %d files that the database does not know (%s)\n", verb, n, humanize.IBytes(uint64(size)))
			return nil
		},
	}
	cleanup.Flags().BoolVar(&remove, "delete", false, "Delete the files. Check first that the database is the right one")

	cmd.AddCommand(export, load, cleanup)
	return cmd
}

func offlineAppState(c *cobra.Command) appstate.Offline {
	cfg := config.FromContext(c.Context())
	logger := log.FromContext(c.Context())
	return appstate.Offline{
		OpenStore: func(ctx context.Context) (appstate.Store, error) {
			store, err := database.Open(ctx, cfg.DB.DataSource)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Files:  folder.New(cfg.AppStateDir(), logger),
		Logger: logger,
	}
}
