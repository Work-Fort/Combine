package credentials

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
	"github.com/Work-Fort/Combine/internal/infra/postgres"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// marker is a made-up token that no output may have.
const marker = "made-up-token/MARKER+4711"

const repo = "acme/widgets"

var owner = domain.CredentialOwner{Issuer: "https://issuer.test", Subject: "alice"}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "git-credential-helper" {
		if err := credgit.RunHelper(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if path := os.Getenv("TEST_HOLD_MARK"); path != "" {
		_, err := credfile.Files{MarkFile: path}.OpenMark()
		fmt.Println(errors.Is(err, domain.ErrCredentialMarkHeld))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// forgeUser goes with the token in these tests.
const forgeUser = "x-access-token"

func keyFile(path string) domain.CredentialKeyFile { return credfile.Files{KeyFile: path} }

// world is one server's files: a database, a key and a mark.
type world struct {
	t       *testing.T
	dir     string
	store   domain.Store
	s       *Service
	logs    *bytes.Buffer
	now     time.Time
	marks   *faultyMark
	origins map[string]string
	// beforeWrite runs before each write of the mark.
	beforeWrite func()
}

func (w *world) files() credfile.Files {
	return credfile.Files{KeyFile: w.path("key"), MarkFile: w.path("mark"), DataPath: w.path("data")}
}

// faultyFiles gives out faulty marks.
type faultyFiles struct {
	credfile.Files
	w *world
}

func (f faultyFiles) OpenMark() (domain.CredentialMark, error) {
	m, err := f.Files.OpenMark()
	if err != nil {
		return nil, err
	}
	f.w.marks = &faultyMark{CredentialMark: m, before: f.w.beforeWrite}
	return f.w.marks, nil
}

// faultyMark is a file mark that can stop working.
type faultyMark struct {
	domain.CredentialMark
	writes   int  // counted since the last arm
	failAt   int  // fail the write with this number, from 1
	after    bool // fail after the write reached the file
	down     bool
	readDown bool
	before   func()
}

var errMarkDown = errors.New("made-up mark failure")

func (f *faultyMark) arm(at int, after bool) { f.writes, f.failAt, f.after = 0, at, after }

func (f *faultyMark) Read() (domain.CredentialMarkState, error) {
	if f.down || f.readDown {
		return domain.CredentialMarkState{}, errMarkDown
	}
	return f.CredentialMark.Read()
}

func (f *faultyMark) Write(s domain.CredentialMarkState) error {
	f.writes++
	if f.before != nil {
		f.before()
	}
	if f.down || (f.writes == f.failAt && !f.after) {
		return errMarkDown
	}
	err := f.CredentialMark.Write(s)
	if f.writes == f.failAt {
		return errMarkDown
	}
	return err
}

func (w *world) path(name string) string { return filepath.Join(w.dir, name) }

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), logs: &bytes.Buffer{}, now: time.Now(), origins: map[string]string{"github": "https://github.test"}}
	if err := os.Mkdir(w.path("data"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.openDB()
	t.Cleanup(func() {
		w.crash()
		_ = w.store.Close()
	})
	return w
}

func (w *world) openDB() {
	w.t.Helper()
	s, err := sqlite.Open(w.path("data/db"))
	if err != nil {
		w.t.Fatal(err)
	}
	w.store = s
}

func (w *world) options(local bool) Options {
	providers := map[string]Provider{}
	for name, origin := range w.origins {
		providers[name] = Provider{Origin: origin, User: forgeUser}
	}
	return Options{
		Store: w.store, Files: faultyFiles{w.files(), w}, Local: local,
		Git: credgit.Git{Helper: []string{os.Args[0], "git-credential-helper"}}, Providers: providers,
		Logger: log.New(w.logs), now: func() time.Time { return w.now }, wait: 2 * time.Second,
	}
}

// start starts a server as in local mode.
func (w *world) start() *Service {
	w.t.Helper()
	w.s = Start(w.t.Context(), w.options(true))
	return w.s
}

func (w *world) startOK() *Service {
	w.t.Helper()
	if p := w.start().Problem(); p != "" {
		w.t.Fatalf("problem = %q", p)
	}
	return w.s
}

// crash drops the server without any cleanup. The kernel gives up its lock.
func (w *world) crash() {
	if w.s != nil && w.s.mark != nil {
		_ = w.s.mark.Close()
	}
	w.s = nil
}

// backup copies the database, consistent and closed.
func (w *world) backup(name string) {
	w.t.Helper()
	db, err := sql.Open("sqlite", w.path("data/db"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(w.t.Context(), "VACUUM INTO ?", w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) backupMark(name string) { copyFile(w.t, w.path("mark"), w.path(name)) }

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// restore stops the server and brings an old database back.
func (w *world) restore(name string) {
	w.t.Helper()
	w.crash()
	if err := w.store.Close(); err != nil {
		w.t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(w.path("data/db") + suffix)
	}
	copyFile(w.t, w.path(name), w.path("data/db"))
	w.openDB()
}

func (w *world) grant(actions ...string) *domain.ForgeCredential {
	w.t.Helper()
	c, err := w.s.Create(w.t.Context(), New{
		Owner: owner, Provider: "github", Purpose: domain.CredentialGrant, Token: marker,
		Actions: actions, Repositories: []string{repo}, Operation: "bind",
	}, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *world) reserve(p domain.CredentialPurpose) *domain.ForgeCredential {
	w.t.Helper()
	c, err := w.s.Create(w.t.Context(), New{
		Owner: owner, Provider: "github", Purpose: p, Token: marker,
		Actions: []string{"read"}, Repositories: []string{repo}, Until: w.now.Add(30 * time.Minute),
	}, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *world) get(id string) *domain.ForgeCredential {
	w.t.Helper()
	var c *domain.ForgeCredential
	if err := w.store.Transaction(w.t.Context(), func(tx domain.Store) (err error) {
		c, err = tx.LockForgeCredential(w.t.Context(), id)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func request(c *domain.ForgeCredential, action string) Request {
	return Request{Credential: c.ID, Action: action, Repository: repo, Revision: c.Revision}
}

func tryUse(s *Service, r Request) (ran bool, err error) {
	err = s.Use(context.Background(), r, func(_ context.Context, _ string, token domain.ForgeToken) error {
		ran = token.Reveal() == marker
		return nil
	})
	return ran, err
}

func (w *world) mustUse(r Request) {
	w.t.Helper()
	if ran, err := tryUse(w.s, r); err != nil || !ran {
		w.t.Fatalf("use = %v, %v, want it to run", ran, err)
	}
}

func (w *world) mustRefuse(r Request, want error) {
	w.t.Helper()
	if ran, err := tryUse(w.s, r); ran || !errors.Is(err, want) {
		w.t.Fatalf("use = %v, %v, want %v", ran, err, want)
	}
}

func TestStoreAndUse(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync", "push")
	w.mustUse(request(c, "sync"))
	if string(c.Secret.Ciphertext) == "" || bytes.Contains(c.Secret.Ciphertext, []byte("MARKER")) {
		t.Fatal("the token isn't encrypted")
	}
	r := request(c, "merge")
	w.mustRefuse(r, ErrUnusable)
	r = request(c, "sync")
	r.Repository = "acme/other"
	w.mustRefuse(r, ErrUnusable)
	r = request(c, "sync")
	r.Revision++
	w.mustRefuse(r, ErrUnusable)
	r = request(c, "sync")
	r.Credential = "nope"
	w.mustRefuse(r, ErrUnusable)

	info, err := os.Stat(w.path("key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file = %v, %v, want mode 0600", info, err)
	}
	if err := w.s.End(t.Context(), c.ID, "gone"); err != nil {
		t.Fatal(err)
	}
	if got := w.get(c.ID); got.State != domain.CredentialEnded || got.Secret.Ciphertext != nil || got.EndedReason != "gone" {
		t.Fatalf("ended = %+v", got)
	}
	w.mustRefuse(request(c, "sync"), ErrUnusable)
	if err := w.s.End(t.Context(), c.ID, "again"); err != nil {
		t.Fatalf("repeated End = %v", err)
	}
	if err := w.s.Close(); err != nil {
		t.Fatal(err)
	}
	w.mustRefuse(request(c, "sync"), ErrOff)
}

// Every part of the associated data keeps a token at its record.
func TestSwappedValues(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	keys := w.s.keys
	for name, change := range map[string]func(*domain.ForgeCredential){
		"id":       func(c *domain.ForgeCredential) { c.ID = "other" },
		"issuer":   func(c *domain.ForgeCredential) { c.Owner.Issuer = "x" },
		"subject":  func(c *domain.ForgeCredential) { c.Owner.Subject = "bob" },
		"provider": func(c *domain.ForgeCredential) { c.Provider = "gitlab" },
		"purpose":  func(c *domain.ForgeCredential) { c.Purpose = domain.CredentialImport },
	} {
		other := *c
		change(&other)
		if _, err := keys.open(c.Secret, credentialAAD(&other)); !errors.Is(err, errDecrypt) {
			t.Errorf("%s changed: open = %v, want errDecrypt", name, err)
		}
	}
	d := w.grant("sync")
	d.Secret = c.Secret
	if err := w.store.UpdateForgeCredential(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	w.mustRefuse(request(d, "sync"), ErrUnusable)
	again, err := keys.seal(1, []byte(marker), credentialAAD(c))
	if err != nil || bytes.Equal(again.Nonce, c.Secret.Nonce) {
		t.Fatalf("the nonce repeats: %v", err)
	}
}

func TestKeyMissingWrongLost(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	w.crash()
	if err := os.Rename(w.path("key"), w.path("saved")); err != nil {
		t.Fatal(err)
	}
	w.start()
	if p := w.s.Problem(); !strings.Contains(p, "key file") {
		t.Fatalf("missing key: problem = %q", p)
	}
	w.mustRefuse(request(c, "sync"), ErrOff)
	if _, err := os.Stat(w.path("key")); !os.IsNotExist(err) {
		t.Fatalf("a replacement key was made: %v", err)
	}
	if _, err := w.s.Create(t.Context(), New{
		Owner: owner, Provider: "github", Purpose: domain.CredentialGrant, Token: marker,
		Actions: []string{"sync"}, Repositories: []string{repo}, Operation: "x",
	}, nil); !errors.Is(err, ErrOff) {
		t.Fatalf("create without a key = %v", err)
	}

	// Another key with the same version.
	if err := CreateKeyFile(keyFile(w.path("key")), 1); err != nil {
		t.Fatal(err)
	}
	w.s.Maintain(t.Context())
	if p := w.s.Problem(); !strings.Contains(p, "right key version 1") {
		t.Fatalf("wrong key: problem = %q", p)
	}
	w.mustRefuse(request(c, "sync"), ErrOff)

	// The right one comes back while the server runs.
	copyFile(t, w.path("saved"), w.path("key"))
	w.s.Maintain(t.Context())
	w.mustUse(request(c, "sync"))

	// Lost for good: an administrator ends the records, and a new key works.
	w.crash()
	_ = os.Remove(w.path("key"))
	if err := Recover(t.Context(), w.store, w.files()); err != nil {
		t.Fatal(err)
	}
	if err := CreateKeyFile(keyFile(w.path("key")), 2); err != nil {
		t.Fatal(err)
	}
	if err := CreateKeyFile(keyFile(w.path("key")), 3); err == nil {
		t.Fatal("CreateKeyFile replaced a file")
	}
	w.startOK()
	w.mustRefuse(request(c, "sync"), ErrUnusable)
	w.mustUse(request(w.grant("sync"), "sync"))
}

func TestKeyFileErrorsHideContent(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, text := range []string{"", "secretsecret", "1:secretsecret", "0:" + good, "1:" + good + "\n1:" + good, "1:" + good[:20]} {
		path := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readKeyring(keyFile(path)); err == nil || strings.Contains(err.Error(), "secretsecret") || strings.Contains(err.Error(), good[:20]) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestFilesInDataDir(t *testing.T) {
	w := newWorld(t)
	for _, set := range []func(*credfile.Files){
		func(f *credfile.Files) { f.KeyFile = w.path("data/sub/key") },
		func(f *credfile.Files) { f.MarkFile = w.path("data/mark") },
		func(f *credfile.Files) {
			if err := os.Symlink(w.path("data"), w.path("link")); err != nil {
				t.Fatal(err)
			}
			f.MarkFile = w.path("link/mark")
		},
	} {
		o := w.options(true)
		files := w.files()
		set(&files)
		o.Files = files
		if p := Start(t.Context(), o).Problem(); !strings.Contains(p, "outside the data directory") {
			t.Errorf("problem = %q", p)
		}
	}
	if p := Start(t.Context(), Options{Store: w.store}).Problem(); !strings.Contains(p, "configured") {
		t.Errorf("not configured: problem = %q", p)
	}
}

func TestRotation(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	creds := []*domain.ForgeCredential{w.grant("sync"), w.grant("sync"), w.grant("sync")}
	if err := switchKey(t.Context(), w.store, 2, w.now); err == nil {
		t.Fatal("switched to a key that the server lacks")
	}
	more := w.path("more")
	if err := CreateKeyFile(keyFile(more), 2); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(w.path("key"))
	add, _ := os.ReadFile(more)
	if err := os.WriteFile(w.path("key"), append(old, add...), 0o600); err != nil {
		t.Fatal(err)
	}
	w.s.Maintain(t.Context())
	if c := w.grant("sync"); c.Secret.KeyVersion != 1 {
		t.Fatalf("a new key encrypts before the switch: %d", c.Secret.KeyVersion)
	}
	// Another running server without it.
	lacking := &domain.CredentialReplica{ID: "other", Session: "x", KeyVersions: []int64{1}, Seen: w.now}
	if err := w.store.SaveCredentialReplica(t.Context(), lacking); err != nil {
		t.Fatal(err)
	}
	if err := switchKey(t.Context(), w.store, 2, w.now); err == nil || !strings.Contains(err.Error(), "lacks key version 2") {
		t.Fatalf("switch with a lacking replica = %v", err)
	}
	if err := w.store.DeleteCredentialReplica(t.Context(), "other", "x"); err != nil {
		t.Fatal(err)
	}
	if err := switchKey(t.Context(), w.store, 2, w.now); err != nil {
		t.Fatal(err)
	}
	if c := w.grant("sync"); c.Secret.KeyVersion != 2 {
		t.Fatalf("a write after the switch uses key %d", c.Secret.KeyVersion)
	}

	// One record is done, then the server stops.
	if err := w.s.reencrypt(t.Context(), w.get(creds[0].ID)); err != nil {
		t.Fatal(err)
	}
	status := func() *Status {
		var st *Status
		if err := w.store.Transaction(t.Context(), func(tx domain.Store) (err error) {
			st, err = readStatus(t.Context(), tx, w.now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); st.Tokens[1] == 0 || len(st.Removable) != 0 {
		t.Fatalf("status in the middle = %+v", st)
	}
	w.crash()
	w.startOK()
	if st := status(); st.Tokens[1] != 0 || len(st.Removable) != 1 || st.Removable[0] != 1 {
		t.Fatalf("status at the end = %+v", st)
	}
	if err := os.WriteFile(w.path("key"), add, 0o600); err != nil {
		t.Fatal(err)
	}
	w.crash()
	w.startOK()
	for _, c := range creds {
		w.mustUse(request(c, "sync"))
	}
}

// The case from the review: the revoke is pending in the mark, Combine crashes
// before or after the database change, and backup A comes back.
func TestReviewCase(t *testing.T) {
	for _, tc := range []struct {
		name  string
		at    int
		after bool
	}{
		{"before the database change", 1, true},
		{"after the database change", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.startOK()
			c := w.grant("sync", "push")
			r := request(c, "push")
			var err error
			if r.Work, err = w.s.Enqueue(t.Context(), r, nil); err != nil {
				t.Fatal(err)
			}
			w.backup("A")
			w.marks.arm(tc.at, tc.after)
			if err := w.s.End(t.Context(), c.ID, "revoked"); !errors.Is(err, ErrUnconfirmed) {
				t.Fatalf("End = %v, want ErrUnconfirmed", err)
			}
			w.restore("A")
			w.start()
			w.mustRefuse(r, ErrUnusable)
			if got := w.get(c.ID); got.State != domain.CredentialEnded || got.Secret.Ciphertext != nil {
				t.Fatalf("the revoke wasn't made again: %+v", got)
			}
			q, err := w.store.GetCredentialWork(t.Context(), r.Work)
			if err != nil || q.State != domain.CredentialWorkCancelled {
				t.Fatalf("queued push = %+v, %v", q, err)
			}
			if m, err := w.marks.Read(); err != nil || m.Pending != nil {
				t.Fatalf("mark = %+v, %v", m, err)
			}
			w.mustUse(request(w.grant("sync"), "sync"))
		})
	}
}

// Every change that must not come back, with the database alone, the mark alone
// and both restored from before it.
func TestRestoreBeforeAChange(t *testing.T) {
	changes := map[string]func(w *world) Request{
		"revoke": func(w *world) Request {
			c := w.grant("sync", "push")
			w.save()
			w.ok(w.s.End(w.t.Context(), c.ID, "revoked"))
			return request(c, "sync")
		},
		"only publishing taken away": func(w *world) Request {
			c := w.grant("sync", "push")
			w.save()
			w.ok(w.s.Narrow(w.t.Context(), c.ID, []string{"push"}, nil, "no push"))
			now := w.get(c.ID)
			w.mustUse(request(now, "sync"))
			w.mustRefuse(request(now, "push"), ErrUnusable)
			return request(c, "push")
		},
		"token deleted after the fetch": func(w *world) Request {
			c := w.reserve(domain.CredentialImport)
			c, err := w.s.Claim(w.t.Context(), c.ID, owner, "op", nil)
			w.ok(err)
			w.save()
			r := request(c, "read")
			r.Operation, r.More = "op", true
			w.mustUse(r)
			r.More = false
			w.mustUse(r)
			if w.get(c.ID).Secret.Ciphertext != nil {
				w.t.Fatal("the token is still there after the fetch")
			}
			return r
		},
		"import reference used": func(w *world) Request {
			c := w.reserve(domain.CredentialImport)
			w.save()
			_, err := w.s.Claim(w.t.Context(), c.ID, owner, "op", nil)
			w.ok(err)
			return request(c, "read")
		},
		"pending grant used": func(w *world) Request {
			c := w.reserve(domain.CredentialGrant)
			w.save()
			_, err := w.s.Claim(w.t.Context(), c.ID, owner, "op", nil)
			w.ok(err)
			return request(c, "read")
		},
	}
	for name, change := range changes {
		for _, what := range []string{"database", "mark", "both"} {
			t.Run(name+"/"+what, func(t *testing.T) {
				w := newWorld(t)
				w.startOK()
				r := change(w)
				w.crash()
				if what != "mark" {
					w.restore("A")
				}
				if what != "database" {
					copyFile(t, w.path("mark-A"), w.path("mark"))
				}
				if what != "both" {
					w.start()
					if p := w.s.Problem(); !strings.Contains(p, "recover") {
						t.Fatalf("problem = %q", p)
					}
					w.mustRefuse(r, ErrOff)
					if _, err := w.s.Claim(t.Context(), r.Credential, owner, "second", nil); !errors.Is(err, ErrOff) {
						t.Fatalf("second claim = %v", err)
					}
					w.crash()
				}
				// With both restored nothing can be noticed. The recovery command
				// is a required step for that.
				w.ok(Recover(t.Context(), w.store, w.files()))
				w.startOK()
				w.mustRefuse(r, ErrUnusable)
				if _, err := w.s.Claim(t.Context(), r.Credential, owner, "second", nil); !errors.Is(err, ErrUnusable) {
					t.Fatalf("second claim = %v", err)
				}
			})
		}
	}
}

func (w *world) save() {
	w.t.Helper()
	w.backup("A")
	w.backupMark("mark-A")
}

func (w *world) ok(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// A crash at each boundary of a change. at counts the writes of the mark.
func TestCrashInAChange(t *testing.T) {
	for _, tc := range []struct {
		name  string
		at    int
		after bool
		done  bool // the change survives the crash
	}{
		{"before the mark has it", 1, false, true}, // blocked, and made by the cleanup
		{"mark pending, database not changed", 1, true, true},
		{"database changed, mark pending", 2, false, true},
		{"mark complete, not confirmed", 2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.startOK()
			c := w.grant("sync", "push")
			w.marks.arm(tc.at, tc.after)
			if err := w.s.Narrow(t.Context(), c.ID, []string{"push"}, nil, "no push"); !errors.Is(err, ErrUnconfirmed) {
				t.Fatalf("Narrow = %v, want ErrUnconfirmed", err)
			}
			w.crash()
			w.startOK()
			got := w.get(c.ID)
			w.mustRefuse(request(got, "push"), ErrUnusable)
			w.mustUse(request(got, "sync"))
			w.ok(w.s.Narrow(t.Context(), c.ID, []string{"push"}, nil, "again"))
		})
	}
}

// A claim is pending when the server crashes: the same operation is unknown to
// the new server, so the reference ends and nobody gets a second use.
func TestCrashInAClaim(t *testing.T) {
	for _, after := range []bool{true, false} {
		w := newWorld(t)
		w.startOK()
		c := w.reserve(domain.CredentialGrant)
		if after {
			w.marks.arm(1, true) // pending, database not changed
		} else {
			w.marks.arm(2, false) // database changed
		}
		if _, err := w.s.Claim(t.Context(), c.ID, owner, "op", nil); err == nil {
			t.Fatal("the claim was confirmed")
		}
		w.crash()
		w.startOK()
		if _, err := w.s.Claim(t.Context(), c.ID, owner, "second", nil); !errors.Is(err, ErrUnusable) {
			t.Fatalf("second claim = %v", err)
		}
		_, err := w.s.Claim(t.Context(), c.ID, owner, "op", nil)
		if after && !errors.Is(err, ErrUnusable) {
			t.Fatalf("a claim that can't be rebuilt = %v", err)
		}
		if !after && err != nil {
			t.Fatalf("a claim that the database has = %v", err)
		}
	}
}

func TestClaim(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.reserve(domain.CredentialImport)
	ctx := t.Context()
	w.mustUse(request(c, "read")) // the preview
	if _, err := w.s.Claim(ctx, c.ID, domain.CredentialOwner{Issuer: owner.Issuer, Subject: "bob"}, "op", nil); !errors.Is(err, ErrUnusable) {
		t.Fatalf("claim of somebody else = %v", err)
	}
	// The caller's transaction fails. The same operation can go on.
	calls := 0
	do := func(tx domain.Store, _ *domain.ForgeCredential) error {
		if calls++; calls == 1 {
			return errors.New("made-up failure")
		}
		return tx.SetSetting(ctx, "bound", "yes")
	}
	if _, err := w.s.Claim(ctx, c.ID, owner, "op", do); err == nil {
		t.Fatal("want the caller's error")
	}
	got, err := w.s.Claim(ctx, c.ID, owner, "op", do)
	if err != nil || got.State != domain.CredentialActive || calls != 2 {
		t.Fatalf("repeated claim = %+v, %v after %d calls", got, err, calls)
	}
	if v, err := w.store.GetSetting(ctx, "bound"); err != nil || v != "yes" {
		t.Fatalf("the caller's record = %q, %v", v, err)
	}
	if _, err := w.s.Claim(ctx, c.ID, owner, "op", do); err != nil || calls != 2 {
		t.Fatalf("replay = %v after %d calls", err, calls)
	}
	if _, err := w.s.Claim(ctx, c.ID, owner, "other", do); !errors.Is(err, ErrUnusable) {
		t.Fatalf("second operation = %v", err)
	}
}

func TestExpiry(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	for _, until := range []time.Time{{}, w.now, w.now.Add(2 * time.Hour)} {
		if _, err := w.s.Create(t.Context(), New{
			Owner: owner, Provider: "github", Purpose: domain.CredentialImport, Token: marker,
			Actions: []string{"read"}, Repositories: []string{repo}, Until: until,
		}, nil); err == nil {
			t.Errorf("an import with the end %v was stored", until)
		}
	}
	c := w.reserve(domain.CredentialImport)
	w.now = w.now.Add(31 * time.Minute)
	w.mustRefuse(request(c, "read"), ErrUnusable)
	if _, err := w.s.Claim(t.Context(), c.ID, owner, "op", nil); !errors.Is(err, ErrUnusable) {
		t.Fatalf("claim after the end = %v", err)
	}
	w.s.Maintain(t.Context())
	if got := w.get(c.ID); got.State != domain.CredentialEnded || got.Secret.Ciphertext != nil {
		t.Fatalf("after the cleanup = %+v", got)
	}
}

// The server crashes during a fetch: the next start deletes the token.
func TestCrashInAFetch(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.reserve(domain.CredentialImport)
	c, err := w.s.Claim(t.Context(), c.ID, owner, "op", nil)
	w.ok(err)
	r := request(c, "read")
	r.Operation = "op"
	if _, _, _, _, err := w.s.dispatch(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	w.crash()
	w.startOK()
	if got := w.get(c.ID); got.State != domain.CredentialEnded || got.Secret.Ciphertext != nil {
		t.Fatalf("after the start = %+v", got)
	}
}

func TestMarkMissingDamagedUnreachable(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync", "push")
	r := request(c, "sync")

	w.marks.readDown = true
	w.mustRefuse(r, ErrOff)
	w.marks.readDown = false
	w.s.Maintain(t.Context())
	w.mustUse(r)

	// Unreachable: use stops at once, the revoke isn't confirmed, and the
	// cleanup makes it when the mark is back.
	w.marks.down = true
	if err := w.s.Narrow(t.Context(), c.ID, []string{"push"}, nil, "no push"); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Narrow = %v", err)
	}
	if err := w.s.End(t.Context(), "unknown", ""); err == nil {
		t.Fatal("End of an unknown credential was confirmed without the mark")
	}
	w.marks.down = false
	w.s.Maintain(t.Context())
	got := w.get(c.ID)
	if got.Blocked != "" || len(got.Actions) != 1 {
		t.Fatalf("after the cleanup = %+v", got)
	}
	w.mustUse(request(got, "sync"))

	good, _ := os.ReadFile(w.path("mark"))
	for _, bad := range []string{"", "{}", "x", `{"generation":1,"current":"other"}`, strings.Replace(string(good), `"generation":1`, `"generation":2`, 1)} {
		w.ok(os.WriteFile(w.path("mark"), []byte(bad), 0o600))
		w.mustRefuse(request(got, "sync"), ErrRecoveryNeeded)
		w.crash()
		w.start()
		w.mustRefuse(request(got, "sync"), ErrRecoveryNeeded)
		w.crash()
		w.ok(os.WriteFile(w.path("mark"), good, 0o600))
		w.startOK()
	}
	w.crash()
	w.ok(os.Remove(w.path("mark")))
	if p := w.start().Problem(); !strings.Contains(p, "no freshness mark") {
		t.Fatalf("missing mark: problem = %q", p)
	}
	if _, err := os.Stat(w.path("mark")); !os.IsNotExist(err) {
		t.Fatal("a new mark was made without the command")
	}
	w.crash()
	w.ok(os.WriteFile(w.path("mark"), []byte("damaged"), 0o600))
	w.ok(Recover(t.Context(), w.store, w.files()))
	w.startOK()
	w.mustRefuse(request(got, "sync"), ErrUnusable)
}

// The generation counts in every branch, also when a change is pending.
func TestGenerationWithPendingChange(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	m, err := w.marks.Read()
	w.ok(err)
	for _, p := range []*domain.CredentialChange{{ID: "new", Kind: domain.CredentialChangeEnd, Credential: c.ID}, {ID: m.Current, Kind: domain.CredentialChangeEnd, Credential: c.ID}} {
		bad := domain.CredentialMarkState{Generation: m.Generation + 1, Current: m.Current, Pending: p}
		w.ok(w.marks.Write(bad))
		w.mustRefuse(request(c, "sync"), ErrRecoveryNeeded)
		if got, err := w.marks.Read(); err != nil || got.Pending == nil {
			t.Fatalf("an unclear pending change was cleared: %+v, %v", got, err)
		}
		if w.get(c.ID).State != domain.CredentialActive {
			t.Fatal("the change was made with a wrong generation")
		}
	}
}

// The health report is public, so no problem names a file, also not when the
// mark can't be renamed.
func TestProblemNamesNoFile(t *testing.T) {
	folder := func(w *world) func() {
		return func() {
			_ = os.Remove(w.path("mark"))
			_ = os.MkdirAll(w.path("mark/x"), 0o700)
		}
	}
	check := func(t *testing.T, w *world, want string) {
		t.Helper()
		if p := w.s.Problem(); !strings.Contains(p, want) || strings.Contains(p, w.dir) || strings.Contains(p, "mark.new") {
			t.Errorf("problem = %q, want %q and no path", p, want)
		}
	}
	t.Run("first mark", func(t *testing.T) {
		w := newWorld(t)
		w.beforeWrite = folder(w)
		w.start()
		check(t, w, "the first freshness mark can't be made")
	})
	t.Run("pending change", func(t *testing.T) {
		w := newWorld(t)
		w.startOK()
		c := w.grant("sync")
		w.marks.arm(2, false) // the database has it, the mark is behind
		if err := w.s.End(t.Context(), c.ID, "x"); !errors.Is(err, ErrUnconfirmed) {
			t.Fatalf("End = %v", err)
		}
		w.marks.before = folder(w)
		w.s.Maintain(t.Context())
		check(t, w, "the freshness mark can't be written")
	})
	t.Run("missing folder", func(t *testing.T) {
		w := newWorld(t)
		o := w.options(true)
		files := w.files()
		files.MarkFile = w.path("none/mark")
		o.Files = files
		w.s = Start(t.Context(), o)
		check(t, w, "the freshness mark can't be reached")
	})
}

func TestOneProcessOnly(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	// The mark is replaced several times; its lock isn't.
	for range 3 {
		w.ok(w.s.End(t.Context(), w.grant("sync").ID, "x"))
	}
	cmd := execSelf(t, "TEST_HOLD_MARK="+w.path("mark"))
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatalf("a second process: %q, %v, want it refused", out, err)
	}
	c := w.grant("sync")

	// A second process on an old copy of the database, with the same mark.
	w.backup("copy")
	old, err := sqlite.Open(w.path("copy"))
	w.ok(err)
	defer old.Close()
	o := w.options(true)
	o.Store = old
	o.Files = w.files()
	second := Start(t.Context(), o)
	if p := second.Problem(); !strings.Contains(p, "another process holds") {
		t.Fatalf("second process: problem = %q", p)
	}
	if ran, err := tryUse(second, request(c, "sync")); ran || !errors.Is(err, ErrOff) {
		t.Fatalf("second process used the token: %v, %v", ran, err)
	}
	if err := Recover(t.Context(), old, w.files()); !errors.Is(err, domain.ErrCredentialMarkHeld) {
		t.Fatalf("recovery while Combine runs = %v", err)
	}
	// One that makes a mark of its own: the old database had one already.
	files := w.files()
	files.MarkFile = w.path("mark2")
	o.Files = files
	third := Start(t.Context(), o)
	if ran, err := tryUse(third, request(c, "sync")); ran || !errors.Is(err, ErrOff) || third.Problem() == "" {
		t.Fatalf("process with a new mark: %v, %v", ran, err)
	}
	if _, err := os.Stat(w.path("mark2")); !os.IsNotExist(err) {
		t.Fatal("a second mark was made")
	}
	w.mustUse(request(c, "sync"))
	// A removed lock file would let a second process in.
	w.ok(os.Remove(w.path("mark.lock")))
	w.mustRefuse(request(c, "sync"), ErrOff)
}

func TestMoreReplicas(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	other := &domain.CredentialReplica{ID: "other", Session: "x", KeyVersions: []int64{1}, Seen: w.now}
	w.ok(w.store.SaveCredentialReplica(t.Context(), other))
	w.mustRefuse(request(c, "sync"), ErrOff)
	w.s.Maintain(t.Context())
	if p := w.s.Problem(); !strings.Contains(p, "more than one server") {
		t.Fatalf("problem = %q", p)
	}
	w.now = w.now.Add(2 * replicaTimeout)
	w.s.Maintain(t.Context())
	w.mustUse(request(c, "sync"))

	// A server with a copy of the mark and its lock file.
	w.ok(w.store.SaveCredentialReplica(t.Context(), &domain.CredentialReplica{ID: w.marks.ID(), Session: "copy", Seen: w.now}))
	w.mustRefuse(request(c, "sync"), ErrOff)
	w.s.Maintain(t.Context())
	w.mustRefuse(request(c, "sync"), ErrOff)
}

func TestReadOnlyDatabase(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	w.crash()
	w.ok(w.store.Close())
	ro, err := sqlite.Open(w.path("data/db") + "?_pragma=query_only(1)")
	if err != nil {
		t.Fatal(err)
	}
	w.store = ro
	w.start()
	w.mustRefuse(request(c, "sync"), ErrOff)
	// Also when it becomes read-only while the server runs.
	w.crash()
	w.ok(w.store.Close())
	w.openDB()
	w.startOK()
	w.s.opts.Store = ro
	ro2, err := sqlite.Open(w.path("data/db") + "?_pragma=query_only(1)")
	w.ok(err)
	defer ro2.Close()
	w.s.opts.Store = ro2
	if ran, err := tryUse(w.s, request(c, "sync")); ran || err == nil {
		t.Fatalf("use with a read-only database = %v, %v", ran, err)
	}
	w.s.opts.Store = w.store
}

// A database whose own credentials all ended doesn't get a new mark or key.
func TestEndedCredentialsAreNoFreshStart(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	w.ok(w.s.End(t.Context(), w.grant("sync").ID, "x"))
	w.crash()
	w.ok(os.Remove(w.path("mark")))
	w.ok(os.Remove(w.path("key")))
	w.start()
	for _, f := range []string{"mark", "key"} {
		if _, err := os.Stat(w.path(f)); !os.IsNotExist(err) {
			t.Errorf("a new %s was made", f)
		}
	}
	if w.s.Problem() == "" {
		t.Error("no problem reported")
	}
}

// failingStore fails the transaction with this number.
type failingStore struct {
	domain.Store
	n, failAt int
}

func (f *failingStore) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	if f.n++; f.n == f.failAt {
		return errors.New("made-up crash")
	}
	return f.Store.Transaction(ctx, fn)
}

func TestRecoveryCrashes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		dbAt, writeAt int
		after         bool
	}{
		{"before the mark", 0, 1, false},
		{"mark pending", 0, 1, true},
		{"database failed", 2, 0, false},
		{"database done", 0, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.startOK()
			c := w.grant("sync", "push")
			r := request(c, "push")
			var err error
			r.Work, err = w.s.Enqueue(t.Context(), r, nil)
			w.ok(err)
			w.crash()

			fm, err := w.files().OpenMark()
			w.ok(err)
			mark := &faultyMark{CredentialMark: fm}
			mark.arm(tc.writeAt, tc.after)
			if err := recoverMark(t.Context(), &failingStore{Store: w.store, failAt: tc.dbAt}, mark, w.now, "restore"); err == nil {
				t.Fatal("the recovery didn't fail")
			}
			w.ok(fm.Close())

			w.start()
			if tc.writeAt == 1 && !tc.after {
				if p := w.s.Problem(); p != "" { // nothing had happened yet
					t.Fatalf("problem = %q", p)
				}
			} else {
				w.mustRefuse(r, ErrOff)
			}
			w.crash()
			for range 2 { // it can run again
				w.ok(Recover(t.Context(), w.store, w.files()))
			}
			w.startOK()
			w.mustRefuse(r, ErrUnusable)
			if q, err := w.store.GetCredentialWork(t.Context(), r.Work); err != nil || q.State != domain.CredentialWorkCancelled {
				t.Fatalf("old queued work = %+v, %v", q, err)
			}
		})
	}
}

// A revoke stops a running use and is confirmed only when it ended.
func TestRevokeWaitsForUse(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync", "push")
	started, release, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- w.s.Use(context.Background(), request(c, "push"), func(ctx context.Context, _ string, _ domain.ForgeToken) error {
			close(started)
			<-ctx.Done()
			<-release
			return ctx.Err()
		})
	}()
	<-started
	w.s.opts.wait = 50 * time.Millisecond
	if err := w.s.End(t.Context(), c.ID, "revoked"); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("End during a use = %v, want ErrUnconfirmed", err)
	}
	close(release)
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the use ended with %v", err)
	}
	if err := w.s.End(t.Context(), c.ID, "revoked"); err != nil {
		t.Fatalf("repeated End = %v", err)
	}
}

func TestQueuedWork(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync", "push")
	r := request(c, "push")
	var err error
	r.Work, err = w.s.Enqueue(t.Context(), r, nil)
	w.ok(err)
	other := r
	other.Action = "sync"
	w.mustRefuse(other, ErrUnusable)
	w.mustUse(r)
	w.mustRefuse(r, ErrUnusable) // once
	r.Work, err = w.s.Enqueue(t.Context(), request(c, "push"), nil)
	w.ok(err)
	w.ok(w.s.Narrow(t.Context(), c.ID, []string{"push"}, nil, "no push"))
	r.Revision = w.get(c.ID).Revision
	w.mustRefuse(r, ErrUnusable)
	w.ok(w.s.Narrow(t.Context(), c.ID, []string{"sync"}, nil, "nothing left"))
	if got := w.get(c.ID); got.State != domain.CredentialEnded || got.Secret.Ciphertext != nil {
		t.Fatalf("without actions = %+v", got)
	}
}

func TestSecretNeverPrints(t *testing.T) {
	s := domain.NewForgeToken(forgeUser, marker)
	j, _ := json.Marshal(map[string]any{"t": s})
	var logs bytes.Buffer
	log.New(&logs).Info("x", "t", s)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "t", s)
	all := string(j) + logs.String() + fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s) + fmt.Sprint(&s, []domain.ForgeToken{s}, struct{ T domain.ForgeToken }{s})
	if strings.Contains(all, "MARKER") || strings.Contains(all, fmt.Sprintf("%x", "MARKER")) {
		t.Fatalf("printed: %s", all)
	}
}

// The token is in no log, error, database, or file.
func TestNoLeaks(t *testing.T) {
	w := newWorld(t)
	w.startOK()
	c := w.grant("sync")
	err := w.s.Use(t.Context(), request(c, "sync"), func(_ context.Context, _ string, token domain.ForgeToken) error {
		return fmt.Errorf("GET https://x:%s@host: %s", token.Reveal(), base64.StdEncoding.EncodeToString([]byte(forgeUser+":"+token.Reveal())))
	})
	if err == nil {
		t.Fatal("want an error")
	}
	_, cerr := w.s.Create(t.Context(), New{
		Owner: owner, Provider: "github", Purpose: domain.CredentialGrant, Token: marker,
		Actions: []string{"sync"}, Repositories: []string{repo}, Operation: "x",
	},
		func(domain.Store, *domain.ForgeCredential) error { return errors.New("failed with " + marker) })
	w.leaks(err.Error() + cerr.Error())
}

func (w *world) leaks(more string) {
	w.t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte(forgeUser + ":" + marker))
	check := func(where string, data []byte) {
		for _, bad := range []string{"MARKER", encoded} {
			if bytes.Contains(data, []byte(bad)) {
				w.t.Errorf("the token is in %s", where)
			}
		}
	}
	check("an error or output", []byte(more))
	check("the log", w.logs.Bytes())
	w.ok(filepath.WalkDir(w.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		check(path, data)
		return err
	}))
}

// The same steps on PostgreSQL, whose rows are locked one by one.
func TestLifecycle(t *testing.T) {
	run := func(t *testing.T, store domain.Store) {
		dir := t.TempDir()
		key, markFile := filepath.Join(dir, "key"), filepath.Join(dir, "mark")
		if err := CreateKeyFile(keyFile(key), 1); err != nil {
			t.Fatal(err)
		}
		files := credfile.Files{KeyFile: key, MarkFile: markFile}
		opts := Options{Store: store, Files: files, Providers: map[string]Provider{"github": {Origin: "https://github.test", User: forgeUser}}}
		if p := Start(t.Context(), opts); !strings.Contains(p.Problem(), "no freshness mark") {
			t.Fatalf("without a mark: %q", p.Problem())
		} else if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		if err := Recover(t.Context(), store, files); err != nil {
			t.Fatal(err)
		}
		s := Start(t.Context(), opts)
		if p := s.Problem(); p != "" {
			t.Fatal(p)
		}
		defer s.Close()
		c, err := s.Create(t.Context(), New{
			Owner: owner, Provider: "github", Purpose: domain.CredentialGrant, Token: marker,
			Actions: []string{"sync", "push"}, Repositories: []string{repo}, Until: time.Now().Add(time.Hour),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c, err = s.Claim(t.Context(), c.ID, owner, "op", nil); err != nil {
			t.Fatal(err)
		}
		r := request(c, "push")
		if r.Work, err = s.Enqueue(t.Context(), r, nil); err != nil {
			t.Fatal(err)
		}
		if ran, err := tryUse(s, r); !ran || err != nil {
			t.Fatalf("use = %v, %v", ran, err)
		}
		if err := s.Narrow(t.Context(), c.ID, []string{"push"}, nil, "x"); err != nil {
			t.Fatal(err)
		}
		if ran, err := tryUse(s, r); ran || !errors.Is(err, ErrUnusable) {
			t.Fatalf("use after the revoke = %v, %v", ran, err)
		}
		if st, err := ReadStatus(t.Context(), store); err != nil || st.ActiveKey != 1 || len(st.Replicas) != 1 || st.Tokens[1] != 2 {
			t.Fatalf("status = %+v, %v", st, err)
		}
		if err := SwitchKey(t.Context(), store, 2); err == nil {
			t.Fatal("switched to a missing key")
		}
		s.Maintain(t.Context())
		if err := s.End(t.Context(), c.ID, "x"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		s, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		run(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		s, err := postgres.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		run(t, s)

		// A standby or read-only primary never dispatches.
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		ro, err := postgres.Open(dsn + sep + "default_transaction_read_only=on")
		if err != nil {
			t.Fatal(err)
		}
		defer ro.Close()
		if err := ro.Transaction(t.Context(), func(tx domain.Store) error {
			_, err := tx.LockForgeCredentialState(t.Context())
			return err
		}); err == nil {
			t.Fatal("a read-only database gave the state for a decision")
		}
	})
}
