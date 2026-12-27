package ssh

import (
	"fmt"
	"strconv"
	"time"

	"charm.land/log/v2"
	"charm.land/wish/v2"
	"github.com/charmbracelet/ssh"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/spf13/cobra"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/accesslog"
	"github.com/Work-Fort/Combine/internal/infra/ssh/cmd"
)

// ErrPermissionDenied is returned when a user is not allowed connect.
var ErrPermissionDenied = fmt.Errorf("permission denied")

// deny ends a session before its command runs.
func deny(s ssh.Session) {
	ctx := s.Context()
	entry := cmd.AccessEntry(ctx, s.RemoteAddr(), s.Command())
	entry.Key = "" // the client may have offered it without owning it
	entry.Record(log.FromContext(ctx), accesslog.Refused)
	wish.Fatalln(s, ErrPermissionDenied)
}

// AuthenticationMiddleware handles authentication.
func AuthenticationMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		ctx := s.Context()
		be := backend.FromContext(ctx)

		var pkFp string
		perms := s.Permissions().Permissions
		pk := s.PublicKey()
		if pk != nil {
			if perms == nil {
				deny(s)
				return
			}

			pkFp = gossh.FingerprintSHA256(pk)
		}

		fp := perms.Extensions["pubkey-fp"]
		if fp != "" && fp != pkFp {
			deny(s)
			return
		}

		ac := be.AllowKeyless(ctx)
		publicKeyCounter.WithLabelValues(strconv.FormatBool(ac || pk != nil)).Inc()
		if !ac && pk == nil {
			deny(s)
			return
		}

		// Set the auth'd identity, or anon, in the context
		var identity *domain.Identity
		var trust domain.NameTrust
		if store := domain.StoreFromContext(ctx); pk != nil && store != nil {
			var err error
			if name := perms.Extensions["cert-principal"]; name != "" {
				identity, trust, err = principal.Certificate(ctx, store, name)
			} else if identity, _ = be.IdentityByPublicKey(ctx, pk); identity != nil {
				trust, err = principal.Trust(ctx, store, identity)
			}
			if err != nil {
				log.FromContext(ctx).Error("failed to resolve identity", "err", err)
				deny(s)
				return
			}
		}
		ctx.SetValue(domain.IdentityContextKey(), identity)
		if identity != nil {
			ctx.SetValue(domain.CallerContextKey(), domain.Caller{
				Subject:    identity.ID,
				Username:   identity.Username,
				Name:       identity.DisplayName,
				AuthMethod: "ssh",
				// Zero for certificates: their principal may be a username.
				Principal: identity.KeyPrincipal,
				NameTrust: trust,
			})
		}

		sh(s)
	}
}

// configMiddleware adds the config, which the Git and LFS commands still use.
func configMiddleware(cfg *config.Config) func(ssh.Handler) ssh.Handler {
	return func(sh ssh.Handler) ssh.Handler {
		return func(s ssh.Session) {
			s.Context().SetValue(config.ContextKey, cfg)
			sh(s)
		}
	}
}

// ContextMiddleware adds the settings, backend, store, policy provider, and logger to the session context.
func ContextMiddleware(settings domain.ServerSettings, datastore domain.Store, be *backend.Backend, policyProvider *policy.Provider, logger *log.Logger) func(ssh.Handler) ssh.Handler {
	return func(sh ssh.Handler) ssh.Handler {
		return func(s ssh.Session) {
			ctx := s.Context()
			ctx.SetValue(cmd.ContextKeySession, s)
			ctx.SetValue(domain.ServerSettingsContextKey(), settings)
			ctx.SetValue(domain.StoreContextKey(), datastore)
			ctx.SetValue(backend.ContextKey, be)
			ctx.SetValue(log.ContextKey, logger.WithPrefix("ssh"))
			if policyProvider != nil {
				ctx.SetValue(policy.ProviderContextKey(), policyProvider)
			}
			sh(s)
		}
	}
}

var cliCommandCounter = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "combine",
	Subsystem: "cli",
	Name:      "commands_total",
	Help:      "Total times each command was called",
}, []string{"command"})

// CommandMiddleware handles git commands and CLI commands.
func CommandMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		_, _, ptyReq := s.Pty()
		if ptyReq {
			fmt.Fprintln(s, "Interactive sessions are not supported. Use SSH commands instead.")
			fmt.Fprintln(s, "Example: ssh <host> -p <port> help")
			return
		}

		// The session context belongs to the whole connection, so the entry goes
		// into a context of its own.
		sctx := s.Context()
		lfs := domain.ServerSettingsFromContext(sctx).LFS

		args := s.Command()
		entry := cmd.AccessEntry(sctx, s.RemoteAddr(), args)
		ctx := accesslog.WithContext(sctx, entry)
		result := accesslog.Error // unless the command returns
		defer func() { entry.Record(log.FromContext(sctx), result) }()
		cliCommandCounter.WithLabelValues(cmd.CommandName(args)).Inc()
		rootCmd := &cobra.Command{
			Short:        "Combine is a self-hostable Git forge for the WorkFort platform.",
			SilenceUsage: true,
		}
		rootCmd.CompletionOptions.DisableDefaultCmd = true

		rootCmd.SetUsageTemplate(cmd.UsageTemplate)
		rootCmd.SetUsageFunc(cmd.UsageFunc)
		rootCmd.AddCommand(
			cmd.GitUploadPackCommand(),
			cmd.GitUploadArchiveCommand(),
			cmd.GitReceivePackCommand(),
		)

		if lfs.Enabled {
			rootCmd.AddCommand(
				cmd.GitLFSAuthenticateCommand(),
			)

			if lfs.SSHEnabled {
				rootCmd.AddCommand(
					cmd.GitLFSTransfer(),
				)
			}
		}

		rootCmd.SetArgs(args)
		if len(args) == 0 {
			rootCmd.SetArgs([]string{"--help"})
		}
		rootCmd.SetIn(s)
		rootCmd.SetOut(s)
		rootCmd.SetErr(s.Stderr())
		rootCmd.SetContext(ctx)

		if err := rootCmd.ExecuteContext(ctx); err != nil {
			result = accesslog.Refused
			s.Exit(1) //nolint: errcheck
			return
		}
		result = accesslog.OK
	}
}

// LoggingMiddleware logs the ssh connection and command.
func LoggingMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		ctx := s.Context()
		logger := log.FromContext(ctx).WithPrefix("ssh")
		ct := time.Now()
		hpk := domain.MarshalAuthorizedKey(s.PublicKey())
		ptyReq, _, isPty := s.Pty()
		addr := s.RemoteAddr().String()
		identity := domain.IdentityFromContext(ctx)
		logArgs := []interface{}{
			"addr",
			addr,
			"cmd",
			s.Command(),
		}

		if identity != nil {
			logArgs = append([]interface{}{
				"username",
				identity.Username,
			}, logArgs...)
		}

		if isPty {
			logArgs = []interface{}{
				"term", ptyReq.Term,
				"width", ptyReq.Window.Width,
				"height", ptyReq.Window.Height,
			}
		}

		if domain.ServerSettingsFromContext(ctx).Verbose {
			logArgs = append(logArgs,
				"key", hpk,
				"envs", s.Environ(),
			)
		}

		msg := fmt.Sprintf("user %q", s.User())
		logger.Debug(msg+" connected", logArgs...)
		sh(s)
		logger.Debug(msg+" disconnected", append(logArgs, "duration", time.Since(ct))...)
	}
}
