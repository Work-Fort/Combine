package config

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/keygen"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// EnvPrefix is the environment variable prefix for Combine configuration.
const EnvPrefix = "COMBINE"

var binPath = "combine"

func init() {
	if ex, err := os.Executable(); err == nil {
		binPath = filepath.ToSlash(ex)
	}
}

// Paths holds XDG-compliant configuration and state directory paths.
type Paths struct {
	ConfigDir string
	StateDir  string
}

// GlobalPaths is the package-level Paths instance, initialized at startup.
var GlobalPaths Paths

func init() {
	GlobalPaths = GetPaths()
}

// GetPaths returns XDG-compliant paths for Combine, respecting
// XDG_CONFIG_HOME and XDG_STATE_HOME with sensible fallbacks.
func GetPaths() Paths {
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home, _ := os.UserHomeDir()
		configHome = filepath.Join(home, ".config")
	}

	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, _ := os.UserHomeDir()
		stateHome = filepath.Join(home, ".local", "state")
	}

	return Paths{
		ConfigDir: filepath.Join(configHome, "combine"),
		StateDir:  filepath.Join(stateHome, "combine"),
	}
}

// InitDirs ensures the config and state directories exist.
func InitDirs() error {
	if err := os.MkdirAll(GlobalPaths.ConfigDir, 0o755); err != nil {
		return err
	}
	return os.MkdirAll(GlobalPaths.StateDir, 0o755)
}

// InitViper sets all default values, config search paths, and env binding.
func InitViper() {
	// Server
	viper.SetDefault("name", "Combine")
	viper.SetDefault("data_path", "data")

	// SSH
	viper.SetDefault("ssh.enabled", true)
	viper.SetDefault("ssh.listen_addr", ":23231")
	viper.SetDefault("ssh.public_url", "ssh://localhost:23231")
	viper.SetDefault("ssh.key_path", filepath.Join("ssh", "combine_host_ed25519"))
	viper.SetDefault("ssh.client_key_path", filepath.Join("ssh", "combine_client_ed25519"))
	viper.SetDefault("ssh.max_timeout", 0)
	viper.SetDefault("ssh.idle_timeout", 600) // 10 minutes
	viper.SetDefault("ssh.user_ca", "")

	// MTLS (dedicated TLS 1.3 agent/service listener)
	viper.SetDefault("mtls.addr", "")
	viper.SetDefault("mtls.cert", "")
	viper.SetDefault("mtls.key", "")
	viper.SetDefault("mtls.client_ca", "")
	viper.SetDefault("mtls.san_suffix", "")
	viper.SetDefault("mtls.public_url", "")

	// Hive (team directory; team grants are off without a URL)
	viper.SetDefault("hive.url", "")
	viper.SetDefault("hive.cert", "")
	viper.SetDefault("hive.key", "")
	viper.SetDefault("hive.ca_cert", "")

	// Build receipts (off without a Nexus and a Factory)
	viper.SetDefault("nexus.authorities", []string{})
	viper.SetDefault("nexus.cert", "")
	viper.SetDefault("nexus.key", "")
	viper.SetDefault("nexus.ca_cert", "")
	viper.SetDefault("factory.instances", []string{})
	viper.SetDefault("factory.ca_cert", "")

	// Exact-revision transfers with other Forts (off without the ID of this one)
	viper.SetDefault("transfer.fort_id", "")
	viper.SetDefault("transfer.sources", []string{})
	viper.SetDefault("transfer.source_identities", []string{})
	viper.SetDefault("transfer.recipients", []string{})
	viper.SetDefault("transfer.cert", "")
	viper.SetDefault("transfer.key", "")
	viper.SetDefault("transfer.ca_cert", "")

	// Webhooks (no flag; see WebhookConfig)
	viper.SetDefault("webhook.internal_hosts", []string{})

	// HTTP
	viper.SetDefault("http.enabled", true)
	viper.SetDefault("http.listen_addr", ":23232")
	viper.SetDefault("http.public_url", "http://localhost:23232")
	viper.SetDefault("http.internal_urls", []string{})
	viper.SetDefault("http.tls_key_path", "")
	viper.SetDefault("http.tls_cert_path", "")

	// CORS
	viper.SetDefault("http.cors.allowed_headers", []string{
		"Accept", "Accept-Language", "Content-Language", "Content-Type",
		"Origin", "X-Requested-With", "User-Agent", "Authorization",
		"Access-Control-Request-Method", "Access-Control-Allow-Origin",
	})
	viper.SetDefault("http.cors.allowed_origins", []string{"http://localhost:23232"})
	viper.SetDefault("http.cors.allowed_methods", []string{"GET", "HEAD", "POST", "PUT", "OPTIONS"})

	// DB
	viper.SetDefault("db.driver", "sqlite")
	viper.SetDefault("db.data_source", "")

	// Stats
	viper.SetDefault("stats.enabled", true)
	viper.SetDefault("stats.listen_addr", "localhost:23233")

	// Log
	viper.SetDefault("log.format", "text")
	viper.SetDefault("log.time_format", time.DateTime)
	viper.SetDefault("log.path", "")

	// LFS
	viper.SetDefault("lfs.enabled", true)
	viper.SetDefault("lfs.ssh_enabled", false)

	// Jobs
	viper.SetDefault("jobs.mirror_pull", "@every 10m")
	viper.SetDefault("jobs.maintenance", "@every 1h")
	viper.SetDefault("jobs.maintenance_workers", 2)
	viper.SetDefault("jobs.upstream_sync", "@every 10m")

	// Git
	viper.SetDefault("git.ref_format", domain.RefFormatReftable)

	// Upstream selective sync
	viper.SetDefault("upstream.token_dir", "")
	viper.SetDefault("upstream.allowed_hosts", []string{"github.com"})
	viper.SetDefault("upstream.allow_private", false)
	viper.SetDefault("upstream.ca_cert", "")
	viper.SetDefault("upstream.github_api_url", "")

	// Initial admin keys
	viper.SetDefault("initial_admin_keys", []string{})

	// OIDC
	viper.SetDefault("oidc.issuer", "")
	viper.SetDefault("oidc.jwks_url", "")
	viper.SetDefault("oidc.client_id", "")
	viper.SetDefault("oidc.audiences", []string{})
	viper.SetDefault("oidc.groups_claim", "groups")
	viper.SetDefault("oidc.ca_cert", "")
	viper.SetDefault("oidc.jwks_cache_file", "")
	_ = viper.BindEnv("oidc.jwks_cache_file", "COMBINE_OIDC_JWKS_CACHE_FILE", "COMBINE_JWKS_CACHE_FILE")

	// Policy
	viper.SetDefault("policy_file", "")

	// Local WorkFort mode
	viper.SetDefault("local_mode", false)
	viper.SetDefault("seed_file", "")

	// What hosted web apps store for a user
	viper.SetDefault("app_state.enabled", false)

	// Encrypted forge credentials
	viper.SetDefault("credentials.key_file", "")
	viper.SetDefault("credentials.mark_file", "")

	// Test run
	viper.SetDefault("testrun", false)

	// Config file search paths.
	// We use "combine" as the config name (not "config") to avoid
	// collisions with git's config file when hooks run from a bare repo.
	viper.SetConfigName("combine")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(GlobalPaths.ConfigDir)
	viper.AddConfigPath(GlobalPaths.StateDir)
	viper.AddConfigPath(".")

	// Environment variable binding
	// The replacer converts both "." and "-" to "_", so:
	//   COMBINE_DATA_PATH -> data_path
	//   COMBINE_SSH_LISTEN_ADDR -> ssh.listen_addr (via ssh_listen_addr)
	//   COMBINE_INITIAL_ADMIN_KEYS -> initial_admin_keys
	//   COMBINE_STATS_ENABLED -> stats.enabled (via stats_enabled)
	viper.SetEnvPrefix(EnvPrefix)
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	viper.AutomaticEnv()
}

// LoadConfig reads the config file from disk. It silently ignores
// a missing config file (first-run scenario) but returns other errors.
func LoadConfig() error {
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			return nil
		}
		return err
	}
	return nil
}

// changedFlags maps viper keys to the flags given on the command line. Viper
// itself does not tell where a value came from.
var changedFlags map[string]string

// staticSettings returns the explicitly configured values of settings that
// live in the database, and the defaults that differ in local mode.
func staticSettings(cfg *Config) map[string]domain.StaticSetting {
	out := make(map[string]domain.StaticSetting)
	for _, s := range []struct{ setting, viperKey, value string }{
		{domain.SettingGitMaintenanceSchedule, "jobs.maintenance", cfg.Jobs.Maintenance},
		{domain.SettingGitMaintenanceWorkers, "jobs.maintenance_workers", strconv.Itoa(cfg.Jobs.MaintenanceWorkers)},
		{domain.SettingUpstreamSyncSchedule, "jobs.upstream_sync", cfg.Jobs.UpstreamSync},
		{domain.SettingMirrorPullSchedule, "jobs.mirror_pull", strings.TrimSpace(cfg.Jobs.MirrorPull)},
		{domain.SettingGitRefFormat, "git.ref_format", cfg.Git.RefFormat},
	} {
		if s.value == "" {
			continue // an empty value has always meant the default
		}
		source, name := settingSource(s.viperKey)
		if source == domain.SettingFromDefault {
			continue
		}
		out[s.setting] = domain.StaticSetting{Value: s.value, Source: source, Name: name}
	}
	if cfg.LocalMode {
		maps.Copy(out, localModeSettings())
	}
	return out
}

// localModeSettings returns the defaults that differ in local mode.
func localModeSettings() map[string]domain.StaticSetting {
	return map[string]domain.StaticSetting{
		domain.SettingWebBundleBudget: {Value: domain.LocalWebBundleBudget, Source: domain.SettingFromDefault},
		domain.SettingAppStateBudget:  {Value: domain.LocalAppStateBudget, Source: domain.SettingFromDefault},
	}
}

func envName(viperKey string) string {
	return EnvPrefix + "_" + strings.ToUpper(strings.ReplaceAll(viperKey, ".", "_"))
}

// settingSource tells where viper's value for a key comes from, and what the
// operator set there.
func settingSource(viperKey string) (domain.SettingSource, string) {
	switch env := envName(viperKey); {
	case changedFlags[viperKey] != "":
		return domain.SettingFromFlag, changedFlags[viperKey]
	case os.Getenv(env) != "":
		return domain.SettingFromEnvironment, env
	case viper.InConfig(viperKey):
		return domain.SettingFromConfigFile, viperKey
	default:
		return domain.SettingFromDefault, ""
	}
}

// accessSettings returns the explicitly configured access settings.
func accessSettings() (domain.AccessSettings, error) {
	var out domain.AccessSettings
	var err error
	if out.AllowKeyless, err = startupValue("allow_keyless", parseTrueFalse); err != nil {
		return out, err
	}
	out.AnonAccess, err = startupValue("anon_access", parseAnonAccess)
	return out, err
}

// startupValue returns nil if the key is not configured. Anything configured
// but unusable is an error, even an empty value: falling back could allow more
// access than the operator meant to.
func startupValue[T any](viperKey string, parse func(string) (T, error)) (*domain.StartupValue[T], error) {
	source, name := settingSource(viperKey)
	raw := viper.GetString(viperKey)
	if source != domain.SettingFromFlag {
		// Viper treats an empty variable as unset.
		if v, ok := os.LookupEnv(envName(viperKey)); ok && v == "" {
			source, name, raw = domain.SettingFromEnvironment, envName(viperKey), ""
		}
	}
	if source == domain.SettingFromDefault {
		return nil, nil
	}
	value, err := parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: invalid value %q: %w", name, raw, err)
	}
	return &domain.StartupValue[T]{Value: value, Source: source, Name: name}, nil
}

func parseTrueFalse(s string) (bool, error) {
	if s != "true" && s != "false" {
		return false, errors.New("must be true or false")
	}
	return s == "true", nil
}

// parseSwitch reads a setting that is byDefault unless given. It refuses unusable
// values: a server that silently ignores local mode, for example, would start
// without the policy that it guarantees.
func parseSwitch(viperKey string, byDefault bool) (bool, error) {
	v, err := startupValue(viperKey, func(s string) (bool, error) {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return false, errors.New("must be true or false")
		}
		return b, nil
	})
	if err != nil || v == nil {
		return byDefault, err
	}
	return v.Value, nil
}

// ServiceURLs returns the configured URLs of Combine itself and of the services
// it uses. Upstreams are not among them.
func (c *Config) ServiceURLs() []string {
	urls := []string{c.HTTP.PublicURL, c.SSH.PublicURL, c.OIDC.Issuer, c.OIDC.JWKSURL, c.Hive.URL}
	if c.MTLS.PublicURL != "" {
		urls = append(urls, c.MTLS.PublicURL)
	}
	return append(urls, c.HTTP.InternalURLs...)
}

// CheckLocalMode refuses options that contradict each other.
func (c *Config) CheckLocalMode() error {
	if !c.LocalMode {
		if c.SeedFile != "" {
			return errors.New("--seed-file requires --local-mode")
		}
		return nil
	}
	for name, given := range map[string]bool{
		"--policy-file":           c.PolicyFile != "",
		"--bootstrap-admin":       len(c.BootstrapAdmins) > 0,
		"--bootstrap-super-admin": len(c.BootstrapSuperAdmins) > 0,
	} {
		if given {
			return fmt.Errorf("--local-mode cannot be combined with %s, which would override the seeded policy", name)
		}
	}
	return nil
}

func parseAnonAccess(s string) (domain.AccessLevel, error) {
	var level domain.AccessLevel
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return domain.NoAccess, errors.New("must be no-access, read-only, read-write or admin-access")
	}
	return level, nil
}

// BindDaemonFlags binds daemon/serve CLI flags present on flags to viper keys.
func BindDaemonFlags(flags *pflag.FlagSet) {
	if flags == nil {
		return
	}
	bindings := map[string]string{
		"oidc-issuer":              "oidc.issuer",
		"oidc-jwks-url":            "oidc.jwks_url",
		"oidc-client-id":           "oidc.client_id",
		"oidc-audiences":           "oidc.audiences",
		"oidc-groups-claim":        "oidc.groups_claim",
		"oidc-ca-cert":             "oidc.ca_cert",
		"jwks-cache-file":          "oidc.jwks_cache_file",
		"mtls-addr":                "mtls.addr",
		"mtls-cert":                "mtls.cert",
		"mtls-key":                 "mtls.key",
		"mtls-client-ca":           "mtls.client_ca",
		"mtls-san-suffix":          "mtls.san_suffix",
		"mtls-public-url":          "mtls.public_url",
		"hive-url":                 "hive.url",
		"hive-cert":                "hive.cert",
		"hive-key":                 "hive.key",
		"hive-ca-cert":             "hive.ca_cert",
		"nexus-authority":          "nexus.authorities",
		"nexus-cert":               "nexus.cert",
		"nexus-key":                "nexus.key",
		"nexus-ca-cert":            "nexus.ca_cert",
		"factory":                  "factory.instances",
		"factory-ca-cert":          "factory.ca_cert",
		"transfer-fort-id":         "transfer.fort_id",
		"transfer-source":          "transfer.sources",
		"transfer-source-identity": "transfer.source_identities",
		"transfer-recipient":       "transfer.recipients",
		"transfer-cert":            "transfer.cert",
		"transfer-key":             "transfer.key",
		"transfer-ca-cert":         "transfer.ca_cert",
		"http-internal-urls":       "http.internal_urls",
		"ssh-user-ca":              "ssh.user_ca",
		"policy-file":              "policy_file",
		"local-mode":               "local_mode",
		"seed-file":                "seed_file",
		"app-state-enabled":        "app_state.enabled",
		"credentials-key-file":     "credentials.key_file",
		"credentials-mark-file":    "credentials.mark_file",
		"allow-keyless":            "allow_keyless",
		"anon-access":              "anon_access",
		"bootstrap-admin":          "bootstrap_admins",
		"bootstrap-super-admin":    "bootstrap_super_admin",
		"git-ref-format":           "git.ref_format",
		"git-maintenance-schedule": "jobs.maintenance",
		"git-maintenance-workers":  "jobs.maintenance_workers",
		"upstream-sync-schedule":   "jobs.upstream_sync",
		"upstream-token-dir":       "upstream.token_dir",
		"upstream-allowed-hosts":   "upstream.allowed_hosts",
		"upstream-allow-private":   "upstream.allow_private",
		"upstream-ca-cert":         "upstream.ca_cert",
	}
	changedFlags = make(map[string]string)
	for flagName, viperKey := range bindings {
		if f := flags.Lookup(flagName); f != nil {
			_ = viper.BindPFlag(viperKey, f)
			if f.Changed {
				changedFlags[viperKey] = "--" + flagName
			}
		}
	}
}

// -----------------------------------------------------------------------
// Config struct — mirrors legacy config.Config so infra packages that use
// config.FromContext(ctx) keep compiling with zero changes.
// -----------------------------------------------------------------------

// SSHConfig is the configuration for the SSH server.
type SSHConfig struct {
	Enabled       bool
	ListenAddr    string
	PublicURL     string
	KeyPath       string
	ClientKeyPath string
	UserCA        string
	MaxTimeout    int
	IdleTimeout   int
}

// MTLSConfig is the configuration for the dedicated TLS 1.3 mTLS listener.
type MTLSConfig struct {
	Addr      string
	Cert      string
	Key       string
	ClientCA  string
	SANSuffix string
	// PublicURL is the base URL in links handed out to requests that arrive
	// on the mTLS listener. Empty means internal URLs, then the HTTP public URL.
	PublicURL string
}

// HiveConfig locates Hive and the client certificate presented to it. Teams are
// synced, and team grants possible, only when URL is set.
type HiveConfig struct {
	URL    string
	Cert   string
	Key    string
	CACert string
}

// NexusConfig locates the Nexus instances that run Combine's builds, and the client
// certificate presented to them.
type NexusConfig struct {
	// Authorities maps the name in the server certificate of each one to its URL.
	Authorities map[string]string
	Cert        string
	Key         string
	CACert      string
}

// FactoryConfig locates the Factory container registries.
type FactoryConfig struct {
	// Instances maps each factory_id to its URL.
	Instances map[string]string
	CACert    string
}

// TransferConfig is about exact-revision transfers with other Forts. All maps are by the
// ID of the other Fort.
type TransferConfig struct {
	// FortID is the lasting ID of this Fort. Transfers are off without it.
	FortID string
	// Sources are the URLs of the Combines that this one may import from, and
	// SourceIdentities who this one is there.
	Sources, SourceIdentities map[string]string
	// Recipients are the identities, here, of the Combines that offers may be made to.
	Recipients map[string]string
	// Cert and Key are the client certificate presented to the sources.
	Cert, Key, CACert string
}

// CORSConfig is the CORS configuration for the server.
type CORSConfig struct {
	AllowedHeaders []string
	AllowedOrigins []string
	AllowedMethods []string
}

// HTTPConfig is the HTTP configuration for the server.
type HTTPConfig struct {
	Enabled     bool
	ListenAddr  string
	TLSKeyPath  string
	TLSCertPath string
	PublicURL   string
	// InternalURLs are further base URLs at which clients reach the server.
	InternalURLs []string
	CORS         CORSConfig
}

// StatsConfig is the configuration for the stats server.
type StatsConfig struct {
	Enabled    bool
	ListenAddr string
}

// LogConfig is the logger configuration.
type LogConfig struct {
	Format     string
	TimeFormat string
	Path       string
}

// DBConfig is the database connection configuration.
type DBConfig struct {
	Driver     string
	DataSource string
}

// LFSConfig is the configuration for Git LFS.
type LFSConfig struct {
	Enabled    bool
	SSHEnabled bool
}

// GitConfig holds Git repository storage settings.
type GitConfig struct {
	RefFormat string
}

// UpstreamConfig holds server-side upstream Git sync settings.
type UpstreamConfig struct {
	// TokenDir is the only directory that token files set at runtime may be
	// in. It limits what an administrator can have sent as a credential, so
	// it must stay out of the runtime settings.
	TokenDir     string
	AllowedHosts []string
	AllowPrivate bool
	CACert       string
	// GitHubAPIURL overrides the GitHub REST API root (tests only). Its host
	// must be in AllowedHosts.
	GitHubAPIURL string
}

// JobsConfig is the configuration for cron jobs.
type JobsConfig struct {
	MirrorPull         string
	Maintenance        string
	MaintenanceWorkers int
	UpstreamSync       string
}

// OIDCConfig is the configuration for OpenID Connect Bearer JWT validation.
type OIDCConfig struct {
	Issuer string
	// JWKSURL is where to fetch the signing keys without asking the issuer.
	JWKSURL       string
	ClientID      string
	Audiences     []string
	GroupsClaim   string
	CACert        string
	JWKSCacheFile string
}

// TokenIssuer returns the issuer that the tokens of people carry, exactly.
func (c OIDCConfig) TokenIssuer() string {
	if c.JWKSURL == "" {
		return strings.TrimRight(c.Issuer, "/")
	}
	return c.Issuer
}

// Config is the configuration for Combine.
type Config struct {
	Name             string
	SSH              SSHConfig
	HTTP             HTTPConfig
	Stats            StatsConfig
	Log              LogConfig
	DB               DBConfig
	Git              GitConfig
	LFS              LFSConfig
	Jobs             JobsConfig
	OIDC             OIDCConfig
	MTLS             MTLSConfig
	Hive             HiveConfig
	Nexus            NexusConfig
	Factory          FactoryConfig
	Transfer         TransferConfig
	Webhook          WebhookConfig
	Upstream         UpstreamConfig
	InitialAdminKeys []string
	// StaticSettings are the settings kept in the database that were also given
	// by flag, environment or config file, by setting key.
	StaticSettings map[string]domain.StaticSetting
	// Access holds the access settings given the same way. They win over the
	// database.
	Access          domain.AccessSettings
	DataPath        string
	PolicyFile      string
	BootstrapAdmins []string
	// BootstrapSuperAdmins only take effect for people; see policy.Bootstrap.
	BootstrapSuperAdmins []string

	// LocalMode sets the server up from SeedFile on its first start, and keeps
	// it from running without a policy. SeedFile is empty if not configured.
	LocalMode bool
	SeedFile  string

	// AppStateEnabled turns on the module that keeps what hosted web apps store
	// for each user. It is on by default in local mode.
	AppStateEnabled bool

	// CredentialsKeyFile and CredentialsMarkFile hold the key and the freshness
	// mark of the tokens that people give for a forge. Both must be outside
	// DataPath. In local mode they are in the state directory by default.
	CredentialsKeyFile  string
	CredentialsMarkFile string

	TestRun bool

	// Executable is the program that git starts for hooks and forge credentials, if it
	// isn't this one.
	Executable string
}

// Program returns the path of the program that git starts for hooks and credentials.
func (c *Config) Program() string {
	if c != nil && c.Executable != "" {
		return c.Executable
	}
	return binPath
}

// AppStateDir is the storage folder of app state. It can be a volume of
// its own, so the server creates it only in local mode.
func (c *Config) AppStateDir() string {
	return filepath.Join(c.DataPath, "app-state")
}

// -----------------------------------------------------------------------
// Viper → Config
// -----------------------------------------------------------------------

// FromViper builds a Config from the current viper state, resolving
// relative paths against DataPath and validating the result.
func FromViper() (*Config, error) {
	dataPath := viper.GetString("data_path")
	if dataPath == "" {
		dataPath = "data"
	}
	if !filepath.IsAbs(dataPath) {
		abs, err := filepath.Abs(dataPath)
		if err != nil {
			return nil, err
		}
		dataPath = abs
	}

	sshKeyPath := viper.GetString("ssh.key_path")
	if sshKeyPath != "" && !filepath.IsAbs(sshKeyPath) {
		sshKeyPath = filepath.Join(dataPath, sshKeyPath)
	}

	sshClientKeyPath := viper.GetString("ssh.client_key_path")
	if sshClientKeyPath != "" && !filepath.IsAbs(sshClientKeyPath) {
		sshClientKeyPath = filepath.Join(dataPath, sshClientKeyPath)
	}

	tlsKeyPath := viper.GetString("http.tls_key_path")
	if tlsKeyPath != "" && !filepath.IsAbs(tlsKeyPath) {
		tlsKeyPath = filepath.Join(dataPath, tlsKeyPath)
	}

	tlsCertPath := viper.GetString("http.tls_cert_path")
	if tlsCertPath != "" && !filepath.IsAbs(tlsCertPath) {
		tlsCertPath = filepath.Join(dataPath, tlsCertPath)
	}

	dbDataSource := viper.GetString("db.data_source")
	dbDriver := viper.GetString("db.driver")
	if dbDataSource == "" {
		dbDataSource = "combine.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	}
	if strings.HasPrefix(dbDriver, "sqlite") && !filepath.IsAbs(dbDataSource) {
		dbDataSource = filepath.Join(dataPath, dbDataSource)
	}

	httpPublicURL := strings.TrimSuffix(viper.GetString("http.public_url"), "/")
	sshPublicURL := strings.TrimSuffix(viper.GetString("ssh.public_url"), "/")
	httpInternalURLs, err := parseInternalURLs(viper.GetStringSlice("http.internal_urls"))
	if err != nil {
		_, name := settingSource("http.internal_urls")
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	webhookInternalHosts, err := parseWebhookInternalHosts(viper.GetStringSlice("webhook.internal_hosts"))
	if err != nil {
		_, name := settingSource("webhook.internal_hosts")
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	mtlsPublicURL, err := parseMTLSPublicURL(viper.GetString("mtls.public_url"))
	if err != nil {
		_, name := settingSource("mtls.public_url")
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	corsOrigins := viper.GetStringSlice("http.cors.allowed_origins")
	corsOrigins = append([]string{httpPublicURL}, corsOrigins...)

	// Parse and validate admin keys.
	// The env var COMBINE_INITIAL_ADMIN_KEYS is a newline-separated list of
	// authorized_keys strings. Viper's GetStringSlice would split on spaces
	// which breaks SSH keys, so we use GetString and split manually.
	rawKeys := getAdminKeysFromViper()
	pks := make([]string, 0)
	for _, key := range ParseAdminKeys(rawKeys) {
		pks = append(pks, string(key))
	}

	oidcIssuer := strings.TrimSpace(viper.GetString("oidc.issuer"))
	oidcCACert := strings.TrimSpace(viper.GetString("oidc.ca_cert"))
	if oidcCACert != "" && !filepath.IsAbs(oidcCACert) {
		oidcCACert = filepath.Join(dataPath, oidcCACert)
	}
	jwksCacheFile := strings.TrimSpace(viper.GetString("oidc.jwks_cache_file"))
	if jwksCacheFile != "" && !filepath.IsAbs(jwksCacheFile) {
		jwksCacheFile = filepath.Join(dataPath, jwksCacheFile)
	}
	localMode, err := parseSwitch("local_mode", false)
	if err != nil {
		return nil, err
	}
	appStateEnabled, err := parseSwitch("app_state.enabled", localMode)
	if err != nil {
		return nil, err
	}
	credentialsKey := strings.TrimSpace(viper.GetString("credentials.key_file"))
	credentialsMark := strings.TrimSpace(viper.GetString("credentials.mark_file"))
	if localMode && credentialsKey == "" {
		credentialsKey = filepath.Join(GlobalPaths.StateDir, "credentials.key")
	}
	if localMode && credentialsMark == "" {
		credentialsMark = filepath.Join(GlobalPaths.StateDir, "credentials.mark")
	}
	// In local mode the issuer may come from the database.
	if (oidcIssuer != "" || localMode) && jwksCacheFile == "" {
		jwksCacheFile = filepath.Join(dataPath, "oidc-jwks-cache.json")
	}

	rawAudiences := viper.GetStringSlice("oidc.audiences")
	oidcAudiences := make([]string, 0, len(rawAudiences))
	for _, a := range rawAudiences {
		for _, part := range strings.Split(a, ",") {
			if part = strings.TrimSpace(part); part != "" {
				oidcAudiences = append(oidcAudiences, part)
			}
		}
	}

	oidcGroupsClaim := strings.TrimSpace(viper.GetString("oidc.groups_claim"))
	if oidcGroupsClaim == "" {
		oidcGroupsClaim = "groups"
	}

	sshUserCA := strings.TrimSpace(viper.GetString("ssh.user_ca"))
	if sshUserCA != "" && !filepath.IsAbs(sshUserCA) {
		sshUserCA = filepath.Join(dataPath, sshUserCA)
	}

	mtlsCert := strings.TrimSpace(viper.GetString("mtls.cert"))
	if mtlsCert != "" && !filepath.IsAbs(mtlsCert) {
		mtlsCert = filepath.Join(dataPath, mtlsCert)
	}
	mtlsKey := strings.TrimSpace(viper.GetString("mtls.key"))
	if mtlsKey != "" && !filepath.IsAbs(mtlsKey) {
		mtlsKey = filepath.Join(dataPath, mtlsKey)
	}
	mtlsClientCA := strings.TrimSpace(viper.GetString("mtls.client_ca"))
	if mtlsClientCA != "" && !filepath.IsAbs(mtlsClientCA) {
		mtlsClientCA = filepath.Join(dataPath, mtlsClientCA)
	}

	hiveCfg := HiveConfig{
		URL:    strings.TrimSpace(viper.GetString("hive.url")),
		Cert:   strings.TrimSpace(viper.GetString("hive.cert")),
		Key:    strings.TrimSpace(viper.GetString("hive.key")),
		CACert: strings.TrimSpace(viper.GetString("hive.ca_cert")),
	}
	nexusCfg := NexusConfig{
		Cert:   strings.TrimSpace(viper.GetString("nexus.cert")),
		Key:    strings.TrimSpace(viper.GetString("nexus.key")),
		CACert: strings.TrimSpace(viper.GetString("nexus.ca_cert")),
	}
	if nexusCfg.Authorities, err = parseServices("nexus-authority", viper.GetStringSlice("nexus.authorities")); err != nil {
		return nil, err
	}
	factoryCfg := FactoryConfig{CACert: strings.TrimSpace(viper.GetString("factory.ca_cert"))}
	if factoryCfg.Instances, err = parseServices("factory", viper.GetStringSlice("factory.instances")); err != nil {
		return nil, err
	}
	transferCfg := TransferConfig{
		FortID: strings.TrimSpace(viper.GetString("transfer.fort_id")),
		Cert:   strings.TrimSpace(viper.GetString("transfer.cert")),
		Key:    strings.TrimSpace(viper.GetString("transfer.key")),
		CACert: strings.TrimSpace(viper.GetString("transfer.ca_cert")),
	}
	for _, o := range []struct {
		option, key string
		to          *map[string]string
	}{
		{"transfer-source", "transfer.sources", &transferCfg.Sources},
		{"transfer-source-identity", "transfer.source_identities", &transferCfg.SourceIdentities},
		{"transfer-recipient", "transfer.recipients", &transferCfg.Recipients},
	} {
		if *o.to, err = parseServices(o.option, viper.GetStringSlice(o.key)); err != nil {
			return nil, err
		}
	}
	for _, p := range []*string{&transferCfg.Cert, &transferCfg.Key, &transferCfg.CACert, &hiveCfg.Cert, &hiveCfg.Key, &hiveCfg.CACert, &nexusCfg.Cert, &nexusCfg.Key, &nexusCfg.CACert, &factoryCfg.CACert} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dataPath, *p)
		}
	}

	policyFile := strings.TrimSpace(viper.GetString("policy_file"))
	if policyFile != "" && !filepath.IsAbs(policyFile) {
		abs, err := filepath.Abs(policyFile)
		if err != nil {
			return nil, err
		}
		policyFile = abs
	}

	bootstrapAdmins, err := parseBootstrapPrincipals("bootstrap admin", "a subject or username", viper.GetStringSlice("bootstrap_admins"))
	if err != nil {
		return nil, err
	}
	bootstrapSuperAdmins, err := parseBootstrapPrincipals("bootstrap super admin", "an OIDC subject", viper.GetStringSlice("bootstrap_super_admin"))
	if err != nil {
		return nil, err
	}

	gitRefFormat := strings.TrimSpace(viper.GetString("git.ref_format"))
	if gitRefFormat == "" {
		gitRefFormat = domain.RefFormatReftable
	}
	if err := domain.ValidateRefFormat(gitRefFormat); err != nil {
		return nil, err
	}

	maintWorkers := viper.GetInt("jobs.maintenance_workers")
	if maintWorkers <= 0 {
		maintWorkers = 2
	}

	upstreamTokenDir := strings.TrimSpace(viper.GetString("upstream.token_dir"))
	if upstreamTokenDir == "" {
		upstreamTokenDir = "secrets"
	}
	if !filepath.IsAbs(upstreamTokenDir) {
		upstreamTokenDir = filepath.Join(dataPath, upstreamTokenDir)
	}
	upstreamCACert := strings.TrimSpace(viper.GetString("upstream.ca_cert"))
	if upstreamCACert != "" && !filepath.IsAbs(upstreamCACert) {
		upstreamCACert = filepath.Join(dataPath, upstreamCACert)
	}
	rawUpstreamHosts := viper.GetStringSlice("upstream.allowed_hosts")
	upstreamAllowedHosts := make([]string, 0, len(rawUpstreamHosts))
	for _, h := range rawUpstreamHosts {
		for _, part := range strings.Split(h, ",") {
			if part = strings.ToLower(strings.TrimSpace(part)); part != "" {
				upstreamAllowedHosts = append(upstreamAllowedHosts, part)
			}
		}
	}

	access, err := accessSettings()
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Access:     access,
		Name:       viper.GetString("name"),
		DataPath:   dataPath,
		PolicyFile: policyFile,

		BootstrapAdmins:      bootstrapAdmins,
		BootstrapSuperAdmins: bootstrapSuperAdmins,
		LocalMode:            localMode,
		AppStateEnabled:      appStateEnabled,
		CredentialsKeyFile:   credentialsKey,
		CredentialsMarkFile:  credentialsMark,
		SeedFile:             strings.TrimSpace(viper.GetString("seed_file")),
		TestRun:              viper.GetBool("testrun"),
		OIDC: OIDCConfig{
			Issuer:        oidcIssuer,
			JWKSURL:       strings.TrimSpace(viper.GetString("oidc.jwks_url")),
			ClientID:      strings.TrimSpace(viper.GetString("oidc.client_id")),
			Audiences:     oidcAudiences,
			GroupsClaim:   oidcGroupsClaim,
			CACert:        oidcCACert,
			JWKSCacheFile: jwksCacheFile,
		},
		MTLS: MTLSConfig{
			Addr:      strings.TrimSpace(viper.GetString("mtls.addr")),
			Cert:      mtlsCert,
			Key:       mtlsKey,
			ClientCA:  mtlsClientCA,
			SANSuffix: strings.TrimSpace(viper.GetString("mtls.san_suffix")),
			PublicURL: mtlsPublicURL,
		},
		Hive:     hiveCfg,
		Nexus:    nexusCfg,
		Factory:  factoryCfg,
		Transfer: transferCfg,
		Webhook:  WebhookConfig{InternalHosts: webhookInternalHosts},
		Upstream: UpstreamConfig{
			TokenDir:     filepath.Clean(upstreamTokenDir),
			AllowedHosts: upstreamAllowedHosts,
			AllowPrivate: viper.GetBool("upstream.allow_private"),
			CACert:       upstreamCACert,
			GitHubAPIURL: strings.TrimSpace(viper.GetString("upstream.github_api_url")),
		},
		SSH: SSHConfig{
			Enabled:       viper.GetBool("ssh.enabled"),
			ListenAddr:    viper.GetString("ssh.listen_addr"),
			PublicURL:     sshPublicURL,
			KeyPath:       sshKeyPath,
			ClientKeyPath: sshClientKeyPath,
			UserCA:        sshUserCA,
			MaxTimeout:    viper.GetInt("ssh.max_timeout"),
			IdleTimeout:   viper.GetInt("ssh.idle_timeout"),
		},
		HTTP: HTTPConfig{
			Enabled:      viper.GetBool("http.enabled"),
			ListenAddr:   viper.GetString("http.listen_addr"),
			TLSKeyPath:   tlsKeyPath,
			TLSCertPath:  tlsCertPath,
			PublicURL:    httpPublicURL,
			InternalURLs: httpInternalURLs,
			CORS: CORSConfig{
				AllowedHeaders: viper.GetStringSlice("http.cors.allowed_headers"),
				AllowedOrigins: corsOrigins,
				AllowedMethods: viper.GetStringSlice("http.cors.allowed_methods"),
			},
		},
		Stats: StatsConfig{
			Enabled:    viper.GetBool("stats.enabled"),
			ListenAddr: viper.GetString("stats.listen_addr"),
		},
		Log: LogConfig{
			Format:     viper.GetString("log.format"),
			TimeFormat: viper.GetString("log.time_format"),
			Path:       viper.GetString("log.path"),
		},
		DB: DBConfig{
			Driver:     dbDriver,
			DataSource: dbDataSource,
		},
		Git: GitConfig{
			RefFormat: gitRefFormat,
		},
		LFS: LFSConfig{
			Enabled:    viper.GetBool("lfs.enabled"),
			SSHEnabled: viper.GetBool("lfs.ssh_enabled"),
		},
		Jobs: JobsConfig{
			MirrorPull:         viper.GetString("jobs.mirror_pull"),
			Maintenance:        strings.TrimSpace(viper.GetString("jobs.maintenance")),
			MaintenanceWorkers: maintWorkers,
			UpstreamSync:       strings.TrimSpace(viper.GetString("jobs.upstream_sync")),
		},
		InitialAdminKeys: pks,
	}
	cfg.StaticSettings = staticSettings(cfg)

	return cfg, nil
}

// getAdminKeysFromViper reads the initial admin keys from viper, handling
// both YAML (string slice) and env var (newline-separated string) sources.
func getAdminKeysFromViper() []string {
	// Try as string first (handles env vars correctly without space-splitting)
	raw := viper.GetString("initial_admin_keys")
	if raw != "" {
		var keys []string
		for _, k := range strings.Split(raw, "\n") {
			k = strings.TrimSpace(k)
			if k != "" {
				keys = append(keys, k)
			}
		}
		return keys
	}

	// Fall back to string slice (from YAML config files)
	return viper.GetStringSlice("initial_admin_keys")
}

// DefaultConfig returns a Config with the defaults of InitViper. It neither reads nor
// changes viper, flags or the environment.
func DefaultConfig() *Config {
	dp, _ := filepath.Abs("data")
	return DefaultConfigAt(dp)
}

// DefaultConfigAt is DefaultConfig for another data path, which must be absolute.
func DefaultConfigAt(dp string) *Config {

	sshKeyPath := filepath.Join(dp, "ssh", "combine_host_ed25519")
	sshClientKeyPath := filepath.Join(dp, "ssh", "combine_client_ed25519")

	return &Config{
		Name:     "Combine",
		DataPath: dp,
		SSH: SSHConfig{
			Enabled:       true,
			ListenAddr:    ":23231",
			PublicURL:     "ssh://localhost:23231",
			KeyPath:       sshKeyPath,
			ClientKeyPath: sshClientKeyPath,
			MaxTimeout:    0,
			IdleTimeout:   10 * 60,
		},
		HTTP: HTTPConfig{
			Enabled:    true,
			ListenAddr: ":23232",
			PublicURL:  "http://localhost:23232",
			CORS: CORSConfig{
				AllowedHeaders: []string{"Accept", "Accept-Language", "Content-Language", "Content-Type", "Origin", "X-Requested-With", "User-Agent", "Authorization", "Access-Control-Request-Method", "Access-Control-Allow-Origin"},
				AllowedMethods: []string{"GET", "HEAD", "POST", "PUT", "OPTIONS"},
				AllowedOrigins: []string{"http://localhost:23232"},
			},
		},
		Stats: StatsConfig{
			Enabled:    true,
			ListenAddr: "localhost:23233",
		},
		Log: LogConfig{
			Format:     "text",
			TimeFormat: time.DateTime,
		},
		DB: DBConfig{
			Driver:     "sqlite",
			DataSource: filepath.Join(dp, "combine.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"),
		},
		Git: GitConfig{
			RefFormat: domain.RefFormatReftable,
		},
		LFS: LFSConfig{
			Enabled:    true,
			SSHEnabled: false,
		},
		Jobs: JobsConfig{
			MirrorPull:         "@every 10m",
			Maintenance:        "@every 1h",
			MaintenanceWorkers: 2,
			UpstreamSync:       "@every 10m",
		},
		OIDC: OIDCConfig{
			GroupsClaim: "groups",
		},
		Upstream: UpstreamConfig{
			TokenDir:     filepath.Join(dp, "secrets"),
			AllowedHosts: []string{"github.com"},
		},
	}
}

// -----------------------------------------------------------------------
// Context plumbing
// -----------------------------------------------------------------------

// ContextKey is the context key for the config.
var ContextKey = struct{ string }{"config"}

// WithContext returns a new context with the configuration attached.
func WithContext(ctx context.Context, cfg *Config) context.Context {
	if cfg != nil {
		ctx = domain.WithServerSettings(ctx, cfg.Server())
	}
	return context.WithValue(ctx, ContextKey, cfg)
}

// FromContext returns the configuration from the context.
// It accepts any type with a Value method (context.Context, ssh.Context, etc.).
func FromContext(ctx interface{ Value(any) any }) *Config {
	if c, ok := ctx.Value(ContextKey).(*Config); ok {
		return c
	}
	return nil
}

// parseBootstrapPrincipals splits comma-separated entries. Only individual
// principals are accepted.
func parseBootstrapPrincipals(setting, want string, raw []string) ([]string, error) {
	var out []string
	for _, entry := range raw {
		for _, p := range strings.Split(entry, ",") {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if strings.Contains(p, "*") || strings.HasPrefix(p, "group:") || strings.HasPrefix(p, "team:") {
				return nil, fmt.Errorf("%s %q: must be %s, not a wildcard, group or team", setting, p, want)
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// -----------------------------------------------------------------------
// Environ — produces the env list passed to git hooks.
// -----------------------------------------------------------------------

// Environ returns the config as a list of environment variables.
func (c *Config) Environ() []string {
	envs := []string{
		fmt.Sprintf("COMBINE_BIN_PATH=%s", c.Program()),
	}
	if c == nil {
		return envs
	}

	envs = append(envs, []string{
		// Combine's own hooks use only this. The others are for custom hooks.
		fmt.Sprintf("%s=%s", hookConfigEnv, c.hookConfig()),
		fmt.Sprintf("COMBINE_DATA_PATH=%s", c.DataPath),
		fmt.Sprintf("COMBINE_NAME=%s", c.Name),
		fmt.Sprintf("COMBINE_INITIAL_ADMIN_KEYS=%s", strings.Join(c.InitialAdminKeys, "\n")),
		fmt.Sprintf("COMBINE_SSH_ENABLED=%t", c.SSH.Enabled),
		fmt.Sprintf("COMBINE_SSH_LISTEN_ADDR=%s", c.SSH.ListenAddr),
		fmt.Sprintf("COMBINE_SSH_PUBLIC_URL=%s", c.SSH.PublicURL),
		fmt.Sprintf("COMBINE_SSH_KEY_PATH=%s", c.SSH.KeyPath),
		fmt.Sprintf("COMBINE_SSH_CLIENT_KEY_PATH=%s", c.SSH.ClientKeyPath),
		fmt.Sprintf("COMBINE_SSH_MAX_TIMEOUT=%d", c.SSH.MaxTimeout),
		fmt.Sprintf("COMBINE_SSH_IDLE_TIMEOUT=%d", c.SSH.IdleTimeout),
		fmt.Sprintf("COMBINE_HTTP_ENABLED=%t", c.HTTP.Enabled),
		fmt.Sprintf("COMBINE_HTTP_LISTEN_ADDR=%s", c.HTTP.ListenAddr),
		fmt.Sprintf("COMBINE_HTTP_TLS_KEY_PATH=%s", c.HTTP.TLSKeyPath),
		fmt.Sprintf("COMBINE_HTTP_TLS_CERT_PATH=%s", c.HTTP.TLSCertPath),
		fmt.Sprintf("COMBINE_HTTP_PUBLIC_URL=%s", c.HTTP.PublicURL),
		fmt.Sprintf("COMBINE_HTTP_INTERNAL_URLS=%s", strings.Join(c.HTTP.InternalURLs, ",")),
		fmt.Sprintf("COMBINE_MTLS_PUBLIC_URL=%s", c.MTLS.PublicURL),
		fmt.Sprintf("COMBINE_HTTP_CORS_ALLOWED_HEADERS=%s", strings.Join(c.HTTP.CORS.AllowedHeaders, ",")),
		fmt.Sprintf("COMBINE_HTTP_CORS_ALLOWED_ORIGINS=%s", strings.Join(c.HTTP.CORS.AllowedOrigins, ",")),
		fmt.Sprintf("COMBINE_HTTP_CORS_ALLOWED_METHODS=%s", strings.Join(c.HTTP.CORS.AllowedMethods, ",")),
		fmt.Sprintf("COMBINE_STATS_ENABLED=%t", c.Stats.Enabled),
		fmt.Sprintf("COMBINE_STATS_LISTEN_ADDR=%s", c.Stats.ListenAddr),
		fmt.Sprintf("COMBINE_LOG_FORMAT=%s", c.Log.Format),
		fmt.Sprintf("COMBINE_LOG_TIME_FORMAT=%s", c.Log.TimeFormat),
		fmt.Sprintf("COMBINE_DB_DRIVER=%s", c.DB.Driver),
		fmt.Sprintf("COMBINE_DB_DATA_SOURCE=%s", c.DB.DataSource),
		fmt.Sprintf("COMBINE_GIT_REF_FORMAT=%s", c.Git.RefFormat),
		fmt.Sprintf("COMBINE_LFS_ENABLED=%t", c.LFS.Enabled),
		fmt.Sprintf("COMBINE_LFS_SSH_ENABLED=%t", c.LFS.SSHEnabled),
		fmt.Sprintf("COMBINE_JOBS_MIRROR_PULL=%s", c.Jobs.MirrorPull),
		fmt.Sprintf("COMBINE_JOBS_MAINTENANCE=%s", c.Jobs.Maintenance),
		fmt.Sprintf("COMBINE_JOBS_MAINTENANCE_WORKERS=%d", c.Jobs.MaintenanceWorkers),
		fmt.Sprintf("COMBINE_JOBS_UPSTREAM_SYNC=%s", c.Jobs.UpstreamSync),
		fmt.Sprintf("COMBINE_UPSTREAM_ALLOWED_HOSTS=%s", strings.Join(c.Upstream.AllowedHosts, ",")),
		fmt.Sprintf("COMBINE_UPSTREAM_ALLOW_PRIVATE=%t", c.Upstream.AllowPrivate),
		fmt.Sprintf("COMBINE_UPSTREAM_CA_CERT=%s", c.Upstream.CACert),
		fmt.Sprintf("COMBINE_UPSTREAM_GITHUB_API_URL=%s", c.Upstream.GitHubAPIURL),
		fmt.Sprintf("COMBINE_POLICY_FILE=%s", c.PolicyFile),
		fmt.Sprintf("COMBINE_HIVE_URL=%s", c.Hive.URL),
		fmt.Sprintf("COMBINE_HIVE_CERT=%s", c.Hive.Cert),
		fmt.Sprintf("COMBINE_HIVE_KEY=%s", c.Hive.Key),
		fmt.Sprintf("COMBINE_HIVE_CA_CERT=%s", c.Hive.CACert),
		fmt.Sprintf("COMBINE_WEBHOOK_INTERNAL_HOSTS=%s", strings.Join(c.Webhook.InternalHosts, ",")),
		fmt.Sprintf("COMBINE_BOOTSTRAP_ADMINS=%s", strings.Join(c.BootstrapAdmins, ",")),
		fmt.Sprintf("COMBINE_BOOTSTRAP_SUPER_ADMIN=%s", strings.Join(c.BootstrapSuperAdmins, ",")),
	}...)
	// Left out if not configured, because an empty value is an error.
	if v := c.Access.AllowKeyless; v != nil {
		envs = append(envs, fmt.Sprintf("%s=%t", envName("allow_keyless"), v.Value))
	}
	if v := c.Access.AnonAccess; v != nil {
		envs = append(envs, fmt.Sprintf("%s=%s", envName("anon_access"), v.Value))
	}

	return envs
}

// -----------------------------------------------------------------------
// SSH key helpers
// -----------------------------------------------------------------------

var (
	// ErrNilConfig is returned when a nil config is passed to a function.
	ErrNilConfig = fmt.Errorf("nil config")

	// ErrEmptySSHKeyPath is returned when the SSH key path is empty.
	ErrEmptySSHKeyPath = fmt.Errorf("empty SSH key path")
)

// KeyPair returns the server's SSH key pair.
func KeyPair(cfg *Config) (*keygen.SSHKeyPair, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}
	if cfg.SSH.KeyPath == "" {
		return nil, ErrEmptySSHKeyPath
	}
	return keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519))
}

// AdminKeys returns the parsed SSH public keys from the config.
func (c *Config) AdminKeys() []domain.AuthorizedKey {
	return ParseAdminKeys(c.InitialAdminKeys)
}

// Server returns what the listeners need of the settings.
func (c *Config) Server() domain.ServerSettings {
	s := domain.ServerSettings{
		HTTP: domain.HTTPSettings{
			ListenAddr:     c.HTTP.ListenAddr,
			PublicURL:      c.HTTP.PublicURL,
			InternalURLs:   c.HTTP.InternalURLs,
			MTLSPublicURL:  c.MTLS.PublicURL,
			AllowedHeaders: c.HTTP.CORS.AllowedHeaders,
			AllowedOrigins: c.HTTP.CORS.AllowedOrigins,
			AllowedMethods: c.HTTP.CORS.AllowedMethods,
		},
		SSH: domain.SSHSettings{
			ListenAddr:  c.SSH.ListenAddr,
			PublicURL:   c.SSH.PublicURL,
			HostKeyPath: c.SSH.KeyPath,
			MaxTimeout:  c.SSH.MaxTimeout,
			IdleTimeout: c.SSH.IdleTimeout,
		},
		LFS:     domain.LFSSettings{Enabled: c.LFS.Enabled, SSHEnabled: c.LFS.SSHEnabled},
		Debug:   IsDebug(),
		Verbose: IsVerbose(),
	}
	s.Stats.ListenAddr = c.Stats.ListenAddr
	if !c.SSH.Enabled {
		s.SSH.PublicURL = "" // nothing listens there
	}
	return s
}

// ParseAdminKeys parses authorized keys from either file paths or
// authorized_keys formatted strings.
func ParseAdminKeys(aks []string) []domain.AuthorizedKey {
	exist := make(map[string]struct{})
	pks := make([]domain.AuthorizedKey, 0)
	for _, key := range aks {
		if bts, err := os.ReadFile(key); err == nil {
			key = strings.TrimSpace(string(bts))
		}
		if pk, _, err := sshkey.Parse(key); err == nil {
			if _, ok := exist[key]; !ok {
				pks = append(pks, pk)
				exist[key] = struct{}{}
			}
		}
	}
	return pks
}

// IsDebug returns true if the server is running in debug mode.
func IsDebug() bool {
	debug := os.Getenv("COMBINE_DEBUG")
	return debug == "1" || debug == "true"
}

// IsVerbose returns true if the server is running in verbose mode.
func IsVerbose() bool {
	verbose := os.Getenv("COMBINE_VERBOSE")
	return IsDebug() && (verbose == "1" || verbose == "true")
}
