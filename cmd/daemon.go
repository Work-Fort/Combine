package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/ssh"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/Work-Fort/Combine/internal/app/localseed"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infraauth "github.com/Work-Fort/Combine/internal/infra/auth"
	web "github.com/Work-Fort/Combine/internal/infra/httpapi"
	sshsrv "github.com/Work-Fort/Combine/internal/infra/ssh"
	"github.com/Work-Fort/Combine/internal/infra/sshkeys"
	"github.com/Work-Fort/Combine/internal/infra/stats"
	"github.com/Work-Fort/Combine/internal/runtime"
)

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

	rt, err := runtime.New(ctx, cfg, logger, runtime.Options{SyncHooks: syncHooksFlag, MTLS: cfg.MTLS.Addr != ""})
	if err != nil {
		return err
	}
	// After the servers stopped.
	defer func() {
		if err := rt.Close(context.WithoutCancel(ctx)); err != nil {
			logger.Warn("closing the server failed", "err", err)
		}
	}()
	ctx = rt.Context()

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

	// Create HTTP server
	httpServer := web.ServeHandler(ctx, rt.Handler())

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
		mtlsServer = web.ServeMTLSHandler(ctx, cfg.MTLS.Addr, mtlsReloader.TLSConfig(), rt.MTLSHandler())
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

	rt.Start()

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
				if err := rt.Reload(); err != nil {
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

	return shutdownGroup.Wait()
}
