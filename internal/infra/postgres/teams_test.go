package postgres

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestTeamDirectory(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, q := range []string{
		"DELETE FROM identities WHERE id = 'sub-team-test'",
		"UPDATE team_directory SET etag = '', teams = '[]', checked_at = 0, last_attempt_at = 0, last_error = ''",
		"UPDATE settings SET value = '30s' WHERE key = 'hive_sync_interval'",
		"UPDATE settings SET value = '24h' WHERE key = 'hive_team_stale_after'",
	} {
		if _, err := st.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	testTeamDirectory(t, st, func() error {
		_, err := st.db.ExecContext(t.Context(), "UPDATE team_directory SET teams = '[{' WHERE id = 1")
		return err
	})
	testCredentialPrincipals(t, st)
}

func testTeamDirectory(t *testing.T, st domain.Store, corrupt func() error) {
	t.Helper()
	ctx := t.Context()
	t0 := time.Unix(1700000000, 0).UTC()
	expect := func(want domain.TeamDirectory) {
		t.Helper()
		got, err := st.GetTeamDirectory(ctx)
		if err != nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("directory = %+v, %v\nwant %+v", got, err, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	expect(domain.TeamDirectory{Teams: []domain.Team{}})
	if err := st.ConfirmTeamDirectory(ctx, "", t0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("confirmed a directory that was never synced: %v", err)
	}
	must(st.RecordTeamSyncFailure(ctx, "down", t0))
	expect(domain.TeamDirectory{Teams: []domain.Team{}, LastAttemptAt: t0, LastError: "down"})

	teams := []domain.Team{{ID: "tm_1", Slug: "eng", DisplayName: "Eng ✓", Members: []domain.TeamMember{
		{Principal: domain.Principal{Kind: "agent", ID: "bot"}, Username: "bot"},
		{Principal: domain.Principal{Kind: "user", ID: "sub"}, Username: "alice"},
	}, Projects: []domain.TeamProject{{ID: "prj_1", Name: "Pong ✓"}}}, {ID: "tm_2", Slug: "ops", Projects: []domain.TeamProject{}}, {ID: "tm_3", Slug: "old"}}
	must(st.ReplaceTeamDirectory(ctx, "e-2", teams, t0))
	want := domain.TeamDirectory{ETag: "e-2", Teams: teams, CheckedAt: t0, LastAttemptAt: t0}
	expect(want)

	// A failure keeps the copy and its age; a confirmation only renews the age.
	t1 := t0.Add(time.Minute)
	must(st.RecordTeamSyncFailure(ctx, "down", t1))
	want.LastAttemptAt, want.LastError = t1, "down"
	expect(want)
	if err := st.ConfirmTeamDirectory(ctx, "e-1", t1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("confirmed another ETag: %v", err)
	}
	expect(want)
	must(st.ConfirmTeamDirectory(ctx, "e-2", t1))
	want.CheckedAt, want.LastError = t1, ""
	expect(want)

	// A replacement rolls back as a whole.
	fail := errors.New("fail")
	if err := st.Transaction(ctx, func(tx domain.Store) error {
		must(tx.ReplaceTeamDirectory(ctx, "e-1", nil, t1))
		return fail
	}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	expect(want)

	must(corrupt())
	if _, err := st.GetTeamDirectory(ctx); !errors.Is(err, domain.ErrInvalidTeamDirectory) {
		t.Fatalf("corrupt copy: %v", err)
	}
	must(st.ReplaceTeamDirectory(ctx, "e-1", nil, t1))
	expect(domain.TeamDirectory{ETag: "e-1", Teams: []domain.Team{}, CheckedAt: t1, LastAttemptAt: t1})

	s, err := domain.LoadTeamSyncSettings(ctx, st)
	if err != nil || s.Interval != 30*time.Second || s.StaleAfter != 24*time.Hour {
		t.Fatalf("default settings = %+v, %v", s, err)
	}
	must(st.SetSetting(ctx, domain.SettingHiveSyncInterval, "1ms"))
	must(st.SetSetting(ctx, domain.SettingHiveTeamStaleAfter, "9999h"))
	if s, err := domain.LoadTeamSyncSettings(ctx, st); err != nil || s.Validate() != nil ||
		s.Interval != domain.MinHiveSyncInterval || s.StaleAfter != domain.MaxHiveTeamStaleAfter {
		t.Fatalf("settings out of bounds = %+v, %v", s, err)
	}
	must(st.SetSetting(ctx, domain.SettingHiveTeamStaleAfter, "forever"))
	if s, err := domain.LoadTeamSyncSettings(ctx, st); err != nil || s.StaleAfter != domain.DefaultHiveTeamStaleAfter {
		t.Fatalf("malformed setting = %+v, %v", s, err)
	}
}

// Credentials keep the principal that created them, whoever else shares the
// identity record.
func testCredentialPrincipals(t *testing.T, st domain.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.UpsertIdentity(ctx, "sub-team-test", "team-test", "x", "user"); err != nil {
		t.Fatal(err)
	}
	for i, p := range []domain.Principal{{}, {Kind: "user", ID: "sub-team-test"}, {Kind: "agent", ID: "team-test"}} {
		hash := "team-test-" + string(rune('a'+i))
		if _, err := st.CreateAPIKey(ctx, &domain.APIKey{IdentityID: "sub-team-test", Name: "k", KeyPrefix: "p", KeyHash: hash, Principal: p}); err != nil {
			t.Fatal(err)
		}
		if k, _, err := st.GetAPIKeyByHash(ctx, hash); err != nil || k.Principal != p {
			t.Errorf("api key = %+v, %v, want principal %+v", k, err, p)
		}
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		pk, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AddIdentityPublicKey(ctx, "sub-team-test", sshkey.From(pk), p); err != nil {
			t.Fatal(err)
		}
		if ident, err := st.GetIdentityByPublicKey(ctx, sshkey.From(pk)); err != nil || ident.ID != "sub-team-test" || ident.KeyPrincipal != p {
			t.Errorf("ssh key identity = %+v, %v, want principal %+v", ident, err, p)
		}
	}
}
