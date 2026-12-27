package jobs

import (
	"io"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/cron"
	"github.com/Work-Fort/Combine/tests/testports"
)

// A saved schedule replaces the one the running scheduler uses.
func TestSchedulesFollowSettings(t *testing.T) {
	st, err := infra.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := log.New(io.Discard)
	ctx := log.WithContext(config.WithContext(t.Context(), config.DefaultConfig()), logger)
	svc := settings.New(st, map[string]domain.StaticSetting{
		domain.SettingGitMaintenanceSchedule: {Value: "@every 2h", Source: domain.SettingFromFlag},
		domain.SettingMirrorPullSchedule:     {Value: "not a schedule", Source: domain.SettingFromEnvironment},
		domain.SettingForgeDriftSchedule:     {Value: "disabled", Source: domain.SettingFromFlag},

		domain.SettingWebBundleCleanupSchedule: {Value: "disabled", Source: domain.SettingFromFlag},
	}, logger)
	dir := t.TempDir()
	ctx = backend.WithContext(ctx, backend.New(ctx, st, backend.BackendConfig{Ports: testports.New(dir), DataDir: dir, Settings: svc}, logger))

	sched := cron.NewScheduler(ctx)
	s := NewSchedules(ctx, sched)
	s.Apply()
	svc.OnChange(s.Apply)
	sched.Start()
	defer sched.Shutdown()

	// expect checks the time until each entry runs next, shortest first.
	expect := func(when string, want ...time.Duration) {
		t.Helper()
		entries := sched.Entries()
		if len(entries) != len(want) {
			t.Fatalf("%s: %d jobs scheduled, want %d", when, len(entries), len(want))
		}
		for i, e := range entries {
			if left := time.Until(e.Next); left > want[i] || left < want[i]-30*time.Second {
				t.Errorf("%s: job %d runs in %s, want %s", when, i, left, want[i])
			}
		}
	}
	set := func(key, value string, ok bool) {
		t.Helper()
		if err := svc.Set(t.Context(), domain.SettingActor{Name: "test"}, map[string]string{key: value}); (err == nil) != ok {
			t.Fatalf("set %s = %q: %v", key, value, err)
		}
	}

	// The upstream sync of auto repositories runs every 10 minutes by default.
	expect("flag", 10*time.Minute, 2*time.Hour)
	set(domain.SettingGitMaintenanceSchedule, "@every 10m", true)
	expect("database", 10*time.Minute, 10*time.Minute)
	set(domain.SettingGitMaintenanceSchedule, "@every 1s", false)
	expect("rejected", 10*time.Minute, 10*time.Minute)
	set(domain.SettingUpstreamSyncSchedule, "@every 5m", true)
	expect("changed", 5*time.Minute, 10*time.Minute)

	id := s.active["git-maintenance"].id
	set(domain.SettingMirrorPullSchedule, "@every 20m", true)
	expect("repaired", 5*time.Minute, 10*time.Minute, 20*time.Minute)
	if s.active["git-maintenance"].id != id {
		t.Error("an unrelated change restarted the maintenance interval")
	}

	set(domain.SettingGitMaintenanceSchedule, "off", true)
	set(domain.SettingMirrorPullSchedule, "disabled", true)
	expect("disabled", 5*time.Minute)
	set(domain.SettingUpstreamSyncSchedule, "disabled", true)
	expect("all disabled")
}
