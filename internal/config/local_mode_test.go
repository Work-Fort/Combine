package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func TestLocalMode(t *testing.T) {
	load := func(t *testing.T, env map[string]string, args ...string) (*Config, error) {
		t.Helper()
		reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
		reset()
		t.Cleanup(reset)
		t.Setenv("COMBINE_DATA_PATH", t.TempDir())
		for name, value := range env {
			t.Setenv(name, value)
		}
		flags := pflag.NewFlagSet("daemon", pflag.ContinueOnError)
		flags.Bool("local-mode", false, "")
		for _, name := range []string{"seed-file", "oidc-jwks-url", "policy-file"} {
			flags.String(name, "", "")
		}
		flags.StringSlice("bootstrap-admin", nil, "")
		flags.StringSlice("bootstrap-super-admin", nil, "")
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		BindDaemonFlags(flags)
		return FromViper()
	}

	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		on   bool
		err  string
	}{
		"off":                       {},
		"flag":                      {args: []string{"--local-mode", "--seed-file=/s", "--oidc-jwks-url=http://k"}, on: true},
		"environment":               {env: map[string]string{"COMBINE_LOCAL_MODE": "true", "COMBINE_SEED_FILE": "/s", "COMBINE_OIDC_JWKS_URL": "http://k"}, on: true},
		"flag over environment":     {env: map[string]string{"COMBINE_LOCAL_MODE": "true"}, args: []string{"--local-mode=false"}},
		"seed without local mode":   {args: []string{"--seed-file=/s"}, err: "--seed-file requires --local-mode"},
		"policy file":               {args: []string{"--local-mode", "--policy-file=/p"}, err: "--policy-file"},
		"bootstrap admin":           {args: []string{"--local-mode", "--bootstrap-admin=a"}, err: "--bootstrap-admin"},
		"bootstrap super admin":     {args: []string{"--local-mode", "--bootstrap-super-admin=a"}, err: "--bootstrap-super-admin"},
		"bootstrap super admin env": {env: map[string]string{"COMBINE_BOOTSTRAP_SUPER_ADMIN": "a"}, args: []string{"--local-mode"}, err: "--bootstrap-super-admin"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := load(t, c.env, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			err = cfg.CheckLocalMode()
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || cfg.LocalMode != c.on {
				t.Errorf("local mode = %t, %v, want %t", cfg.LocalMode, err, c.on)
			}
			if c.on && (cfg.SeedFile != "/s" || cfg.OIDC.JWKSURL != "http://k" || filepath.Base(cfg.OIDC.JWKSCacheFile) != "oidc-jwks-cache.json") {
				t.Errorf("config = %q, %+v", cfg.SeedFile, cfg.OIDC)
			}
		})
	}

	// A typo must not start the server without the policy.
	for _, value := range []string{"yes", "", "on"} {
		if _, err := load(t, map[string]string{"COMBINE_LOCAL_MODE": value}); err == nil {
			t.Errorf("accepted COMBINE_LOCAL_MODE=%q", value)
		}
	}
}
