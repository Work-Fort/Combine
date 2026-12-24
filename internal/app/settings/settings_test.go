package settings_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
)

var alice = domain.SettingActor{ID: "sub-alice", Name: "alice", AuthMethod: "oidc"}

// eachStore runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on Postgres.
func eachStore(t *testing.T, fn func(t *testing.T, st domain.Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		st, err := infra.Open("")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		fn(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		st, err := infra.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, q := range []string{"DELETE FROM setting_changes", "DELETE FROM settings WHERE key LIKE 'git%' OR key LIKE '%schedule' OR key = 'upstream_token_files'"} {
			if _, err := db.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		fn(t, st)
	})
}

func newService(st domain.Store, static map[string]domain.StaticSetting) *settings.Service {
	return settings.New(st, static, log.New(io.Discard)).WithUpstreamTokenDir("/s")
}

// A default given at startup, as in local mode, is still only a default.
func TestStartupDefault(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		const key = domain.SettingGitMaintenanceWorkers
		s := newService(st, map[string]domain.StaticSetting{key: {Value: "3", Source: domain.SettingFromDefault}})
		if got, err := s.Get(t.Context(), key); err != nil || got.Value != "3" || got.Default != "3" || got.Source != domain.SettingFromDefault {
			t.Errorf("unset = %+v, %v", got, err)
		}
		if err := s.Set(t.Context(), domain.SettingActor{}, map[string]string{key: "5"}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(t.Context(), key); err != nil || got.Value != "5" || got.Default != "3" || got.Source != domain.SettingFromDatabase {
			t.Errorf("set = %+v, %v", got, err)
		}
	})
}

func TestPrecedenceAndAudit(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		// An out-of-range flag keeps working: the bounds are for saving only.
		s := newService(st, map[string]domain.StaticSetting{
			domain.SettingGitMaintenanceWorkers: {Value: "100", Source: domain.SettingFromFlag, Name: "--git-maintenance-workers"},
		})
		expect := func(key, value string, source domain.SettingSource) {
			t.Helper()
			got, err := s.Get(ctx, key)
			if err != nil || got.Value != value || got.Source != source || got.Invalid != nil {
				t.Errorf("%s = %q from %s (%v), %v; want %q from %s", key, got.Value, got.Source, got.Invalid, err, value, source)
			}
			if v, err := s.Usable(ctx, key); err != nil || v != value {
				t.Errorf("usable %s = %q, %v", key, v, err)
			}
		}
		expect(domain.SettingGitMaintenanceWorkers, "100", domain.SettingFromFlag)
		expect(domain.SettingGitMaintenanceSchedule, "@every 1h", domain.SettingFromDefault)
		expect(domain.SettingGitRefFormat, "reftable", domain.SettingFromDefault)

		for _, v := range []string{"4", " 5 "} {
			if err := s.Set(ctx, alice, map[string]string{domain.SettingGitMaintenanceWorkers: v}); err != nil {
				t.Fatal(err)
			}
		}
		expect(domain.SettingGitMaintenanceWorkers, "5", domain.SettingFromDatabase)

		changes, err := s.Changes(ctx, 10)
		if err != nil || len(changes) != 2 {
			t.Fatalf("changes = %v, %v", changes, err)
		}
		if c := changes[0]; c.Key != domain.SettingGitMaintenanceWorkers || c.OldValue != "4" || c.NewValue != "5" || c.Actor != alice || time.Since(c.CreatedAt) > time.Minute {
			t.Errorf("newest change = %+v", c)
		}
		if c := changes[1]; c.OldValue != "" || c.NewValue != "4" {
			t.Errorf("first change = %+v", c)
		}
		if changes, err := s.Changes(ctx, 1); err != nil || len(changes) != 1 {
			t.Errorf("limit ignored: %v, %v", changes, err)
		}

		// A value that did not come through Set is reported, not used.
		if err := st.SetSetting(ctx, domain.SettingGitMaintenanceWorkers, "lots"); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx, domain.SettingGitMaintenanceWorkers); err != nil || got.Invalid == nil || got.Value != "lots" {
			t.Errorf("invalid row = %+v, %v", got, err)
		}
		if v, err := s.Usable(ctx, domain.SettingGitMaintenanceWorkers); err != nil || v != "100" {
			t.Errorf("usable = %q, %v", v, err)
		}

		list, err := s.List(ctx)
		if err != nil || len(list) != 23 {
			t.Fatalf("list = %v, %v", list, err)
		}
		for _, key := range []string{"allow_keyless", "anon_access", "nope"} {
			if _, err := s.Get(ctx, key); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("get %s: %v", key, err)
			}
			if err := s.Set(ctx, alice, map[string]string{key: "true"}); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("set %s: %v", key, err)
			}
		}
	})
}

// A startup value is saved once, and never replaces what the database has.
func TestImport(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		const key = domain.SettingUpstreamTokenFiles
		s := newService(st, nil)
		expect := func(value string, changes int) {
			t.Helper()
			got, err := s.Get(ctx, key)
			if err != nil || got.Value != value || got.Source != domain.SettingFromDatabase {
				t.Errorf("value = %+v, %v; want %q", got, err, value)
			}
			if list, err := s.Changes(ctx, 10); err != nil || len(list) != changes {
				t.Errorf("changes = %v, %v; want %d", list, err, changes)
			}
		}
		for _, v := range []string{"Acme=/s/a", "acme=/s/other"} {
			if err := s.Import(ctx, alice, key, v); err != nil {
				t.Fatal(err)
			}
			expect("acme=/s/a", 1)
		}
		// Clearing the list is a choice that a restart must not undo.
		if err := s.Set(ctx, alice, map[string]string{key: ""}); err != nil {
			t.Fatal(err)
		}
		if err := s.Import(ctx, alice, key, "acme=/s/a"); err != nil {
			t.Fatal(err)
		}
		expect("", 2)
		if err := s.Import(ctx, alice, key, "acme=relative"); !errors.Is(err, domain.ErrInvalidSetting) {
			t.Errorf("invalid import = %v", err)
		}
	})
}

// Token files must be in the token directory, unless the operator gave them at
// startup. A stored one that is not is skipped without affecting other owners.
func TestUpstreamTokenDir(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		const key = domain.SettingUpstreamTokenFiles
		root := t.TempDir()
		dir := filepath.Join(root, "secrets")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		inside, outside, startup, link := filepath.Join(dir, "a"), filepath.Join(root, "db"), filepath.Join(root, "startup"), filepath.Join(dir, "link")
		if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		var logged bytes.Buffer
		s := settings.New(st, map[string]domain.StaticSetting{
			key: {Value: "boot=" + startup, Source: domain.SettingFromEnvironment, Name: "COMBINE_UPSTREAM_TOKEN_FILE"},
		}, log.New(&logged)).WithUpstreamTokenDir(dir)

		expect := func(s *settings.Service, owner, want string) {
			t.Helper()
			got, err := s.UpstreamTokenFile(ctx, owner)
			if got != want || (err != nil) != (want == "") {
				t.Errorf("token file of %s = %q, %v; want %q", owner, got, err, want)
			}
		}
		expect(s, "boot", startup)

		for _, path := range []string{outside, link, dir, "relative"} {
			if err := s.Set(ctx, alice, map[string]string{key: "acme=" + path}); !errors.Is(err, domain.ErrInvalidSetting) {
				t.Errorf("saved %s: %v", path, err)
			}
		}
		if err := s.Set(ctx, alice, map[string]string{key: "Acme=" + inside + ",boot=" + startup}); err != nil {
			t.Fatal(err)
		}
		expect(s, "ACME", inside)
		expect(s, "boot", startup)
		// Without the startup value, its path is like any other.
		expect(newService(st, nil).WithUpstreamTokenDir(dir), "boot", "")
		// Nothing is allowed if the directory is not set.
		expect(newService(st, nil).WithUpstreamTokenDir(""), "acme", "")

		logged.Reset()
		if err := st.SetSetting(ctx, key, "acme="+inside+",bad="+outside+",link="+link+","+inside); err != nil {
			t.Fatal(err)
		}
		expect(s, "acme", inside)
		expect(s, "other", inside)
		if logged.Len() != 0 {
			t.Errorf("logged for allowed files: %s", &logged)
		}
		// The default token must not stand in for a refused one.
		expect(s, "bad", "")
		expect(s, "link", "")
		if out := logged.String(); !strings.Contains(out, "ERRO") || !strings.Contains(out, "owner=bad") || !strings.Contains(out, "owner=link") {
			t.Errorf("log = %s", out)
		}
	})
}

func TestValidation(t *testing.T) {
	schedules := map[string]string{
		"@every 1m": "@every 1m", "@every 1h30m": "@every 1h30m", "@daily": "@daily", "*/15 * * * *": "*/15 * * * *",
		" 0 3 * * 1 ": "0 3 * * 1", "OFF": "disabled", "Disabled": "disabled", "CRON_TZ=UTC 0 3 * * *": "CRON_TZ=UTC 0 3 * * *",
		"": "", "@every": "", "@every 59s": "", "@every 0s": "", "@every -5m": "", "TZ=UTC @every 1s": "", "@every x": "",
		"* * * *": "", "61 * * * *": "", "* * * * * *": "", "0 0 31 2 *": "", "hourly": "", "TZ=UTC": "", "CRON_TZ=": "",
		"TZ=Nowhere/None 0 3 * * *": "", "0 3 * * *" + strings.Repeat(" ", 200) + "1": "",
	}
	tests := map[string]map[string]string{
		domain.SettingGitMaintenanceSchedule: schedules,
		domain.SettingUpstreamSyncSchedule:   schedules,
		domain.SettingMirrorPullSchedule:     schedules,
		domain.SettingGitMaintenanceWorkers:  {"1": "1", "64": "64", "007": "7", "0": "", "-1": "", "65": "", "2.5": "", "two": "", "": "", "99999999999999999999": ""},
		domain.SettingUpstreamTokenFiles: {
			"/s/default, KazW=/s/kazw,Acme=/s/acme": "acme=/s/acme,kazw=/s/kazw,/s/default",
			"acme=relative":                         "", "relative": "", "/s": "", "/sx/a": "", "acme=/s/a,/etc/passwd": "", "acme=/s/../etc/passwd": "", "/a,/b": "", "acme=/a,ACME=/b": "", "a/b=/x": "",
		},
		domain.SettingGitRefFormat:                {"files": "files", "reftable": "reftable", "": "", "Files": "", "x": ""},
		domain.SettingUpstreamEventsPollInterval:  {"0": "0s", "10s": "10s", "90s": "1m30s", "9s": "", "-1m": "", "60": ""},
		domain.SettingUpstreamEventsRetentionDays: {"0": "0", "36500": "36500", "-1": "", "36501": "", "30d": ""},
		domain.SettingCIMaxReruns:                 {"0": "0", "3": "3", "10": "10", "11": "", "-1": "", "2.5": "", "": ""},
		domain.SettingWebBundleBudget: {
			"100GiB": "100GiB", "102400 MiB": "100GiB", "1024": "1024", "1000": "1000", "100GB": "100000000000", "0": "0", "0.5TiB": "512GiB",
			"": "", "-1": "", "lots": "", "2EiB": "",
		},
		domain.SettingAppStateSnapshotFiles:   {"1": "1", "1000": "1000", "0": "", "1001": ""},
		domain.SettingAppStateSnapshotSize:    {"32MiB": "32MiB", "1GiB": "1GiB", "0": "", "1025MiB": "", "x": ""},
		domain.SettingAppStateUserLimit:       {"512 MiB": "512MiB", "0": "0", "-1": "", "x": ""},
		domain.SettingAppStateBudget:          {"20GiB": "20GiB", "0": "0", "2EiB": "", "x": ""},
		domain.SettingAppStateWritesPerMinute: {"1": "1", "0": "", "1001": ""},
		domain.SettingAppStateKeepSnapshots:   {"1": "1", "0": "", "1001": ""},
		domain.SettingAppStateInvitationDays:  {"1": "1", "365": "365", "0": "", "366": ""},
		domain.SettingHiveSyncInterval:        {"5s": "5s", "15m": "15m0s", "4s": "", "16m": "", "0": ""},
		domain.SettingHiveTeamStaleAfter:      {"1h": "1h0m0s", "168h": "168h0m0s", "59m": "", "169h": ""},
	}
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		s := newService(st, nil)
		notified := 0
		s.OnChange(func() { notified++ })
		for key, values := range tests {
			for in, want := range values {
				before, err := s.Get(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				calls := notified
				err = s.Set(ctx, alice, map[string]string{key: in})
				after, getErr := s.Get(ctx, key)
				if getErr != nil {
					t.Fatal(getErr)
				}
				if want == "" {
					if !errors.Is(err, domain.ErrInvalidSetting) || after.Value != before.Value || after.Source != before.Source || notified != calls {
						t.Errorf("%s = %q: err %v, value %q -> %q", key, in, err, before.Value, after.Value)
					}
					continue
				}
				if err != nil || after.Value != want || after.Source != domain.SettingFromDatabase {
					t.Errorf("%s = %q: got %q, %v; want %q", key, in, after.Value, err, want)
				}
			}
		}

		// One bad value rejects all of them.
		if err := s.Set(ctx, alice, map[string]string{domain.SettingGitRefFormat: "reftable", domain.SettingGitMaintenanceWorkers: "3"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ctx, alice, map[string]string{domain.SettingGitRefFormat: "files", domain.SettingGitMaintenanceWorkers: "0"}); !errors.Is(err, domain.ErrInvalidSetting) {
			t.Errorf("err = %v", err)
		}
		if got, err := s.Get(ctx, domain.SettingGitRefFormat); err != nil || got.Value != "reftable" {
			t.Errorf("rejected change was saved in part: %+v, %v", got, err)
		}
	})
}

// Changes from another process reach the listeners through Watch, once each.
func TestWatch(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		daemon, other := newService(st, nil), newService(st, nil)
		calls := make(chan struct{}, 100)
		daemon.OnChange(func() { calls <- struct{}{} })
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); daemon.Watch(ctx, 5*time.Millisecond) }()
		defer func() { cancel(); <-done }()

		wait := func() {
			t.Helper()
			select {
			case <-calls:
			case <-time.After(5 * time.Second):
				t.Fatal("listener not called")
			}
		}
		wait() // the first look always applies
		if err := other.Set(t.Context(), alice, map[string]string{domain.SettingGitMaintenanceWorkers: "9"}); err != nil {
			t.Fatal(err)
		}
		wait()
		time.Sleep(50 * time.Millisecond)
		if len(calls) != 0 {
			t.Error("listener called without a change")
		}
	})
}
