package config

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Combine/internal/domain"
)

// loadAccess builds the config the way a command does.
func loadAccess(t *testing.T, yaml string, env map[string]string, args ...string) (*Config, error) {
	t.Helper()
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	for _, name := range []string{"COMBINE_ALLOW_KEYLESS", "COMBINE_ANON_ACCESS"} {
		t.Setenv(name, "") // restores the variable after the test
		if v, ok := env[name]; ok {
			t.Setenv(name, v)
		} else if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := viper.ReadConfig(strings.NewReader(yaml)); err != nil {
		t.Fatal(err)
	}
	flags := pflag.NewFlagSet("daemon", pflag.ContinueOnError)
	flags.String("allow-keyless", "", "")
	flags.String("anon-access", "", "")
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	BindDaemonFlags(flags)
	return FromViper()
}

func TestAccessSettings(t *testing.T) {
	const yaml = "allow_keyless: false\nanon_access: no-access\n"
	env := map[string]string{"COMBINE_ALLOW_KEYLESS": "true", "COMBINE_ANON_ACCESS": "read-write"}
	keyless := func(v bool, src domain.SettingSource, name string) *domain.StartupValue[bool] {
		return &domain.StartupValue[bool]{Value: v, Source: src, Name: name}
	}
	anon := func(v domain.AccessLevel, src domain.SettingSource, name string) *domain.StartupValue[domain.AccessLevel] {
		return &domain.StartupValue[domain.AccessLevel]{Value: v, Source: src, Name: name}
	}

	for name, tc := range map[string]struct {
		yaml string
		env  map[string]string
		args []string
		want domain.AccessSettings
	}{
		"unset": {},
		"config file": {yaml: yaml, want: domain.AccessSettings{
			AllowKeyless: keyless(false, domain.SettingFromConfigFile, "allow_keyless"),
			AnonAccess:   anon(domain.NoAccess, domain.SettingFromConfigFile, "anon_access"),
		}},
		"environment beats config file": {yaml: yaml, env: env, want: domain.AccessSettings{
			AllowKeyless: keyless(true, domain.SettingFromEnvironment, "COMBINE_ALLOW_KEYLESS"),
			AnonAccess:   anon(domain.ReadWriteAccess, domain.SettingFromEnvironment, "COMBINE_ANON_ACCESS"),
		}},
		"flag beats environment": {yaml: yaml, env: env, args: []string{"--allow-keyless=false", "--anon-access", "read-only"}, want: domain.AccessSettings{
			AllowKeyless: keyless(false, domain.SettingFromFlag, "--allow-keyless"),
			AnonAccess:   anon(domain.ReadOnlyAccess, domain.SettingFromFlag, "--anon-access"),
		}},
		"only one": {args: []string{"--anon-access=no-access"}, want: domain.AccessSettings{
			AnonAccess: anon(domain.NoAccess, domain.SettingFromFlag, "--anon-access"),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadAccess(t, tc.yaml, tc.env, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(cfg.Access, tc.want) {
				t.Errorf("access = %+v, want %+v", cfg.Access, tc.want)
			}

			// Git hooks rebuild the config from Environ.
			hookEnv := map[string]string{}
			for _, kv := range cfg.Environ() {
				k, v, _ := strings.Cut(kv, "=")
				hookEnv[k] = v
			}
			hook, err := loadAccess(t, "", hookEnv)
			if err != nil {
				t.Fatal(err)
			}
			a, b := cfg.Access, hook.Access
			if (a.AllowKeyless == nil) != (b.AllowKeyless == nil) || (a.AnonAccess == nil) != (b.AnonAccess == nil) ||
				a.AllowKeyless != nil && a.AllowKeyless.Value != b.AllowKeyless.Value ||
				a.AnonAccess != nil && a.AnonAccess.Value != b.AnonAccess.Value {
				t.Errorf("hook access = %+v, daemon has %+v", b, a)
			}
		})
	}
}

func TestInvalidAccessSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		env  map[string]string
		args []string
		want string
	}{
		"flag keyless":     {args: []string{"--allow-keyless=no"}, want: "--allow-keyless"},
		"flag number":      {args: []string{"--allow-keyless=0"}, want: "--allow-keyless"},
		"flag anon":        {args: []string{"--anon-access=none"}, want: "--anon-access"},
		"empty flag":       {args: []string{"--anon-access="}, want: "--anon-access"},
		"env keyless":      {env: map[string]string{"COMBINE_ALLOW_KEYLESS": "off"}, want: "COMBINE_ALLOW_KEYLESS"},
		"env anon":         {env: map[string]string{"COMBINE_ANON_ACCESS": "NO-ACCESS"}, want: "COMBINE_ANON_ACCESS"},
		"empty env":        {env: map[string]string{"COMBINE_ALLOW_KEYLESS": ""}, want: "COMBINE_ALLOW_KEYLESS"},
		"empty env, file":  {yaml: "anon_access: read-only", env: map[string]string{"COMBINE_ANON_ACCESS": ""}, want: "COMBINE_ANON_ACCESS"},
		"file keyless":     {yaml: "allow_keyless: never", want: "allow_keyless"},
		"file anon":        {yaml: "anon_access: false", want: "anon_access"},
		"file anon a list": {yaml: "anon_access: [no-access]", want: "anon_access"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadAccess(t, tc.yaml, tc.env, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want+": invalid value") {
				t.Errorf("err = %v, want one about %s", err, tc.want)
			}
		})
	}
}
