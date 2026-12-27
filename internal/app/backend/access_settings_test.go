package backend_test

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/tests/testports"
)

// Runs on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a disposable
// database, on Postgres.
func TestAccessSettings(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testAccessSettings(t, "sqlite", filepath.Join(t.TempDir(), "combine.db"))
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		testAccessSettings(t, "pgx", dsn)
	})
}

func testAccessSettings(t *testing.T, driver, dsn string) {
	st, err := infra.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// setRows replaces both rows. An empty value leaves the row out.
	setRows := func(t *testing.T, keyless, anon string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), "DELETE FROM settings WHERE key IN ('allow_keyless', 'anon_access')"); err != nil {
			t.Fatal(err)
		}
		for key, value := range map[string]string{domain.SettingAllowKeyless: keyless, domain.SettingAnonAccess: anon} {
			if value == "" {
				continue
			}
			if err := st.SetSetting(t.Context(), key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer setRows(t, "true", "read-only")

	startup := func(keyless bool, anon domain.AccessLevel) domain.AccessSettings {
		return domain.AccessSettings{
			AllowKeyless: &domain.StartupValue[bool]{Value: keyless, Source: domain.SettingFromFlag, Name: "--allow-keyless"},
			AnonAccess:   &domain.StartupValue[domain.AccessLevel]{Value: anon, Source: domain.SettingFromEnvironment, Name: "COMBINE_ANON_ACCESS"},
		}
	}

	for _, tc := range []struct {
		name          string
		keyless, anon string // rows
		migrated      bool   // keep the rows the migration made
		access        domain.AccessSettings
		wantKeyless   bool
		wantAnon      domain.AccessLevel
		wantLog       []string
		wantWarnings  int
		wantErr       string
	}{
		{
			name: "upgrade with default rows", migrated: true,
			wantKeyless: true, wantAnon: domain.ReadOnlyAccess,
			wantLog: []string{"setting=allow_keyless value=true source=database", "setting=anon_access value=read-only source=database"},
		},
		{
			name: "upgrade with changed rows", keyless: "false", anon: "no-access",
			wantKeyless: false, wantAnon: domain.NoAccess, wantWarnings: 2,
			wantLog: []string{"set --allow-keyless instead", "set --anon-access instead", "value=no-access source=database"},
		},
		{
			name: "upgrade with opened row", keyless: "true", anon: "read-write",
			wantKeyless: true, wantAnon: domain.ReadWriteAccess, wantWarnings: 1,
			wantLog: []string{"set --anon-access instead"},
		},
		{
			name:        "upgrade without rows",
			wantKeyless: true, wantAnon: domain.ReadOnlyAccess,
			wantLog: []string{"setting=allow_keyless value=true source=default", "setting=anon_access value=read-only source=default"},
		},
		{
			name: "startup closes", keyless: "true", anon: "read-write", access: startup(false, domain.NoAccess),
			wantKeyless: false, wantAnon: domain.NoAccess, wantWarnings: 2,
			wantLog: []string{"value=false source=flag", "value=no-access source=environment", "--allow-keyless overrides the database", "COMBINE_ANON_ACCESS overrides the database", "database=read-write"},
		},
		{
			name: "startup opens", keyless: "false", anon: "no-access", access: startup(true, domain.ReadOnlyAccess),
			wantKeyless: true, wantAnon: domain.ReadOnlyAccess, wantWarnings: 2,
			wantLog: []string{"--allow-keyless overrides the database", "database=no-access"},
		},
		{
			name: "startup agrees", keyless: "false", anon: "no-access", access: startup(false, domain.NoAccess),
			wantKeyless: false, wantAnon: domain.NoAccess,
		},
		{
			name: "startup without rows", access: startup(false, domain.NoAccess),
			wantKeyless: false, wantAnon: domain.NoAccess,
		},
		{
			name: "unusable keyless row", keyless: "maybe", anon: "read-only",
			wantKeyless: false, wantAnon: domain.ReadOnlyAccess, wantErr: "--allow-keyless",
		},
		{
			name: "unusable anon row", keyless: "true", anon: "everyone",
			wantKeyless: true, wantAnon: domain.NoAccess, wantErr: "--anon-access",
		},
		{
			name: "startup over unusable rows", keyless: "maybe", anon: "everyone", access: startup(true, domain.ReadOnlyAccess),
			wantKeyless: true, wantAnon: domain.ReadOnlyAccess, wantWarnings: 2,
			wantLog: []string{"overrides an unusable database value"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.migrated {
				setRows(t, tc.keyless, tc.anon)
			}
			var buf bytes.Buffer
			be := backend.New(t.Context(), st, backend.BackendConfig{Access: tc.access, Ports: testports.New(t.TempDir())}, log.New(&buf))
			if got := be.AllowKeyless(t.Context()); got != tc.wantKeyless {
				t.Errorf("allow keyless = %t, want %t", got, tc.wantKeyless)
			}
			if got := be.AnonAccess(t.Context()); got != tc.wantAnon {
				t.Errorf("anon access = %s, want %s", got, tc.wantAnon)
			}

			err := be.ReportAccessSettings(t.Context())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("err = %v, want one naming %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("log lacks %q", want)
				}
			}
			if n := strings.Count(buf.String(), "WARN"); n != tc.wantWarnings {
				t.Errorf("%d warnings, want %d", n, tc.wantWarnings)
			}
			if t.Failed() {
				t.Logf("log:\n%s", buf.String())
			}
		})
	}
}
