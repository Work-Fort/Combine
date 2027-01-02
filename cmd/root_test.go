package cmd

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Combine/internal/config"
)

// Hooks must keep the settings that the daemon checked at its start, whatever
// happens to the config file afterwards.
func TestHooksUseDaemonConfig(t *testing.T) {
	const changed = `
hive: {url: "https://later.example", cert: later.crt, key: later.key, ca_cert: later.pem}
upstream: {allowed_hosts: [later.example], allow_private: true, ca_cert: later.pem, token_dir: later, token_file: later}
webhook: {internal_hosts: [later.example]}
http: {internal_urls: ["https://later.example"], cors: {allowed_headers: [Later]}}
mtls: {addr: ":1", public_url: "https://later.example"}
oidc: {issuer: "https://later.example"}
bootstrap_admins: [later]
bootstrap_super_admin: [later]
policy_file: later.json
allow_keyless: true
anon_access: admin-access
local_mode: true
jobs: {mirror_pull: "@every 1m"}
`
	for name, yaml := range map[string]string{
		"empty": `
hive: {ca_cert: ""}
upstream: {allowed_hosts: []}
`,
		"not empty": `
name: "Our forge, really"
hive: {url: "https://hive.example", cert: c.crt, key: c.key, ca_cert: ca.pem}
upstream: {allowed_hosts: [a.example, b.example], ca_cert: up.pem, token_dir: tokens, token_file: "org=t1,t2"}
webhook: {internal_hosts: [a.example, b.example]}
http: {internal_urls: ["https://in.example"], cors: {allowed_headers: [A, B]}}
mtls: {addr: ":2", public_url: "https://mtls.example"}
oidc: {issuer: "https://id.example", audiences: [x, y]}
bootstrap_admins: [a, b]
bootstrap_super_admin: [c]
policy_file: /policy.json
allow_keyless: false
anon_access: read-only
app_state: {enabled: true}
jobs: {mirror_pull: "@every 5m"}
`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, kv := range os.Environ() {
				if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "COMBINE_") {
					t.Setenv(k, "") // restores the variable after the test
					os.Unsetenv(k)
				}
			}
			t.Setenv("COMBINE_DATA_PATH", dir)
			paths := config.GlobalPaths
			t.Cleanup(func() { config.GlobalPaths = paths; viper.Reset(); config.InitViper() })
			config.GlobalPaths = config.Paths{ConfigDir: dir, StateDir: dir}

			load := func(yaml string, c *cobra.Command) *config.Config {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "combine.yaml"), []byte(yaml), 0o600); err != nil {
					t.Fatal(err)
				}
				viper.Reset()
				config.InitViper()
				cfg, err := loadConfig(c)
				if err != nil {
					t.Fatal(err)
				}
				return cfg
			}
			group, hook := &cobra.Command{Use: "hook"}, &cobra.Command{Use: "update"}
			group.AddCommand(hook)

			daemon := load(yaml, &cobra.Command{Use: "daemon"})
			if name == "empty" && (daemon.Hive.CACert != "" || len(daemon.Upstream.AllowedHosts) != 0) {
				t.Fatalf("daemon: hive CA %q, upstream hosts %q, want none", daemon.Hive.CACert, daemon.Upstream.AllowedHosts)
			}
			for _, kv := range daemon.Environ() {
				k, v, _ := strings.Cut(kv, "=")
				t.Setenv(k, v)
			}
			t.Setenv("COMBINE_LOG_PATH", "/hooks.log")

			got := load(changed, hook)
			want := *daemon
			want.Log.Path = "/hooks.log"
			if !reflect.DeepEqual(got, &want) {
				t.Errorf("hook:\n%+v\ndaemon:\n%+v", got, &want)
			}

			t.Setenv("COMBINE_HOOK_CONFIG", "")
			if _, err := loadConfig(hook); err == nil {
				t.Error("hook accepted an empty config from the daemon")
			}
		})
	}
}

// Git starts hooks without a home directory. That must not make them fail, because Git
// would then refuse every push.
func TestHooksNeedNoHome(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	paths := config.GlobalPaths
	t.Cleanup(func() { config.GlobalPaths = paths })
	// Nobody can make a directory below a file, not even root.
	config.GlobalPaths = config.Paths{ConfigDir: filepath.Join(file, "config"), StateDir: filepath.Join(file, "state")}
	for _, kv := range config.DefaultConfigAt(t.TempDir()).Environ() {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}

	group, hook := &cobra.Command{Use: "hook"}, &cobra.Command{Use: "pre-receive"}
	group.AddCommand(hook)
	hook.SetContext(t.Context())
	if err := rootCmd.PersistentPreRunE(hook, nil); err != nil {
		t.Errorf("hook: %v", err)
	}
	other := &cobra.Command{Use: "daemon"}
	other.SetContext(t.Context())
	if err := rootCmd.PersistentPreRunE(other, nil); err == nil {
		t.Error("the daemon started without its directories")
	}
}
