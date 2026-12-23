package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func loadWebhookHosts(t *testing.T, env, yaml string) (*Config, error) {
	t.Helper()
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	t.Setenv("COMBINE_DATA_PATH", t.TempDir())
	t.Setenv("COMBINE_WEBHOOK_INTERNAL_HOSTS", env)
	if yaml != "" {
		file := filepath.Join(t.TempDir(), "combine.yaml")
		if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		viper.SetConfigFile(file)
		if err := viper.ReadInConfig(); err != nil {
			t.Fatal(err)
		}
	}
	return FromViper()
}

func TestWebhookInternalHosts(t *testing.T) {
	for name, c := range map[string]struct {
		env, yaml string
		want      []string
	}{
		"default":     {},
		"environment": {env: "Flow.Example.Invalid, hooks", want: []string{"flow.example.invalid", "hooks"}},
		"config file": {yaml: "webhook:\n  internal_hosts: [Flow.example.invalid, 1and1.example]\n", want: []string{"flow.example.invalid", "1and1.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadWebhookHosts(t, c.env, c.yaml)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.Webhook.InternalHosts, c.want) {
				t.Errorf("got %q, want %q", cfg.Webhook.InternalHosts, c.want)
			}
		})
	}
}

func TestInvalidWebhookInternalHosts(t *testing.T) {
	for bad, reason := range map[string]string{
		"*": "wildcards", "*.example.invalid": "wildcards", "flow.*": "wildcards",
		"10.0.0.1": "IP addresses", "fd12::2": "IP addresses", "[fd12::2]": "IP addresses", "::ffff:10.0.0.1": "IP addresses",
		"127.1": "IP addresses", "2130706433": "IP addresses", "0x7f000001": "IP addresses",
		"10.0.0.0/8": "address ranges", "fd00::/8": "address ranges",
		"https://flow.example.invalid": "exact hostname", "flow.example.invalid:17444": "exact hostname",
		"flow.example.invalid.": "exact hostname", ".example.invalid": "exact hostname", "flow.example.invalid/x": "exact hostname",
	} {
		_, err := loadWebhookHosts(t, "good.example.invalid,"+bad, "")
		if err == nil || !strings.HasPrefix(err.Error(), "COMBINE_WEBHOOK_INTERNAL_HOSTS: ") || !strings.Contains(err.Error(), reason) {
			t.Errorf("%q: got error %v, want one about %s", bad, err, reason)
		}
	}
	if _, err := loadWebhookHosts(t, "", "webhook:\n  internal_hosts: ['*.example.invalid']\n"); err == nil || !strings.HasPrefix(err.Error(), "webhook.internal_hosts: ") {
		t.Errorf("config file: got error %v", err)
	}
}

// The update hook, a process of its own, sends push webhooks.
func TestHooksGetWebhookSettings(t *testing.T) {
	cfg := &Config{
		Webhook: WebhookConfig{InternalHosts: []string{"a.example", "b.example"}},
		Hive:    HiveConfig{Cert: "/c.crt", Key: "/c.key", CACert: "/ca.pem"},
	}
	env := cfg.Environ()
	for _, want := range []string{
		"COMBINE_WEBHOOK_INTERNAL_HOSTS=a.example,b.example",
		"COMBINE_HIVE_CERT=/c.crt", "COMBINE_HIVE_KEY=/c.key", "COMBINE_HIVE_CA_CERT=/ca.pem",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("hooks do not get %q", want)
		}
	}
}

// Hooks read the config file again, but must keep the list that the daemon
// checked at its start.
func TestHooksIgnoreChangedInternalHosts(t *testing.T) {
	const changed = "webhook:\n  internal_hosts: [later.example]\n"
	for name, c := range map[string]struct {
		daemonEnv, daemonYAML string
		want                  []string
	}{
		"none":             {},
		"from environment": {daemonEnv: "a.example,b.example", want: []string{"a.example", "b.example"}},
		"from config file": {daemonYAML: "webhook:\n  internal_hosts: [a.example, b.example]\n", want: []string{"a.example", "b.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			daemon, err := loadWebhookHosts(t, c.daemonEnv, c.daemonYAML)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(daemon.Webhook.InternalHosts, c.want) {
				t.Fatalf("daemon: got %q, want %q", daemon.Webhook.InternalHosts, c.want)
			}
			var env string
			for _, kv := range daemon.Environ() {
				if v, ok := strings.CutPrefix(kv, "COMBINE_WEBHOOK_INTERNAL_HOSTS="); ok {
					env = v
				}
			}
			hook, err := loadWebhookHosts(t, env, changed)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(hook.Webhook.InternalHosts, c.want) {
				t.Errorf("hook: got %q, want %q", hook.Webhook.InternalHosts, c.want)
			}
		})
	}
}

func TestCheckWebhooks(t *testing.T) {
	hosts := WebhookConfig{InternalHosts: []string{"a.example"}}
	if err := (&Config{}).CheckWebhooks(); err != nil {
		t.Errorf("no internal hosts: %v", err)
	}
	if err := (&Config{Webhook: hosts, Hive: HiveConfig{Cert: "c"}}).CheckWebhooks(); err == nil {
		t.Error("accepted internal hosts without a client key")
	}
	if err := (&Config{Webhook: hosts, Hive: HiveConfig{Cert: "c", Key: "k"}}).CheckWebhooks(); err != nil {
		t.Errorf("with a certificate: %v", err)
	}
}
