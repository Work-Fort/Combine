package cmd

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/ssh"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundlesync"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/app/localseed"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	infraauth "github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/cron"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hive"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
	"github.com/Work-Fort/Combine/internal/infra/jobs"
	"github.com/Work-Fort/Combine/internal/infra/policyfile"
	"github.com/Work-Fort/Combine/internal/infra/seedfile"
	sshsrv "github.com/Work-Fort/Combine/internal/infra/ssh"
	"github.com/Work-Fort/Combine/internal/infra/sshkeys"
	"github.com/Work-Fort/Combine/internal/infra/stats"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// settingsWatchInterval is how often the daemon looks for settings changed by
// other processes.
const settingsWatchInterval = 5 * time.Second

func addDaemonFlags(cmd *cobra.Command, syncHooksFlag *bool) {
	cmd.Flags().BoolVar(syncHooksFlag, "sync-hooks", false, "Synchronize hooks for all repositories before starting")
	cmd.Flags().String("oidc-issuer", "", "OIDC issuer URL")
	cmd.Flags().String("oidc-jwks-url", "", "Fetch the OIDC signing keys from this URL and never contact the issuer. Tokens must still match --oidc-issuer exactly")
	cmd.Flags().String("oidc-client-id", "", "Primary OIDC client ID / audience")
	cmd.Flags().StringSlice("oidc-audiences", nil, "Additional accepted OIDC JWT audiences")
	cmd.Flags().String("oidc-groups-claim", "groups", "OIDC JWT claim carrying group names")
	cmd.Flags().String("oidc-ca-cert", "", "Path to custom CA PEM bundle for OIDC discovery/JWKS")
	cmd.Flags().String("jwks-cache-file", "", "Path to disk-cached OIDC discovery/JWKS JSON (0600)")
	cmd.Flags().String("mtls-addr", "", "Listen address for dedicated TLS 1.3 mTLS server (e.g. :23234)")
	cmd.Flags().String("mtls-cert", "", "Server TLS certificate PEM path for mTLS listener")
	cmd.Flags().String("mtls-key", "", "Server TLS private key PEM path for mTLS listener")
	cmd.Flags().String("mtls-client-ca", "", "Client CA PEM bundle path for mTLS listener")
	cmd.Flags().String("mtls-san-suffix", "", "DNS SAN suffix for mTLS client identity extraction (falls back to CN)")
	cmd.Flags().String("mtls-public-url", "", "Base URL at which clients reach the mTLS listener, such as https://combine:23234. Links in responses to mTLS requests, such as Git LFS transfer links, use it")
	cmd.Flags().String("hive-url", "", "Hive base URL (https) to sync teams from. Team grants are off without it")
	cmd.Flags().String("hive-cert", "", "Client certificate PEM path for Hive")
	cmd.Flags().String("hive-key", "", "Client private key PEM path for Hive")
	cmd.Flags().String("hive-ca-cert", "", "Optional CA PEM bundle path for verifying Hive")
	cmd.Flags().StringSlice("nexus-authority", nil, "Trusted Nexus that runs builds, as NAME=URL. NAME is its lasting identity: a DNS name that its certificate must have, whatever host the https URL has. Can be given several times")
	cmd.Flags().String("nexus-cert", "", "Client certificate PEM path for Nexus")
	cmd.Flags().String("nexus-key", "", "Client private key PEM path for Nexus")
	cmd.Flags().String("nexus-ca-cert", "", "Optional CA PEM bundle path for verifying Nexus")
	cmd.Flags().StringSlice("factory", nil, "Factory container registry, as FACTORY_ID=URL (https). It gets the OIDC tokens of callers, to decide what they may see, so it must accept Combine's audience. Can be given several times")
	cmd.Flags().String("transfer-fort-id", "", "Lasting ID of this Fort for exact-revision transfers with other Forts, which are off without it")
	cmd.Flags().StringSlice("transfer-source", nil, "Combine of another Fort to import revisions from, as FORT_ID=URL (https). Can be given several times")
	cmd.Flags().StringSlice("transfer-source-identity", nil, "Who this Combine is at a source, as FORT_ID=NAME: the peer_principal of its offers. Every source needs one. Can be given several times")
	cmd.Flags().StringSlice("transfer-recipient", nil, "Fort that revisions may be offered to, as FORT_ID=NAME. NAME is the identity of its Combine here, such as the name in its client certificate. Can be given several times")
	cmd.Flags().String("transfer-cert", "", "Client certificate PEM path for the sources")
	cmd.Flags().String("transfer-key", "", "Client private key PEM path for the sources")
	cmd.Flags().String("transfer-ca-cert", "", "Optional CA PEM bundle path for verifying the sources")
	cmd.Flags().String("factory-ca-cert", "", "Optional CA PEM bundle path for verifying Factory")
	cmd.Flags().StringSlice("http-internal-urls", nil, "Further base URLs at which clients reach this server, such as http://combine:23232. Git LFS requests sent to one get links to it instead of the public URL")
	cmd.Flags().String("ssh-user-ca", "", "Path to OpenSSH user CA public keys file")
	cmd.Flags().String("allow-keyless", "", "Accept Git over HTTP without credentials and SSH without a key (true or false). Without it the database value applies, or else true")
	cmd.Flags().String("anon-access", "", "Access without an account to public and not yet existing repositories while no policy is active (no-access, read-only, read-write or admin-access). Without it the database value applies, or else read-only")
	cmd.Flags().String("policy-file", "", "Deprecated: HuJSON permission policy file, used only while the database has no policy")
	cmd.Flags().StringSlice("bootstrap-admin", nil, "Deprecated: principals (subject or username) that always hold every capability, including policy:admin. Use --bootstrap-super-admin for human operators and policy rules for everyone else")
	cmd.Flags().StringSlice("bootstrap-super-admin", nil, "OIDC subjects of people who are always super admins; usernames do not count. Ignored for agents, services, API keys and SSH credentials")
	cmd.Flags().Bool("local-mode", false, "Local WorkFort mode: import the seed file on the first start, apply updates from it later, and refuse to run without a policy")
	cmd.Flags().String("seed-file", "", "Seed file that --local-mode imports on the first start (default "+localseed.DefaultPath+")")
	cmd.Flags().String("credentials-key-file", "", "File with the keys that encrypt the forge tokens people give, one VERSION:KEY per line, outside the data directory. In local mode it is made in the state directory")
	cmd.Flags().String("credentials-mark-file", "", "File with the freshness mark of these tokens, on storage that no backup brings back. In local mode it is made in the state directory")
	cmd.Flags().Bool("app-state-enabled", false, "Keep what hosted web apps store for each user, served at /combine/v1/app-state. The folder app-state in the data path must exist. In local mode this is on by default and the folder is created")
	cmd.Flags().String("git-ref-format", "reftable", "Deprecated: use `combine settings set git_ref_format`. Git ref storage format for new and imported repositories (reftable or files)")
	cmd.Flags().String("git-maintenance-schedule", "@every 1h", "Deprecated: use `combine settings set git_maintenance_schedule`. Cron schedule for background git maintenance (set to disabled to skip)")
	cmd.Flags().Int("git-maintenance-workers", 2, "Deprecated: use `combine settings set git_maintenance_workers`. Maximum concurrent workers for background git maintenance")
	cmd.Flags().String("upstream-sync-schedule", "@every 10m", "Deprecated: use `combine settings set upstream_sync_schedule`. Cron schedule for background inbound sync of repositories whose sync mode is auto (set to disabled to skip)")
	cmd.Flags().String("upstream-token-dir", "", "Directory that the files of the upstream_token_files setting must be in (default: secrets in the data path). Only a startup option, so that nobody can widen it at runtime")
	cmd.Flags().StringSlice("upstream-allowed-hosts", []string{"github.com"}, "Allowlisted upstream hostnames permitted for sync and credential injection")
	cmd.Flags().Bool("upstream-allow-private", false, "Allow loopback, link-local, RFC1918, and CGNAT upstream URLs")
	cmd.Flags().String("upstream-ca-cert", "", "Optional CA PEM bundle to trust for HTTPS upstreams, in addition to the system's certificates")
}

// NewDaemonCmd creates the daemon command.
func NewDaemonCmd() *cobra.Command {
	var syncHooksFlag bool

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Start the Combine daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDaemon(cmd.Context(), syncHooksFlag)
		},
	}
	addDaemonFlags(cmd, &syncHooksFlag)
	return cmd
}

// NewServeCmd creates the serve command (alias for daemon, backward compat).
func NewServeCmd() *cobra.Command {
	var syncHooksFlag bool

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the server (alias for daemon)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDaemon(cmd.Context(), syncHooksFlag)
		},
	}
	addDaemonFlags(cmd, &syncHooksFlag)
	return cmd
}

func runDaemon(ctx context.Context, syncHooksFlag bool) error {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx)
	if logger == nil {
		logger = log.Default()
	}

	if err := cfg.CheckLocalMode(); err != nil {
		return err
	}
	if err := cfg.CheckWebhooks(); err != nil {
		return err
	}

	// Ensure data directories exist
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

	// Generate update hook example if hooks dir is new
	hookSample := filepath.Join(cfg.DataPath, "hooks", "update.sample")
	if _, err := os.Stat(hookSample); os.IsNotExist(err) {
		os.WriteFile(hookSample, []byte(updateHookExample), 0o744) //nolint: errcheck,gosec
	}

	// Open store
	store, err := infra.Open(cfg.DB.DataSource)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer store.Close()

	ctx = domain.WithStoreContext(ctx, store)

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

	// Authorization policy: database revisions are authoritative; the
	// HuJSON policy-file is only a fallback until one is imported.
	latestPolicy, err := store.GetLatestPolicyRevisionNumber(ctx)
	if err != nil {
		return fmt.Errorf("read policy revision: %w", err)
	}
	var policyFileReloader *policy.Reloader
	switch {
	case cfg.PolicyFile != "" && latestPolicy > 0:
		logger.Warn("--policy-file is deprecated and ignored: the database holds a policy", "revision", latestPolicy)
	case cfg.PolicyFile != "":
		logger.Warn("--policy-file is deprecated: import it with `combine policy import`", "path", cfg.PolicyFile)
		file, ferr := policyfile.Watch(cfg.PolicyFile, 0)
		if ferr != nil {
			return fmt.Errorf("init policy reloader: %w", ferr)
		}
		policyFileReloader, err = policy.NewReloader(ctx, file)
		if err != nil {
			return fmt.Errorf("init policy reloader: %w", err)
		}
		defer policyFileReloader.Close()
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
	policyProvider := policy.NewProvider(store, policyFileReloader, policyBootstrap(cfg, ProjectLeads(cfg, store))).WithLookup(peopleLookup(store))
	ctx = policy.WithProviderContext(ctx, policyProvider)

	// Create backend
	ports := corePorts(ctx, cfg, store)
	ports.Policies = policyProvider
	beCfg := backend.BackendConfig{
		AdminKeys:            cfg.AdminKeys(),
		Settings:             settings.New(store, cfg.StaticSettings, logger.WithPrefix("settings")).WithUpstreamTokenDir(cfg.Upstream.TokenDir, tokenfile.Reader{}),
		Access:               cfg.Access,
		UpstreamAllowedHosts: cfg.Upstream.AllowedHosts,
		UpstreamAllowPrivate: cfg.Upstream.AllowPrivate,
		UpstreamCACert:       cfg.Upstream.CACert,
		LocalMode:            cfg.LocalMode,
		ServiceURLs:          cfg.ServiceURLs(),
		ForgeAdapters:        forgeAdapters(cfg.Upstream.GitHubAPIURL),
		Ports:                ports,
	}
	be := backend.New(ctx, store, beCfg, logger.WithPrefix("backend"))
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
	ctx = appaccess.WithContext(ctx, appaccess.NewAccess(policyProvider, store, appOwner))
	warnings, unknown, err := policyProvider.Snapshot(ctx).Policy.SuperAdminWarnings(ctx, store)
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
	if syncHooksFlag {
		if err := be.InstallHooks(ctx); err != nil {
			return fmt.Errorf("initialize hooks: %w", err)
		}
	}

	// Cron jobs
	sched := cron.NewScheduler(ctx)
	schedules := jobs.NewSchedules(ctx, sched)
	schedules.Apply()
	be.Settings().OnChange(schedules.Apply)

	// Create SSH server
	var userCAs domain.SSHUserCAs
	if cfg.SSH.UserCA != "" {
		if userCAs, err = sshkeys.NewUserCAs(cfg.SSH.UserCA); err != nil {
			return fmt.Errorf("create ssh server: load ssh user CA: %w", err)
		}
	}
	sshServer, err := sshsrv.NewSSHServer(ctx, userCAs)
	if err != nil {
		return fmt.Errorf("create ssh server: %w", err)
	}
	if err := sshkeys.EnsureClientKey(cfg.SSH.ClientKeyPath); err != nil {
		return fmt.Errorf("create ssh server: %w", err)
	}

	// OIDC auth (optional — only enabled when oidc-issuer is configured)
	var oidcValidator domain.TokenValidator
	var oidcIssuer string
	if cfg.OIDC.JWKSURL != "" && cfg.OIDC.Issuer == "" {
		return errors.New("--oidc-jwks-url requires --oidc-issuer, which tokens must match")
	}
	if cfg.OIDC.Issuer != "" {
		provider, oidcErr := infraauth.NewOIDCProvider(ctx, infraauth.OIDCConfig{
			Issuer:      cfg.OIDC.Issuer,
			JWKSURL:     cfg.OIDC.JWKSURL,
			ClientID:    cfg.OIDC.ClientID,
			Audiences:   cfg.OIDC.Audiences,
			GroupsClaim: cfg.OIDC.GroupsClaim,
			CACertPath:  cfg.OIDC.CACert,
			CacheFile:   cfg.OIDC.JWKSCacheFile,
		})
		if oidcErr != nil {
			return fmt.Errorf("init oidc auth: %w", oidcErr)
		}
		oidcValidator, oidcIssuer = provider, provider.Issuer()
	}

	// GET /v1/health checks; the background tasks below register theirs.
	healthChecks := health.NewRegistry()
	ctx = health.WithContext(ctx, healthChecks)

	creds, stopCredentials := startCredentials(ctx, cfg, store, healthChecks, logger.WithPrefix("credentials"))
	defer stopCredentials()

	if cfg.AppStateEnabled {
		if cfg.LocalMode {
			if err := os.Mkdir(cfg.AppStateDir(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("create the app state folder: %w", err)
			}
		}
		stateCtx, state, err := startAppState(ctx, cfg, be.Bundles(), be.Settings(), userNames{store}, be.StorageUsage(), healthChecks, logger.WithPrefix("app-state"))
		if err != nil {
			return fmt.Errorf("start app state: %w", err)
		}
		defer state.Close() //nolint: errcheck
		ctx = stateCtx
	}

	// Calls that a service makes on behalf of someone else. They need Hive's teams,
	// which are synced further below.
	delegationCfg := delegation.Config{Policies: policyProvider, Store: store, Issuer: oidcIssuer, Leads: ProjectLeads(cfg, store)}
	var hiveClient *hive.Client
	var syncer *hive.Syncer
	if cfg.Hive.URL != "" {
		hiveClient, err = hive.NewClient(hiveConfig(cfg))
		if err != nil {
			return fmt.Errorf("configure hive team sync: %w", err)
		}
		syncer = hive.NewSyncer(hiveClient, store, logger.WithPrefix("hive-teams"))
		delegationCfg.Refresh, delegationCfg.History = syncer.Refresh, syncer
	}
	gate := delegation.NewGate(delegationCfg)
	ctx = delegation.WithContext(ctx, gate)
	ctx = delegation.WithSetupGrants(ctx, delegation.NewSetupGrants(delegation.SetupGrantsConfig{
		Policies: policyProvider, Store: store, History: delegationCfg.History,
	}))
	people := newGrants(cfg, store, creds, gate, be, oidcIssuer, logger.WithPrefix("grants"))
	be.SetGrants(people)
	ctx = grants.WithContext(ctx, people)
	files := repoFiles(cfg)
	provisioner := provisioning.New(provisioning.Config{
		Gate: gate, Store: store, Files: files, Imports: imports(files, be, creds), Hooks: webhooks(cfg, store), Forget: be.Forget,
		Grants: people, CheckSync: backend.ValidateUpstreamSync,
		RefFormat: func(ctx context.Context) (string, error) {
			return be.Settings().Usable(ctx, domain.SettingGitRefFormat)
		},
	})
	if err := provisioner.Recover(ctx); err != nil {
		// Repeating the calls that were cut off tries it again.
		logger.Error("cannot undo what was left of calls that were cut off", "err", err)
	}
	ctx = provisioning.WithContext(ctx, provisioner)
	actions, watchActions, err := newWorkflowActions(ctx, store, gate, people, be)
	if err != nil {
		return fmt.Errorf("read the open workflow actions: %w", err)
	}
	ctx = workflow.WithContext(ctx, actions)
	builds, err := newReceipts(cfg, store)
	if err != nil {
		return err
	}
	ctx = receipts.WithContext(ctx, builds)
	moves, err := newTransfers(cfg, store, be)
	if err != nil {
		return err
	}
	if err := moves.Recover(ctx); err != nil {
		logger.Error("cannot remove what was left of transfers that were cut off", "err", err)
	}
	ctx = transfers.WithContext(ctx, moves)
	ctx = revisions.WithContext(ctx, revisions.New(revisions.Config{
		Repos: store, Git: git.Revisions{Repos: git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))},
		Authorize: web.RevisionAccess, Limits: domain.DefaultRevisionLimits(),
	}))
	ctx = provisioning.WithPushes(ctx, newPushes(cfg, store, func(ctx context.Context) (*policy.Policy, error) {
		return policyProvider.Snapshot(ctx).Policy, nil
	}))

	mainAuth := web.NewHTTPAuth(web.HTTPAuthOptions{
		OIDCValidator: oidcValidator,
		Store:         store,
	})
	defer mainAuth.Close()

	// Create HTTP server
	httpServer, err := web.NewHTTPServer(ctx, mainAuth)
	if err != nil {
		return fmt.Errorf("create http server: %w", err)
	}

	// Dedicated TLS 1.3 mTLS server (optional — enabled when mtls-addr is configured)
	var mtlsReloader *infraauth.MTLSReloader
	var mtlsServer *web.HTTPServer
	if cfg.MTLS.Addr != "" {
		mtlsReloader, err = infraauth.NewMTLSReloader(infraauth.MTLSConfig{
			Addr:         cfg.MTLS.Addr,
			CertFile:     cfg.MTLS.Cert,
			KeyFile:      cfg.MTLS.Key,
			ClientCAFile: cfg.MTLS.ClientCA,
			SANSuffix:    cfg.MTLS.SANSuffix,
		})
		if err != nil {
			return fmt.Errorf("init mtls reloader: %w", err)
		}
		mtlsAuth := web.NewHTTPAuth(web.HTTPAuthOptions{
			Store:         store,
			MTLSOnly:      true,
			MTLSSANSuffix: cfg.MTLS.SANSuffix,
		})
		mtlsServer, err = web.NewMTLSServer(ctx, cfg.MTLS.Addr, mtlsReloader.TLSConfig(), mtlsAuth)
		if err != nil {
			return fmt.Errorf("create mtls server: %w", err)
		}
	}

	// Create Stats server
	statsServer, err := stats.NewStatsServer(ctx)
	if err != nil {
		return fmt.Errorf("create stats server: %w", err)
	}

	// TLS cert reloader
	var certReloader *CertReloader
	if cfg.HTTP.TLSKeyPath != "" && cfg.HTTP.TLSCertPath != "" {
		certReloader, err = NewCertReloader(cfg.HTTP.TLSCertPath, cfg.HTTP.TLSKeyPath, logger)
		if err != nil {
			return fmt.Errorf("create cert reloader: %w", err)
		}
		httpServer.SetTLSConfig(&tls.Config{
			GetCertificate: certReloader.GetCertificateFunc(),
		})
	}

	// Test run stop endpoint
	if cfg.TestRun {
		h := httpServer.Server.Handler
		done := make(chan struct{})
		var doneOnce sync.Once
		httpServer.Server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__stop" && r.Method == http.MethodHead {
				doneOnce.Do(func() { close(done) })
				return
			}
			h.ServeHTTP(w, r)
		})
		// Monitor the done channel to initiate shutdown
		go func() {
			<-done
			syscall.Kill(syscall.Getpid(), syscall.SIGTERM) //nolint: errcheck
		}()
	}

	// Upstream event poller. Idle unless a repository enables upstream_events.
	if poller, err := be.NewUpstreamPoller(); err != nil {
		logger.Warn("upstream event polling unavailable", "err", err)
	} else {
		be.Settings().OnChange(poller.Wake)
		healthChecks.Register("upstream-poller", poller.HealthCheck)
		pollerCtx, stopPoller := context.WithCancel(ctx)
		pollerDone := make(chan struct{})
		go func() {
			defer close(pollerDone)
			poller.Run(pollerCtx)
		}()
		// Runs before the store closes.
		defer func() {
			stopPoller()
			<-pollerDone
		}()
	}

	// Hive team sync. Off until a Hive URL is configured.
	if syncer != nil {
		be.Settings().OnChange(syncer.Wake)
		healthChecks.Register("hive-sync", syncer.HealthCheck)
		bundleSyncer := bundlesync.New(hiveClient, store, logger.WithPrefix("hive-bundles"))
		be.Settings().OnChange(bundleSyncer.Wake)
		healthChecks.Register("hive-bundles", bundleSyncer.HealthCheck)
		syncCtx, stopSync := context.WithCancel(ctx)
		var syncs sync.WaitGroup
		syncs.Go(func() { syncer.Run(syncCtx) })
		syncs.Go(func() { bundleSyncer.Run(syncCtx) })
		// Runs before the store closes.
		defer func() {
			stopSync()
			syncs.Wait()
		}()
	}

	// Drops abandoned web bundle uploads.
	bundlesCtx, stopBundles := context.WithCancel(ctx)
	bundlesDone := make(chan struct{})
	go func() {
		defer close(bundlesDone)
		be.Bundles().Run(bundlesCtx)
	}()
	// Runs before the store closes.
	defer func() {
		stopBundles()
		<-bundlesDone
	}()

	// Imports in the background, also those that the last stop cut off.
	importsCtx, stopImports := context.WithCancel(ctx)
	importsDone := make(chan struct{})
	go func() {
		defer close(importsDone)
		provisioner.RunImports(importsCtx)
	}()
	// Runs before the store closes.
	defer func() {
		stopImports()
		<-importsDone
	}()

	// Runs before the store and the credentials close.
	defer watchGrants(ctx, people)()
	defer watchActions()()

	// Changes through the API apply at once; this catches those made by other
	// processes.
	watchCtx, stopWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		be.Settings().Watch(watchCtx, settingsWatchInterval)
	}()
	// Runs before the store closes.
	defer func() {
		stopWatch()
		<-watchDone
	}()

	// Start servers
	lch := make(chan error, 1)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go func() {
		errg, _ := errgroup.WithContext(ctx)

		if cfg.SSH.Enabled {
			errg.Go(func() error {
				logger.Print("Starting SSH server", "addr", cfg.SSH.ListenAddr)
				if err := sshServer.ListenAndServe(); !errors.Is(err, ssh.ErrServerClosed) {
					return err
				}
				return nil
			})
		}

		if cfg.HTTP.Enabled {
			errg.Go(func() error {
				logger.Print("Starting HTTP server", "addr", cfg.HTTP.ListenAddr)
				if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			})
		}

		if mtlsServer != nil {
			errg.Go(func() error {
				logger.Print("Starting mTLS server", "addr", cfg.MTLS.Addr)
				if err := mtlsServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			})
		}

		if cfg.Stats.Enabled {
			errg.Go(func() error {
				logger.Print("Starting Stats server", "addr", cfg.Stats.ListenAddr)
				if err := statsServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			})
		}

		errg.Go(func() error {
			sched.Start()
			return nil
		})

		lch <- errg.Wait()
	}()

	for {
		select {
		case err := <-lch:
			if err != nil {
				return fmt.Errorf("server error: %w", err)
			}
		case sig := <-sigCh:
			if sig == syscall.SIGHUP {
				logger.Info("received SIGHUP, reloading TLS certificates if enabled")
				if certReloader != nil {
					if err := certReloader.Reload(); err != nil {
						logger.Error("failed to reload TLS certificates", "err", err)
					}
				}
				if mtlsReloader != nil {
					if err := mtlsReloader.Reload(); err != nil {
						logger.Error("failed to reload mTLS certificates", "err", err)
					}
				}
				if err := policyProvider.Reload(); err != nil {
					logger.Error("failed to reload policy", "err", err)
				}
				continue
			}
			logger.Info("received signal, shutting down", "signal", sig)
		}
		break
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var shutdownGroup errgroup.Group
	shutdownGroup.Go(func() error { return httpServer.Shutdown(shutdownCtx) })
	if mtlsServer != nil {
		shutdownGroup.Go(func() error { return mtlsServer.Shutdown(shutdownCtx) })
	}
	shutdownGroup.Go(func() error { return sshServer.Shutdown(shutdownCtx) })
	shutdownGroup.Go(func() error { return statsServer.Shutdown(shutdownCtx) })
	shutdownGroup.Go(func() error {
		sched.Stop()
		return nil
	})

	return shutdownGroup.Wait()
}

// setUpLocalMode imports the seed on the first start, then fills in the sign-in
// values in cfg that were not given explicitly.
func setUpLocalMode(ctx context.Context, cfg *config.Config, store domain.Store, logger *log.Logger) error {
	path := cfg.SeedFile
	if path == "" {
		path = localseed.DefaultPath
	}
	if err := localseed.Apply(ctx, store, seedfile.File(path), logger); err != nil {
		return err
	}
	saved, err := domain.LoadLocalOIDC(ctx, store)
	if err != nil {
		return err
	}
	oidc := &cfg.OIDC
	if oidc.Issuer == "" {
		oidc.Issuer = saved.Issuer
	}
	if oidc.JWKSURL == "" {
		oidc.JWKSURL = saved.JWKSURL
	}
	if oidc.ClientID == "" && len(oidc.Audiences) == 0 && saved.Audience != "" {
		oidc.Audiences = []string{saved.Audience}
	}
	if oidc.Issuer == "" || oidc.JWKSURL == "" || (oidc.ClientID == "" && len(oidc.Audiences) == 0) {
		return errors.New("an OIDC issuer, key URL and audience are required, from --oidc-issuer, --oidc-jwks-url and --oidc-audiences or the seed")
	}
	return nil
}

// localAppOwner returns the OIDC subject of the person who may open every app:
// the owner of a local server without a Hive, which has no teams. It is empty
// anywhere else, where only teams count and a missing Hive opens nothing.
func localAppOwner(ctx context.Context, cfg *config.Config, store domain.PolicyStore, logger *log.Logger) (string, error) {
	if !cfg.LocalMode || cfg.Hive.URL != "" {
		return "", nil
	}
	owner, err := localseed.Owner(ctx, store)
	if err == nil && owner == "" {
		logger.Warn("nobody can open apps: the policy did not come from a seed file, and --hive-url is not set")
	}
	return owner, err
}

// warnStaticSettings warns about startup values of settings that live in the
// database.
func warnStaticSettings(ctx context.Context, cfg *config.Config, s *settings.Service, logger *log.Logger) error {
	for _, key := range slices.Sorted(maps.Keys(cfg.StaticSettings)) {
		static := cfg.StaticSettings[key]
		if static.Source == domain.SettingFromDefault {
			continue
		}
		set, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		if set.Source == domain.SettingFromDatabase {
			logger.Warn(static.Name+" is deprecated and ignored: the database holds a value", "setting", key, "value", set.Value)
			continue
		}
		logger.Warn(static.Name+" is deprecated: save it in the database with `combine settings set`", "setting", key, "value", static.Value)
	}
	return nil
}

// seedAdminKeyIdentities upserts a synthetic admin identity for each public key
// listed in the config's initial_admin_keys. This allows LFSAuthenticate to
// resolve a real identity for JWT generation even when the key has never been
// registered through OIDC or the API.
//
// An identity made here for a key that is no longer listed loses its admin
// mark, but keeps its key.
func seedAdminKeyIdentities(ctx context.Context, cfg *config.Config, store domain.Store, logger *log.Logger) error {
	listed := make(map[string]bool)
	for _, pk := range cfg.AdminKeys() {
		fp, err := sshkey.Fingerprint(pk)
		if err != nil {
			return fmt.Errorf("fingerprint of an admin key: %w", err)
		}
		// Strip "SHA256:" prefix to get a valid identifier segment
		id := strings.TrimPrefix(fp, "SHA256:")
		listed[id] = true
		username := adminKeyUsername(id)
		displayName := "Admin Key (" + id[:12] + ")"

		identity, err := store.UpsertIdentity(ctx, id, username, displayName, "user")
		if err != nil {
			return fmt.Errorf("upsert admin key identity %s: %w", id[:12], err)
		}
		if err := store.SetIdentityAdmin(ctx, identity.ID, true); err != nil {
			return fmt.Errorf("set admin flag for %s: %w", id[:12], err)
		}
		if err := store.AddIdentityPublicKey(ctx, identity.ID, pk, domain.Principal{}); err != nil &&
			!errors.Is(err, domain.ErrAlreadyExists) {
			return fmt.Errorf("register admin key %s: %w", id[:12], err)
		}
	}

	identities, err := store.ListIdentities(ctx)
	if err != nil {
		return fmt.Errorf("list identities: %w", err)
	}
	for _, identity := range identities {
		if !identity.IsAdmin || listed[identity.ID] || !isAdminKeyIdentity(identity) {
			continue
		}
		if err := store.SetIdentityAdmin(ctx, identity.ID, false); err != nil {
			return fmt.Errorf("clear admin flag for %s: %w", identity.Username, err)
		}
		logger.Info("removed the admin mark: the key is no longer in initial_admin_keys", "username", identity.Username)
	}
	return nil
}

// adminKeyUsername returns the username of the identity made for an admin key.
// id is the key's SHA256 fingerprint without the "SHA256:" prefix.
func adminKeyUsername(id string) string {
	return "admin-key-" + id[:12]
}

// isAdminKeyIdentity reports whether seedAdminKeyIdentities made the identity:
// its ID is a whole key fingerprint and its username comes from that ID.
func isAdminKeyIdentity(identity *domain.Identity) bool {
	sum, err := base64.RawStdEncoding.DecodeString(identity.ID)
	return err == nil && len(sum) == sha256.Size && identity.Username == adminKeyUsername(identity.ID)
}

const updateHookExample = `#!/bin/sh
#
# An example hook script to echo information about the push
# and send it to the client.
#
# To enable this hook, rename this file to "update" and make it executable.

refname="$1"
oldrev="$2"
newrev="$3"

# Safety check
if [ -z "$GIT_DIR" ]; then
        echo "Don't run this script from the command line." >&2
        echo " (if you want, you could supply GIT_DIR then run" >&2
        echo "  $0 <ref> <oldrev> <newrev>)" >&2
        exit 1
fi

if [ -z "$refname" -o -z "$oldrev" -o -z "$newrev" ]; then
        echo "usage: $0 <ref> <oldrev> <newrev>" >&2
        exit 1
fi

# Check types
# if $newrev is 0000...0000, it's a commit to delete a ref.
zero=$(git hash-object --stdin </dev/null | tr '[0-9a-f]' '0')
if [ "$newrev" = "$zero" ]; then
        newrev_type=delete
else
        newrev_type=$(git cat-file -t $newrev)
fi

echo "Hi from Combine update hook!"
echo
echo "Repository: $COMBINE_REPO_NAME"
echo "RefName: $refname"
echo "Change Type: $newrev_type"
echo "Old SHA1: $oldrev"
echo "New SHA1: $newrev"

exit 0
`

// peopleLookup connects the rules to the identities in store.
func peopleLookup(store domain.Store) policy.Lookup {
	return policy.Lookup{
		People: func(ctx context.Context, p *policy.Policy, t *policy.Teams) (*policy.People, error) {
			return principal.People(ctx, store, p, t)
		},
		Person: func(ctx context.Context, id string) (domain.Caller, error) {
			return principal.Person(ctx, store, id)
		},
		In: peopleLookup,
	}
}
