package localseed

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"charm.land/log/v2"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/seedfile"
)

var (
	flowKey   = "cbk_" + strings.Repeat("Flow-key_0", 4) + "abc"
	workerKey = "cbk_" + strings.Repeat("Work-key_1", 5)
)

func goodSeed() map[string]any {
	return map[string]any{
		"schema": Schema, "service": "combine", "generated_at": "2026-12-14T00:00:00Z", "future": map[string]any{"x": 1},
		"oidc":  map[string]any{"issuer": "http://127.0.0.1:16180", "jwks_url": "http://pylon:18000/jwks", "audience": "workfort-local", "client_id": "app"},
		"human": map[string]any{"sub": "6f1c-uuid", "username": "localuser", "display_name": "Local User", "role": "super_admin"},
		"identities": []any{
			map[string]any{"username": "flow", "type": "service", "display_name": "Flow", "role": "admin", "keys": []any{flowKey}},
			map[string]any{"username": "helper", "type": "agent", "role": "local-worker", "keys": []any{workerKey}},
		},
		"worker_policy": map[string]any{"principal_prefix": "local-worker-", "role": "local-worker"},
		"peers":         map[string]any{}, "config": map[string]any{},
	}
}

// at returns the object at a path such as "identities.0" for changing it.
func at(doc map[string]any, path ...any) map[string]any {
	var cur any = doc
	for _, p := range path {
		if i, ok := p.(int); ok {
			cur = cur.([]any)[i]
		} else {
			cur = cur.(map[string]any)[p.(string)]
		}
	}
	return cur.(map[string]any)
}

func writeSeed(t *testing.T, doc any) string {
	t.Helper()
	data, ok := doc.([]byte)
	if !ok {
		var err error
		if data, err = json.Marshal(doc); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, data, 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

// eachStore runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on Postgres. Both are empty.
func eachStore(t *testing.T, fn func(t *testing.T, st domain.Store, db *sql.DB)) {
	t.Helper()
	run := func(t *testing.T, driver, dsn string) {
		st, err := infra.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close() //nolint: errcheck
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close() //nolint: errcheck
		clean := func() {
			for _, q := range []string{"DELETE FROM identities", "DELETE FROM policy_revisions", "DELETE FROM settings WHERE key LIKE 'local_oidc%'"} {
				if _, err := db.ExecContext(context.Background(), q); err != nil {
					t.Error(err)
				}
			}
		}
		clean()
		defer clean()
		fn(t, st, db)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, "sqlite", filepath.Join(t.TempDir(), "combine.db")) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		run(t, "pgx", dsn)
	})
}

func wantEmpty(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, from := range []string{"policy_revisions", "identities", "api_keys", "settings WHERE key LIKE 'local_oidc%'"} {
		var n int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+from).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("a failed import left %d rows in %s", n, from)
		}
	}
}

func TestApply(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store, _ *sql.DB) {
		ctx := t.Context()
		var logged bytes.Buffer
		logger := log.New(&logged)
		path := writeSeed(t, goodSeed())
		if err := Apply(ctx, st, seedfile.File(path), logger); err != nil {
			t.Fatal(err)
		}

		for _, want := range []domain.Identity{
			{ID: "6f1c-uuid", Username: "localuser", DisplayName: "Local User", Type: "user"},
			{ID: "flow", Username: "flow", DisplayName: "Flow", Type: "service"},
			{ID: "helper", Username: "helper", DisplayName: "helper", Type: "agent"},
		} {
			got, err := st.GetIdentityByID(ctx, want.ID)
			if err != nil || got.Username != want.Username || got.DisplayName != want.DisplayName || got.Type != want.Type || got.IsAdmin {
				t.Errorf("identity %s = %+v, %v", want.ID, got, err)
			}
		}
		flowCapabilities := []string{"agent-key:manage", "repo:read", "pr:read", "pr:write", "issue:read", "issue:write"}
		for plaintext, want := range map[string][]string{flowKey: flowCapabilities, workerKey: workerCapabilities} {
			key, _, err := st.GetAPIKeyByHash(ctx, domain.HashAPIKey(plaintext))
			if err != nil || !slices.Equal(key.Scopes, want) || key.Principal != (domain.Principal{}) || key.KeyPrefix != "cbk_" || key.ExpiresAt != nil {
				t.Errorf("key = %+v, %v, want scopes %v", key, err, want)
			}
		}
		if got, err := domain.LoadLocalOIDC(ctx, st); err != nil || got != (domain.LocalOIDC{Issuer: "http://127.0.0.1:16180", JWKSURL: "http://pylon:18000/jwks", Audience: "workfort-local"}) {
			t.Errorf("saved sign-in values = %+v, %v", got, err)
		}

		snap, err := policy.Resolve(ctx, st, nil, policy.Bootstrap{})
		if err != nil || snap.Source != policy.SourceDatabase || snap.Revision != 1 {
			t.Fatalf("policy = %+v, %v", snap, err)
		}
		// The admin group starts empty; its members manage forge settings.
		if members, ok := snap.Policy.Groups["admin"]; !ok || len(members) != 0 {
			t.Errorf("admin group = %v, %t", members, ok)
		}
		withAdmin := snap.Policy.Clone()
		withAdmin.Groups["admin"] = []string{"infra"}
		if data, err := withAdmin.Canonical(); err != nil {
			t.Fatal(err)
		} else if withAdmin, err = policy.Parse(data); err != nil {
			t.Fatal(err)
		}
		infra := policy.Caller{Subject: "infra", Username: "infra"}
		if !withAdmin.Allows(infra, policy.CapRepoForgeAdmin, "app", "") || withAdmin.Allows(infra, "repo:write", "app", "") {
			t.Error("an admin should hold repo:forge_admin, and only that, on every repository")
		}

		person := policy.Caller{Subject: "6f1c-uuid", Username: "localuser"}
		signedIn := person
		signedIn.Human = true
		// Creating a repository needs a team, and a new installation has none.
		viaKey := func(c string) bool {
			return !policy.IsGlobalCapability(c) && !policy.IsExplicitCapability(c) && c != policy.CapRepoCreate
		}
		callers := map[string]struct {
			caller  policy.Caller
			allowed func(capability string) bool
		}{
			"signed-in person": {signedIn, func(c string) bool {
				return c != policy.CapActForUser && c != policy.CapBundleUploadForOwner && !strings.HasPrefix(c, "delegate:") && !strings.HasPrefix(c, "revision_transfer:")
			}},
			"person's key":   {person, viaKey},
			"renamed person": {policy.Caller{Subject: "6f1c-uuid", Username: "x"}, viaKey},
			"same username":  {policy.Caller{Subject: "other", Username: "localuser", Human: true}, func(string) bool { return false }},
			"flow":           {policy.Caller{Subject: "flow", Username: "flow"}, func(c string) bool { return slices.Contains(flowCapabilities, c) }},
			"worker":         {policy.Caller{Subject: "local-worker-wi-1", Username: "local-worker-wi-1"}, func(c string) bool { return slices.Contains(workerCapabilities, c) }},
			"seeded worker":  {policy.Caller{Subject: "helper", Username: "helper"}, func(c string) bool { return slices.Contains(workerCapabilities, c) }},
			"stranger":       {policy.Caller{Subject: "x", Username: "x", Human: true}, func(string) bool { return false }},
		}
		for name, c := range callers {
			for capability := range policy.KnownCapabilities {
				if got, want := snap.Policy.Allows(c.caller, capability, "app", ""), c.allowed(capability); got != want {
					t.Errorf("%s: %s = %t, want %t", name, capability, got, want)
				}
			}
		}

		// Later starts ignore the file, valid or not, present or not.
		if strings.Contains(logged.String(), ignoredMsg) {
			t.Errorf("first start logged %s", logged.String())
		}
		logged.Reset()
		if err := Apply(ctx, st, seedfile.File(writeSeed(t, []byte("garbage"))), logger); err != nil || !strings.Contains(logged.String(), ignoredMsg) {
			t.Errorf("second start: %v, log %q", err, logged.String())
		}
		logged.Reset()
		if err := Apply(ctx, st, seedfile.File(filepath.Join(t.TempDir(), "gone")), logger); err != nil || logged.Len() != 0 {
			t.Errorf("start without the file: %v, log %q", err, logged.String())
		}
		if n, err := st.GetLatestPolicyRevisionNumber(ctx); err != nil || n != 1 {
			t.Errorf("policy revision = %d, %v", n, err)
		}
	})
}

func TestApply_Refusals(t *testing.T) {
	del := func(key string, path ...any) func(map[string]any) {
		return func(d map[string]any) { delete(at(d, path...), key) }
	}
	set := func(key string, value any, path ...any) func(map[string]any) {
		return func(d map[string]any) { at(d, path...)[key] = value }
	}
	changes := map[string]func(map[string]any){
		"no schema": del("schema"), "v2": set("schema", "workfort.local-seed/v2"),
		"no service": del("service"), "other service": set("service", "hive"),
		"no oidc": del("oidc"), "no issuer": del("issuer", "oidc"), "no key URL": del("jwks_url", "oidc"), "no audience": del("audience", "oidc"),
		"bad issuer": set("issuer", "pylon", "oidc"), "bad key URL": set("jwks_url", "file:///x", "oidc"),
		"no human": del("human"), "no sub": del("sub", "human"), "wildcard sub": set("sub", "a*", "human"), "team sub": set("sub", "team:x", "human"),
		"no human name": del("username", "human"), "bad human name": set("username", "local user", "human"),
		"no human role": del("role", "human"), "admin human": set("role", "admin", "human"), "unknown human role": set("role", "owner", "human"),
		"no identities": del("identities"), "no name": del("username", "identities", 0), "bad name": set("username", "flow*", "identities", 0),
		"no type": del("type", "identities", 0), "user type": set("type", "user", "identities", 0),
		"no role": del("role", "identities", 0), "super admin service": set("role", "super_admin", "identities", 0), "unknown role": set("role", "root", "identities", 0),
		"duplicate name": set("username", "flow", "identities", 1), "person's name": set("username", "localuser", "identities", 1),
		"person's sub":  func(d map[string]any) { at(d, "human")["sub"] = "flow" },
		"duplicate key": set("keys", []any{flowKey}, "identities", 1), "key twice": set("keys", []any{flowKey, flowKey}, "identities", 0),
		"short key": set("keys", []any{flowKey[:46]}, "identities", 0), "other service's key": set("keys", []any{"sfk_" + flowKey[4:]}, "identities", 0),
		"bad key character": set("keys", []any{flowKey + "!"}, "identities", 0), "key with newline": set("keys", []any{flowKey + "\n"}, "identities", 0),
		"number as key":    set("keys", []any{7351942}, "identities", 0),
		"no worker policy": del("worker_policy"), "no prefix": del("principal_prefix", "worker_policy"), "wildcard prefix": set("principal_prefix", "w-*", "worker_policy"),
		"no worker role": del("role", "worker_policy"), "admin workers": set("role", "admin", "worker_policy"),
		"prefix covers flow": set("principal_prefix", "fl", "worker_policy"),
	}
	docs := map[string]any{
		"empty": []byte{}, "truncated": []byte(`{"identities":[{"keys":["` + flowKey), "bare key": []byte(flowKey), "trailing data": []byte(`{} ` + flowKey),
		"too large": append([]byte(`{"pad":"`+strings.Repeat("x", 1<<20)), `"}`...),
	}
	for name, change := range changes {
		doc := goodSeed()
		change(doc)
		docs[name] = doc
	}

	eachStore(t, func(t *testing.T, st domain.Store, db *sql.DB) {
		refuse := func(name, path string) {
			t.Helper()
			var logged bytes.Buffer
			err := Apply(t.Context(), st, seedfile.File(path), log.New(&logged))
			if err == nil {
				t.Errorf("%s: accepted", name)
				return
			}
			said := err.Error() + logged.String()
			for _, secret := range []string{flowKey[4:20], workerKey[4:20], "7351942", "local user", "owner", "flow*"} {
				if strings.Contains(said, secret) {
					t.Errorf("%s: output quotes the file: %s", name, said)
				}
			}
		}
		for name, doc := range docs {
			refuse(name, writeSeed(t, doc))
		}
		refuse("missing", filepath.Join(t.TempDir(), "seed.json"))
		refuse("directory", t.TempDir())
		for _, mode := range []os.FileMode{0o440, 0o404, 0o644} {
			path := writeSeed(t, goodSeed())
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			refuse("mode "+mode.String(), path)
		}
		fifo := filepath.Join(t.TempDir(), "seed.json")
		if err := syscall.Mkfifo(fifo, 0o400); err != nil {
			t.Fatal(err)
		}
		refuse("named pipe", fifo)
		wantEmpty(t, db)
	})
}

// failingStore fails the last write of an import.
type failingStore struct{ domain.Store }

type failingTx struct{ domain.Store }

func (s failingStore) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	return s.Store.Transaction(ctx, func(tx domain.Store) error { return fn(failingTx{tx}) })
}

func (failingTx) SetSetting(context.Context, string, string) error { return errors.New("disk full") }

func TestApply_FailureSavesNothing(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store, db *sql.DB) {
		path := writeSeed(t, goodSeed())
		if err := Apply(t.Context(), failingStore{st}, seedfile.File(path), log.New(&bytes.Buffer{})); err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("err = %v", err)
		}
		wantEmpty(t, db)

		// Names already taken by other identities are not taken over.
		for _, other := range [][2]string{{"other-id", "flow"}, {"flow", "other-name"}, {"other-id", "localuser"}} {
			if _, err := st.UpsertIdentity(t.Context(), other[0], other[1], "", "agent"); err != nil {
				t.Fatal(err)
			}
			if err := Apply(t.Context(), st, seedfile.File(path), log.New(&bytes.Buffer{})); err == nil {
				t.Fatalf("took over %v", other)
			}
			if _, err := db.ExecContext(t.Context(), "DELETE FROM identities"); err != nil {
				t.Fatal(err)
			}
			wantEmpty(t, db)
		}

		// The same file works once the cause is gone.
		if err := Apply(t.Context(), st, seedfile.File(path), log.New(&bytes.Buffer{})); err != nil {
			t.Fatal(err)
		}
	})
}

func TestApply_Concurrent(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store, _ *sql.DB) {
		path := writeSeed(t, goodSeed())
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		errs := make(chan error)
		for range 4 {
			go func() { errs <- Apply(ctx, st, seedfile.File(path), log.New(&bytes.Buffer{})) }()
		}
		for range 4 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		if n, err := st.GetLatestPolicyRevisionNumber(ctx); err != nil || n != 1 {
			t.Errorf("policy revision = %d, %v", n, err)
		}
	})
}

// The owner stays known once the seed file is gone and the policy has changed.
func TestOwner(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store, db *sql.DB) {
		ctx := t.Context()
		expect := func(step, want string) {
			t.Helper()
			if got, err := Owner(ctx, st); err != nil || got != want {
				t.Errorf("%s: owner = %q, %v; want %q", step, got, err, want)
			}
		}
		save := func(prior int64) {
			t.Helper()
			pol, err := policy.Parse([]byte(`{"groups": {"super_admin": ["someone-else"]}}`))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := policy.Save(ctx, st, pol, prior, "admin", ""); err != nil {
				t.Fatal(err)
			}
		}
		expect("empty database", "")
		if err := Apply(ctx, st, seedfile.File(writeSeed(t, goodSeed())), log.New(io.Discard)); err != nil {
			t.Fatal(err)
		}
		expect("seeded", "6f1c-uuid")
		save(1)
		expect("policy changed", "6f1c-uuid")
		if _, err := db.ExecContext(ctx, "DELETE FROM policy_revisions"); err != nil {
			t.Fatal(err)
		}
		save(0)
		expect("policy without a seed", "")
	})
}
