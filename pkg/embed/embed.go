// Package embed runs Combine inside another Go program, without a process of its own.
//
// The program serves Module.Handler itself: nothing here opens a socket, handles signals
// or changes the global state of the process. SSH and the metrics endpoint are off.
//
// Git runs hooks as separate processes, which must be this program again. Call
// RunGitCommand first in main:
//
//	func main() {
//		if code, ok := embed.RunGitCommand(os.Args); ok {
//			os.Exit(code)
//		}
//		// ...
//	}
//
// Without that, all pushes are refused, since nothing could check them.
package embed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// Config configures Start. Only DataDir is required. Relative paths are in DataDir,
// unless the field says something else.
type Config struct {
	// DatabaseDSN is the path of an SQLite file or a postgres:// URL. The default is
	// combine.db in DataDir.
	DatabaseDSN string
	// DataDir holds repositories, logs, hooks, keys and app state. Two modules must not
	// share it.
	DataDir string
	// FortID is the lasting ID of this Fort for exact-revision transfers.
	FortID string

	// PublicURL is the base URL at which clients reach Handler. It is in clone addresses
	// and Git LFS links. The default is http://localhost:23232.
	PublicURL string
	// InternalURLs are further base URLs at which clients reach Handler.
	InternalURLs []string

	// OIDCIssuer turns on sign-in with OIDC tokens. With OIDCJWKSURL the signing keys
	// come from there, and the issuer is never contacted.
	OIDCIssuer    string
	OIDCJWKSURL   string
	OIDCClientID  string
	OIDCAudiences []string
	// OIDCGroupsClaim is the claim with the groups of a caller. The default is "groups".
	OIDCGroupsClaim string
	OIDCCACert      string
	// JWKSCacheFile keeps the signing keys. The default is a file in DataDir.
	JWKSCacheFile string

	// MTLSEnabled or a MTLSSANSuffix makes MTLSHandler available. The suffix is that of
	// the DNS name in a client certificate that names the caller.
	MTLSEnabled   bool
	MTLSSANSuffix string
	// MTLSPublicURL is the base URL of the listener that serves MTLSHandler.
	MTLSPublicURL string

	// BootstrapSuperAdmins are OIDC subjects of people who are always super admins.
	BootstrapSuperAdmins []string
	// BootstrapAdmins are subjects or usernames that always hold every capability.
	BootstrapAdmins []string
	// PolicyFile is a HuJSON policy, used while the database has none.
	PolicyFile string

	// LocalMode imports SeedFile on the first start, and refuses to run without a
	// policy. The default of SeedFile is /seed/seed.json.
	LocalMode bool
	SeedFile  string

	// AppStateEnabled keeps what hosted web apps store for each user, in the folder
	// app-state of DataDir. It is created if it is missing.
	AppStateEnabled bool

	// CredentialsKeyFile and CredentialsMarkFile are needed to store the forge tokens of
	// people, also in local mode. Both must be absolute paths outside DataDir.
	CredentialsKeyFile  string
	CredentialsMarkFile string

	// HiveURL turns on teams and projects from Hive.
	HiveURL    string
	HiveCert   string
	HiveKey    string
	HiveCACert string
	// WebhookInternalHosts are hosts on private addresses that webhooks may reach. They
	// get the client certificate for Hive.
	WebhookInternalHosts []string

	// UpstreamTokenDir is the only folder that token files may be in. The default is
	// secrets in DataDir.
	UpstreamTokenDir string
	// UpstreamAllowedHosts are the hosts to sync with. Nil means github.com, and an empty
	// list none.
	UpstreamAllowedHosts []string
	UpstreamAllowPrivate bool
	UpstreamCACert       string

	// CORSAllowedOrigins are allowed besides PublicURL.
	CORSAllowedOrigins []string

	// SyncHooks writes the Git hooks of all repositories again.
	SyncHooks bool

	// LogOutput gets the log. The default is to discard it.
	LogOutput io.Writer
	// LogLevel is debug, info, warn or error. The default is info.
	LogLevel string
}

// Module is a running Combine.
type Module struct{ rt *runtime.Runtime }

// Start opens the database, migrates it, and starts the work in the background. That ends
// with ctx, so ctx must live as long as the module. Close is needed in any case, unless
// Start fails.
func Start(ctx context.Context, cfg Config) (*Module, error) {
	logger, err := newLogger(cfg)
	if err != nil {
		return nil, fmt.Errorf("combine: %w", err)
	}
	c, err := newConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("combine: %w", err)
	}
	if !hostRunsGitCommands.Load() {
		logger.Error("all pushes will be refused: the program does not call embed.RunGitCommand")
	}
	rt, err := runtime.New(ctx, c, logger, runtime.Options{
		SyncHooks:       cfg.SyncHooks,
		MTLS:            cfg.MTLSEnabled || cfg.MTLSSANSuffix != "",
		MakeAppStateDir: true,
	})
	if err != nil {
		return nil, fmt.Errorf("combine: %w", err)
	}
	rt.Start()
	return &Module{rt: rt}, nil
}

// Name returns the name of the service.
func (m *Module) Name() string { return "combine" }

// Prefix returns the path under which a gateway makes the service available. Handler
// expects paths without it.
func (m *Module) Prefix() string { return "/combine" }

// Handler returns everything that Combine serves over HTTP, with its authentication: the
// API, the web UI, health reports, Git, Git LFS and app state.
func (m *Module) Handler() http.Handler { return m.rt.Handler() }

// MTLSHandler is Handler for callers with client certificates, and refuses all others. Its
// listener must require and verify these certificates, and not resume sessions beyond
// their expiry. It is nil if it isn't configured.
func (m *Module) MTLSHandler() http.Handler { return m.rt.MTLSHandler() }

// Reload reads the policy again.
func (m *Module) Reload() error { return m.rt.Reload() }

// Close stops the work in the background, waits for it, and closes the database. Stop
// serving the handlers first. If ctx ends earlier, Close returns an error and the rest
// goes on. Further calls return the same result as the first.
func (m *Module) Close(ctx context.Context) error { return m.rt.Close(ctx) }

func newLogger(cfg Config) (*log.Logger, error) {
	out, level := cfg.LogOutput, log.InfoLevel
	if out == nil {
		out = io.Discard
	}
	if cfg.LogLevel != "" {
		var err error
		if level, err = log.ParseLevel(cfg.LogLevel); err != nil {
			return nil, fmt.Errorf("log level: %w", err)
		}
	}
	return log.NewWithOptions(out, log.Options{ReportTimestamp: true, Level: level}), nil
}

func newConfig(in Config) (*config.Config, error) {
	if in.DataDir == "" {
		return nil, errors.New("DataDir is required")
	}
	dataDir, err := filepath.Abs(in.DataDir)
	if err != nil {
		return nil, err
	}
	c := config.DefaultConfigAt(dataDir)
	c.SSH.Enabled, c.SSH.PublicURL = false, ""
	c.Stats.Enabled = false

	set(&c.DB.DataSource, in.DatabaseDSN)
	set(&c.HTTP.PublicURL, in.PublicURL)
	c.HTTP.InternalURLs = in.InternalURLs
	c.Transfer.FortID = in.FortID

	c.OIDC.Issuer, c.OIDC.JWKSURL = in.OIDCIssuer, in.OIDCJWKSURL
	c.OIDC.ClientID, c.OIDC.Audiences = in.OIDCClientID, in.OIDCAudiences
	set(&c.OIDC.GroupsClaim, in.OIDCGroupsClaim)
	c.OIDC.CACert, c.OIDC.JWKSCacheFile = in.OIDCCACert, in.JWKSCacheFile
	c.MTLS.SANSuffix, c.MTLS.PublicURL = in.MTLSSANSuffix, in.MTLSPublicURL

	c.BootstrapSuperAdmins, c.BootstrapAdmins = in.BootstrapSuperAdmins, in.BootstrapAdmins
	c.PolicyFile = in.PolicyFile
	c.LocalMode, c.SeedFile = in.LocalMode, in.SeedFile
	c.AppStateEnabled = in.AppStateEnabled
	c.CredentialsKeyFile, c.CredentialsMarkFile = in.CredentialsKeyFile, in.CredentialsMarkFile

	c.Hive = config.HiveConfig{URL: in.HiveURL, Cert: in.HiveCert, Key: in.HiveKey, CACert: in.HiveCACert}
	c.Webhook.InternalHosts = in.WebhookInternalHosts
	set(&c.Upstream.TokenDir, in.UpstreamTokenDir)
	if in.UpstreamAllowedHosts != nil {
		c.Upstream.AllowedHosts = in.UpstreamAllowedHosts
	}
	c.Upstream.AllowPrivate, c.Upstream.CACert = in.UpstreamAllowPrivate, in.UpstreamCACert

	if !hostRunsGitCommands.Load() {
		c.Executable = noGitCommands
	}
	if err := c.Normalize(); err != nil {
		return nil, err
	}
	c.HTTP.CORS.AllowedOrigins = append([]string{c.HTTP.PublicURL}, in.CORSAllowedOrigins...)
	return c, nil
}

// set replaces a default, if there is a value.
func set(to *string, value string) {
	if value != "" {
		*to = value
	}
}
