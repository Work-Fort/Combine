package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestUpstreamTokenDir(t *testing.T) {
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	t.Setenv("COMBINE_DATA_PATH", "/data")
	for env, want := range map[string]string{"": "/data/secrets", "/run/secrets/": "/run/secrets", "tokens": "/data/tokens"} {
		t.Setenv("COMBINE_UPSTREAM_TOKEN_DIR", env)
		cfg, err := FromViper()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Upstream.TokenDir; got != want {
			t.Errorf("token directory for %q = %q, want %q", env, got, want)
		}
	}
}

func TestStaticSettings(t *testing.T) {
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)

	load := func(args ...string) map[string]domain.StaticSetting {
		t.Helper()
		flags := pflag.NewFlagSet("daemon", pflag.ContinueOnError)
		flags.String("git-ref-format", "reftable", "")
		flags.String("git-maintenance-schedule", "@every 1h", "")
		flags.Int("git-maintenance-workers", 2, "")
		flags.String("upstream-sync-schedule", "@every 10m", "")
		flags.String("upstream-token-file", "", "")
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		BindDaemonFlags(flags)
		cfg, err := FromViper()
		if err != nil {
			t.Fatal(err)
		}
		return cfg.StaticSettings
	}

	if got := load(); len(got) != 0 {
		t.Errorf("defaults reported as configured: %v", got)
	}

	if err := viper.ReadConfig(strings.NewReader("git:\n  ref_format: files\njobs:\n  mirror_pull: \"@every 3m\"\n  maintenance_workers: 7\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMBINE_JOBS_MAINTENANCE_WORKERS", "5")
	t.Setenv("COMBINE_JOBS_UPSTREAM_SYNC", "@every 9m")
	t.Setenv("COMBINE_DATA_PATH", "/data")
	got := load("--upstream-token-file", "/s/default,Acme=acme.tok", "--upstream-sync-schedule", "@hourly", "--git-maintenance-schedule", "")
	want := map[string]domain.StaticSetting{
		domain.SettingUpstreamTokenFiles:    {Value: "acme=/data/acme.tok,/s/default", Source: domain.SettingFromFlag, Name: "--upstream-token-file"},
		domain.SettingUpstreamSyncSchedule:  {Value: "@hourly", Source: domain.SettingFromFlag, Name: "--upstream-sync-schedule"},
		domain.SettingGitMaintenanceWorkers: {Value: "5", Source: domain.SettingFromEnvironment, Name: "COMBINE_JOBS_MAINTENANCE_WORKERS"},
		domain.SettingGitRefFormat:          {Value: "files", Source: domain.SettingFromConfigFile, Name: "git.ref_format"},
		domain.SettingMirrorPullSchedule:    {Value: "@every 3m", Source: domain.SettingFromConfigFile, Name: "jobs.mirror_pull"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("static settings = %v, want %v", got, want)
	}
}
