// Package runtime puts Combine together: the store, the policy, the services, the HTTP
// handlers and the background work. It opens no sockets and handles no signals, so the
// daemon and pkg/embed share it.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundlesync"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	infraauth "github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/cron"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hive"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
	"github.com/Work-Fort/Combine/internal/infra/jobs"
	"github.com/Work-Fort/Combine/internal/infra/policyfile"
	"github.com/Work-Fort/Combine/internal/infra/sshkeys"
	"github.com/Work-Fort/Combine/internal/infra/task"
)

// settingsWatchInterval is how often the server looks for settings changed by
// other processes.
const settingsWatchInterval = 5 * time.Second

// Options are what differs between the daemon and an embedded server.
type Options struct {
	// SyncHooks writes the hooks of all repositories again.
	SyncHooks bool
	// MTLS makes MTLSHandler available.
	MTLS bool
	// MakeAppStateDir creates the folder for app state if it is missing. Otherwise only
	// local mode does, because the folder can be a volume of its own.
	MakeAppStateDir bool
}

// Runtime is a server without listeners. Call Start once and Close at the end, also if
// Start was never called.
type Runtime struct {
	cfg    *config.Config
	logger *log.Logger

	// ctx has everything that the handlers and the SSH and stats servers need. It ends
	// with Close or the context of New.
	ctx    context.Context
	cancel context.CancelFunc

	store       domain.Store
	policies    *policy.Provider
	be          *backend.Backend
	checks      *health.Registry
	sched       *cron.Scheduler
	hiveClient  *hive.Client
	teams       *hive.Syncer
	provisioner *provisioning.Service
	people      *grants.Service
	actions     *workflow.Service

	handler, mtlsHandler http.Handler

	// Close first runs workers, which wait for what runs in the background, and then
	// resources, which close what that used. Each list runs from its end.
	workers, resources []func() error

	closeOnce sync.Once
	closed    chan struct{}
	closeErr  error // set before closed is closed
}

// New opens the store and builds the server of cfg, which must be valid. It can change
// cfg. Everything ends with ctx, but Close is still needed then. If New fails, it
// closes what it opened.
func New(ctx context.Context, cfg *config.Config, logger *log.Logger, opts Options) (*Runtime, error) {
	r := &Runtime{cfg: cfg, logger: logger, closed: make(chan struct{})}
	ctx = log.WithContext(config.WithContext(ctx, cfg), logger)
	r.ctx, r.cancel = context.WithCancel(ctx)
	if err := r.build(opts); err != nil {
		if cerr := r.Close(context.WithoutCancel(ctx)); cerr != nil {
			logger.Warn("closing the server after a failed start failed", "err", cerr)
		}
		return nil, err
	}
	return r, nil
}

// Context returns a context with all services, for the SSH and stats servers.
func (r *Runtime) Context() context.Context { return r.ctx }

// Handler returns all of the HTTP API, with its authentication.
func (r *Runtime) Handler() http.Handler { return r.handler }

// MTLSHandler is the Handler for callers with client certificates, which the listener
// must verify. It is nil without Options.MTLS.
func (r *Runtime) MTLSHandler() http.Handler { return r.mtlsHandler }

// Reload reads the policy again.
func (r *Runtime) Reload() error { return r.policies.Reload() }

func (r *Runtime) build(opts Options) error {
	cfg, logger := r.cfg, r.logger
	if err := cfg.CheckLocalMode(); err != nil {
		return err
	}
	if err := cfg.CheckWebhooks(); err != nil {
		return err
	}
	if err := makeDataDirs(cfg); err != nil {
		return err
	}

	// Open store
	store, err := infra.Open(cfg.DB.DataSource)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	r.store = store
	r.resources = append(r.resources, store.Close)
	ctx := domain.WithStoreContext(r.ctx, store)

	// Before anything else is written, so that a failed import leaves nothing.
	if cfg.LocalMode {
		if err := setUpLocalMode(ctx, cfg, store, logger); err != nil {
			return fmt.Errorf("local mode: %w", err)
		}
	}

	// Ensure each config admin key has a corresponding identity in the DB so
	// that LFS authenticate (which needs a real identity for JWT generation)
	// can resolve it via store.GetIdentityByPublicKey.
	if err := seedAdminKeyIdentities(ctx, cfg, store, logger); err != nil {
		return fmt.Errorf("seed admin key identities: %w", err)
	}

	if err := r.openPolicy(ctx); err != nil {
		return err
	}
	ctx = policy.WithProviderContext(ctx, r.policies)

	// Create backend
	tasks := task.NewManager(ctx)
	ports := corePorts(cfg, store, tasks)
	ports.Policies = r.policies
	be := backend.New(ctx, store, backendConfig(cfg, store, ports, cfg.Upstream.GitHubAPIURL, logger), logger.WithPrefix("backend"))
	r.be = be
	r.workers = append(r.workers, func() error {
		tasks.Wait()
		be.Wait()
		return nil
	})
	ctx = backend.WithContext(ctx, be)
	be.WarmForgeCIStates()
	if err := be.ReportAccessSettings(ctx); err != nil {
		return err
	}
	if err := warnStaticSettings(ctx, cfg, be.Settings(), logger); err != nil {
		return err
	}

	appOwner, err := localAppOwner(ctx, cfg, store, logger)
	if err != nil {
		return fmt.Errorf("local mode: %w", err)
	}
	ctx = appaccess.WithContext(ctx, appaccess.NewAccess(r.policies, store, appOwner))
	warnings, unknown, err := r.policies.Snapshot(ctx).Policy.SuperAdminWarnings(ctx, store)
	if err != nil {
		return fmt.Errorf("check super admins: %w", err)
	}
	for _, msg := range warnings {
		logger.Warn(msg)
	}
	if len(unknown) > 0 {
		logger.Info("super admins that have not signed in yet; only OIDC subjects count, not usernames", "entries", unknown)
	}

	// Sync hooks if requested
	if opts.SyncHooks {
		if err := be.InstallHooks(ctx); err != nil {
			return fmt.Errorf("initialize hooks: %w", err)
		}
	}

	// Cron jobs
	r.sched = cron.NewScheduler(ctx)
	r.workers = append(r.workers, func() error {
		<-r.sched.Stop().Done()
		return nil
	})
	schedules := jobs.NewSchedules(ctx, r.sched)
	schedules.Apply()
	be.Settings().OnChange(schedules.Apply)

	if err := sshkeys.EnsureHostKey(cfg.SSH.KeyPath); err != nil {
		return err
	}
	if err := sshkeys.EnsureClientKey(cfg.SSH.ClientKeyPath); err != nil {
		return err
	}

	// OIDC auth (optional — only enabled when oidc-issuer is configured)
	var oidcValidator domain.TokenValidator
	var oidcIssuer string
	if cfg.OIDC.JWKSURL != "" && cfg.OIDC.Issuer == "" {
		return errors.New("--oidc-jwks-url requires --oidc-issuer, which tokens must match")
	}
	if cfg.OIDC.Issuer != "" {
		provider, err := infraauth.NewOIDCProvider(ctx, infraauth.OIDCConfig{
			Issuer:      cfg.OIDC.Issuer,
			JWKSURL:     cfg.OIDC.JWKSURL,
			ClientID:    cfg.OIDC.ClientID,
			Audiences:   cfg.OIDC.Audiences,
			GroupsClaim: cfg.OIDC.GroupsClaim,
			CACertPath:  cfg.OIDC.CACert,
			CacheFile:   cfg.OIDC.JWKSCacheFile,
		})
		if err != nil {
			return fmt.Errorf("init oidc auth: %w", err)
		}
		oidcValidator, oidcIssuer = provider, provider.Issuer()
	}
	mainAuth := web.NewHTTPAuth(web.HTTPAuthOptions{
		OIDCValidator: oidcValidator,
		Store:         store,
	})
	r.resources = append(r.resources, func() error { mainAuth.Close(); return nil })

	// GET /v1/health checks; Start registers those of the background tasks.
	r.checks = health.NewRegistry()
	ctx = health.WithContext(ctx, r.checks)

	creds, stopCredentials := startCredentials(ctx, cfg, store, r.checks, logger.WithPrefix("credentials"))
	r.workers = append(r.workers, func() error { stopCredentials(); return nil })

	if cfg.AppStateEnabled {
		if cfg.LocalMode || opts.MakeAppStateDir {
			if err := os.Mkdir(cfg.AppStateDir(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("create the app state folder: %w", err)
			}
		}
		stateCtx, state, err := startAppState(ctx, cfg, be.Bundles(), be.Settings(), userNames{store}, be.StorageUsage(), r.checks, logger.WithPrefix("app-state"))
		if err != nil {
			return fmt.Errorf("start app state: %w", err)
		}
		r.workers = append(r.workers, state.Close)
		ctx = stateCtx
	}

	if ctx, err = r.addServices(ctx, creds, oidcIssuer); err != nil {
		return err
	}

	r.ctx = ctx
	r.handler = web.NewRouter(ctx, mainAuth)
	if opts.MTLS {
		mtlsAuth := web.NewHTTPAuth(web.HTTPAuthOptions{
			Store:         store,
			MTLSOnly:      true,
			MTLSSANSuffix: cfg.MTLS.SANSuffix,
		})
		r.resources = append(r.resources, func() error { mtlsAuth.Close(); return nil })
		r.mtlsHandler = web.NewMTLSHandler(ctx, mtlsAuth)
	}
	return nil
}

// makeDataDirs creates the folders in the data path, and an example of a hook if there
// is none.
func makeDataDirs(cfg *config.Config) error {
	for _, dir := range []string{
		cfg.DataPath,
		filepath.Join(cfg.DataPath, "repos"),
		filepath.Join(cfg.DataPath, "log"),
		filepath.Join(cfg.DataPath, "hooks"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}
	hookSample := filepath.Join(cfg.DataPath, "hooks", "update.sample")
	if _, err := os.Stat(hookSample); os.IsNotExist(err) {
		os.WriteFile(hookSample, []byte(updateHookExample), 0o744) //nolint: errcheck,gosec
	}
	return nil
}

// openPolicy sets up the authorization policy: database revisions are authoritative;
// the HuJSON policy file is only a fallback until one is imported.
func (r *Runtime) openPolicy(ctx context.Context) error {
	cfg, store, logger := r.cfg, r.store, r.logger
	latest, err := store.GetLatestPolicyRevisionNumber(ctx)
	if err != nil {
		return fmt.Errorf("read policy revision: %w", err)
	}
	var reloader *policy.Reloader
	switch {
	case cfg.PolicyFile != "" && latest > 0:
		logger.Warn("--policy-file is deprecated and ignored: the database holds a policy", "revision", latest)
	case cfg.PolicyFile != "":
		logger.Warn("--policy-file is deprecated: import it with `combine policy import`", "path", cfg.PolicyFile)
		file, err := policyfile.Watch(cfg.PolicyFile, 0)
		if err != nil {
			return fmt.Errorf("init policy reloader: %w", err)
		}
		if reloader, err = policy.NewReloader(ctx, file); err != nil {
			return fmt.Errorf("init policy reloader: %w", err)
		}
		r.resources = append(r.resources, func() error { reloader.Close(); return nil })
	}
	if len(cfg.BootstrapAdmins) > 0 {
		logger.Warn("--bootstrap-admin is deprecated: use --bootstrap-super-admin for human operators and policy rules for everyone else", "principals", cfg.BootstrapAdmins)
	}
	if len(cfg.BootstrapSuperAdmins) > 0 {
		logger.Info("bootstrap super admins configured", "principals", cfg.BootstrapSuperAdmins)
		if cfg.OIDC.Issuer == "" {
			logger.Warn("--bootstrap-super-admin has no effect without --oidc-issuer: only an OIDC sign-in proves a caller is a person")
		}
	}
	r.policies = policy.NewProvider(store, reloader, policyBootstrap(cfg, ProjectLeads(cfg, store))).WithLookup(peopleLookup(store))
	return nil
}

// addServices adds to ctx what services and people do through the API beyond the
// backend.
func (r *Runtime) addServices(ctx context.Context, creds *credentials.Service, oidcIssuer string) (context.Context, error) {
	cfg, store, be, logger := r.cfg, r.store, r.be, r.logger

	// Calls that a service makes on behalf of someone else. They need Hive's teams,
	// which Start begins to sync.
	delegationCfg := delegation.Config{Policies: r.policies, Store: store, Issuer: oidcIssuer, Leads: ProjectLeads(cfg, store)}
	if cfg.Hive.URL != "" {
		var err error
		if r.hiveClient, err = hive.NewClient(hiveConfig(cfg)); err != nil {
			return ctx, fmt.Errorf("configure hive team sync: %w", err)
		}
		r.teams = hive.NewSyncer(r.hiveClient, store, logger.WithPrefix("hive-teams"))
		delegationCfg.Refresh, delegationCfg.History = r.teams.Refresh, r.teams
	}
	gate := delegation.NewGate(delegationCfg)
	ctx = delegation.WithContext(ctx, gate)
	ctx = delegation.WithSetupGrants(ctx, delegation.NewSetupGrants(delegation.SetupGrantsConfig{
		Policies: r.policies, Store: store, History: delegationCfg.History,
	}))
	r.people = newGrants(cfg, store, creds, gate, be, oidcIssuer, logger.WithPrefix("grants"))
	be.SetGrants(r.people)
	ctx = grants.WithContext(ctx, r.people)
	files := repoFiles(cfg)
	r.provisioner = provisioning.New(provisioning.Config{
		Gate: gate, Store: store, Files: files, Imports: imports(files, be, creds), Hooks: webhooks(cfg, store), Forget: be.Forget,
		Grants: r.people, CheckSync: backend.ValidateUpstreamSync,
		RefFormat: func(ctx context.Context) (string, error) {
			return be.Settings().Usable(ctx, domain.SettingGitRefFormat)
		},
	})
	if err := r.provisioner.Recover(ctx); err != nil {
		// Repeating the calls that were cut off tries it again.
		logger.Error("cannot undo what was left of calls that were cut off", "err", err)
	}
	ctx = provisioning.WithContext(ctx, r.provisioner)
	var err error
	if r.actions, err = newWorkflowActions(ctx, store, gate, r.people, be); err != nil {
		return ctx, fmt.Errorf("read the open workflow actions: %w", err)
	}
	r.workers = append(r.workers, func() error { r.actions.Close(); return nil })
	ctx = workflow.WithContext(ctx, r.actions)
	builds, err := newReceipts(cfg, store)
	if err != nil {
		return ctx, err
	}
	ctx = receipts.WithContext(ctx, builds)
	moves, err := newTransfers(cfg, store, be)
	if err != nil {
		return ctx, err
	}
	if err := moves.Recover(ctx); err != nil {
		logger.Error("cannot remove what was left of transfers that were cut off", "err", err)
	}
	ctx = transfers.WithContext(ctx, moves)
	ctx = revisions.WithContext(ctx, revisions.New(revisions.Config{
		Repos: store, Git: git.Revisions{Repos: git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))},
		Authorize: web.RevisionAccess, Limits: domain.DefaultRevisionLimits(),
	}))
	return provisioning.WithPushes(ctx, newPushes(cfg, store, func(ctx context.Context) (*policy.Policy, error) {
		return r.policies.Snapshot(ctx).Policy, nil
	})), nil
}

// Start starts the work in the background. It must not be called after Close.
func (r *Runtime) Start() {
	set := r.be.Settings()

	// Upstream event poller. Idle unless a repository enables upstream_events.
	if poller, err := r.be.NewUpstreamPoller(); err != nil {
		r.logger.Warn("upstream event polling unavailable", "err", err)
	} else {
		set.OnChange(poller.Wake)
		r.checks.Register("upstream-poller", poller.HealthCheck)
		r.run(poller.Run)
	}

	// Hive team sync. Off until a Hive URL is configured.
	if r.teams != nil {
		set.OnChange(r.teams.Wake)
		r.checks.Register("hive-sync", r.teams.HealthCheck)
		bundles := bundlesync.New(r.hiveClient, r.store, r.logger.WithPrefix("hive-bundles"))
		set.OnChange(bundles.Wake)
		r.checks.Register("hive-bundles", bundles.HealthCheck)
		r.run(r.teams.Run)
		r.run(bundles.Run)
	}

	// Drops abandoned web bundle uploads.
	r.run(r.be.Bundles().Run)
	// Imports in the background, also those that the last stop cut off.
	r.run(r.provisioner.RunImports)
	// Ends the access to forges that is over.
	r.run(r.people.Watch)
	r.run(r.actions.Watch)
	// Changes through the API apply at once; this catches those made by other
	// processes.
	r.run(func(ctx context.Context) { set.Watch(ctx, settingsWatchInterval) })

	r.sched.Start()
	context.AfterFunc(r.ctx, func() { r.sched.Stop() })
}

// run runs fn in the background until the server closes.
func (r *Runtime) run(fn func(context.Context)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(r.ctx)
	}()
	r.workers = append(r.workers, func() error { <-done; return nil })
}

// Close stops all work in the background, waits for it, and then closes what it used.
// Stop serving the handlers first. If ctx ends before that is done, Close returns its
// error and the rest goes on in the same order. Further calls wait too, and return the
// same result.
func (r *Runtime) Close(ctx context.Context) error {
	r.closeOnce.Do(func() {
		r.cancel()
		go func() {
			defer close(r.closed)
			var errs []error
			for _, list := range [][]func() error{r.workers, r.resources} {
				for i := len(list) - 1; i >= 0; i-- {
					errs = append(errs, list[i]())
				}
			}
			r.closeErr = errors.Join(errs...)
		}()
	})
	select {
	case <-r.closed:
		return r.closeErr
	default:
	}
	select {
	case <-r.closed:
		return r.closeErr
	case <-ctx.Done():
		return fmt.Errorf("the server is still closing: %w", context.Cause(ctx))
	}
}
