package ssh

import (
	"database/sql"
	"io"
	"os"
	"slices"
	"testing"

	"charm.land/log/v2"
	"github.com/charmbracelet/ssh"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

// fakeSession is a session that has passed public key authentication.
type fakeSession struct {
	ssh.Session
	ctx *mockSSHContext
	key ssh.PublicKey
}

func (s *fakeSession) Context() ssh.Context         { return s.ctx }
func (s *fakeSession) Permissions() ssh.Permissions { return *s.ctx.permissions }
func (s *fakeSession) PublicKey() ssh.PublicKey     { return s.key }
func (s *fakeSession) Stderr() io.ReadWriter        { return nil }

func TestAuthenticationMiddleware_Names(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testNames(t, t.TempDir()+"/test.db") })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		testNames(t, dsn)
	})
}

func testNames(t *testing.T, dsn string) {
	st, err := infra.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if os.Getenv("COMBINE_TEST_POSTGRES_DSN") == dsn {
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(t.Context(), "DELETE FROM identities"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := domain.WithStoreContext(t.Context(), st)
	ctx = backend.WithContext(ctx, backend.New(ctx, st, backend.BackendConfig{DataDir: t.TempDir(), Ports: testports.New(t.TempDir())}, log.Default()))

	pol, err := policy.Parse([]byte(`{"combine":[
		{"repo":"person","principals":["kazw"],"capabilities":["repo:read"]},
		{"repo":"subject","principals":["sub-kazw"],"capabilities":["repo:read"]},
		{"repo":"agents","principals":["flow"],"capabilities":["repo:read"]},
		{"repo":"workers","principals":["local-worker-*"],"capabilities":["repo:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}

	identity := func(id, username, identityType string) {
		t.Helper()
		if _, err := st.UpsertIdentity(ctx, id, username, username, identityType); err != nil {
			t.Fatal(err)
		}
	}
	signers := map[string]gossh.Signer{}
	for _, owner := range []string{"sub-kazw", "sub-worker", "sub-borrower", "flow"} {
		signers[owner], _ = generateECDSAP384Signer(t)
	}
	identity("sub-kazw", "kazw", "user")
	identity("sub-worker", "local-worker-1", "user")
	identity("sub-borrower", "sub-kazw", "user")
	identity("flow", "flow", "agent")
	for owner, signer := range signers {
		if err := st.AddIdentityPublicKey(ctx, owner, signer.PublicKey(), domain.Principal{}); err != nil {
			t.Fatal(err)
		}
	}
	anyKey, _ := generateECDSAP384Signer(t)

	for _, c := range []struct {
		name, key, cert string
		wantID          string
		want            []string
	}{
		{"person's key", "sub-kazw", "", "sub-kazw", []string{"person", "subject"}},
		{"key of a borrowed subject", "sub-borrower", "", "sub-borrower", nil},
		{"key of a person named like a worker", "sub-worker", "", "sub-worker", nil},
		{"agent's key", "flow", "", "flow", []string{"agents"}},
		{"person's certificate", "", "kazw", "sub-kazw", []string{"person", "subject"}},
		{"certificate with a subject", "", "sub-kazw", "sub-kazw", []string{"person", "subject"}},
		{"agent's certificate", "", "flow", "flow", []string{"agents"}},
		{"new worker's certificate", "", "local-worker-2", "local-worker-2", []string{"workers"}},
		{"known worker's certificate", "", "local-worker-2", "local-worker-2", []string{"workers"}},
		{"worker's certificate, name taken", "", "local-worker-1", "sub-worker", []string{"workers"}},
	} {
		key := anyKey.PublicKey()
		if c.key != "" {
			key = signers[c.key].PublicKey()
		}
		sctx := &mockSSHContext{Context: ctx, values: map[any]any{}, permissions: &ssh.Permissions{Permissions: &gossh.Permissions{
			Extensions: map[string]string{"pubkey-fp": gossh.FingerprintSHA256(key)},
		}}}
		if c.cert != "" {
			sctx.permissions.Extensions["cert-principal"] = c.cert
		}
		var id auth.Identity
		AuthenticationMiddleware(func(s ssh.Session) { id, _ = auth.IdentityFromContext(s.Context()) })(&fakeSession{ctx: sctx, key: key})

		var got []string
		for _, repo := range []string{"person", "subject", "agents", "workers"} {
			if pol.Allows(policy.CallerOf(id), "repo:read", repo, "") {
				got = append(got, repo)
			}
		}
		if id.Subject != c.wantID || !slices.Equal(got, c.want) {
			t.Errorf("%s: %s reads %v, want %s and %v", c.name, id.Subject, got, c.wantID, c.want)
		}
	}
	if ident, err := st.GetIdentityByID(ctx, "sub-kazw"); err != nil || ident.Username != "kazw" {
		t.Errorf("a certificate changed the stored username: %+v, %v", ident, err)
	}
}
