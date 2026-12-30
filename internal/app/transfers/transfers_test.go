package transfers_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/revisionfiles"
	"github.com/Work-Fort/Combine/tests/teststore"
)

type fort struct {
	*transfers.Service
	files revisionfiles.Files
	st    domain.Store
	repo  *domain.Repo
}

func (f *fort) dir() string { return f.files.RepoDir("app") }

// rules protects only main and approves only it.
type rules struct{}

func (rules) ApprovedTransferBase(_ context.Context, _ *domain.Repo, branch string) (bool, error) {
	return branch == "main", nil
}

func (rules) ProtectedBranch(_ context.Context, _ *domain.Repo, branch string) (bool, error) {
	return branch == "main", nil
}

// peer asks another service directly.
type peer struct{ source *fort }

func (p peer) Principal(string) (string, error) { return "combine-b", nil }

func (p peer) Offer(ctx context.Context, _, id string) (*domain.RevisionOffer, error) {
	o, _, err := p.source.Offer(ctx, id)
	if err != nil {
		return nil, domain.ErrNotFound
	}
	o.Status = p.source.Status(o)
	return o, nil
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newFort(t *testing.T, id string, sources domain.RevisionSources) *fort {
	t.Helper()
	data := t.TempDir()
	repos := git.NewRepositories(filepath.Join(data, "repos"))
	f := &fort{st: teststore.Open(t), files: revisionfiles.Files{DataPath: data, RepoDir: repos.Path}}
	if err := f.st.CreateRepo(t.Context(), &domain.Repo{Name: "app", Private: true}); err != nil {
		t.Fatal(err)
	}
	var err error
	if f.repo, err = f.st.GetRepoByName(t.Context(), "app"); err != nil {
		t.Fatal(err)
	}
	f.Service = transfers.New(transfers.Config{
		Store: f.st, Files: f.files, Sources: sources, Repos: repos, Branches: rules{}, FortID: id,
		Recipients: map[string]string{"fort_b": "combine-b"}, Limits: domain.DefaultTransferLimits(),
	})
	return f
}

// world is an offer of two commits from one Fort, and the other Fort that has their base.
type world struct {
	*testing.T
	src, dst *fort
	offer    *domain.RevisionOffer
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{T: t, src: newFort(t, "fort_a", nil)}
	w.dst = newFort(t, "fort_b", peer{w.src})
	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	commit := func(text string) string {
		if err := os.WriteFile(filepath.Join(work, "f"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "add", "-A")
		runGit(t, work, "commit", "-q", "-m", text)
		return runGit(t, work, "rev-parse", "HEAD")
	}
	base := commit("base")
	for _, f := range []*fort{w.src, w.dst} {
		if err := os.MkdirAll(filepath.Dir(f.dir()), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "clone", "-q", "--bare", work, f.dir())
	}
	commit("one")
	head := commit("two")
	runGit(t, work, "push", "-q", w.src.dir(), "main:topic")
	var err error
	if w.offer, _, err = w.src.CreateOffer(t.Context(), transfers.Caller{ID: "a", Principal: "a"}, w.src.repo, transfers.OfferRequest{
		Key: "k", TargetFortID: "fort_b", TargetRepoID: transfers.RepoID(w.dst.repo), PeerPrincipal: "combine-b", BaseSHA: base, HeadSHA: head,
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) importAs(key string) (*domain.RevisionImport, bool, error) {
	r, err := w.src.OpenBundle(w.offer)
	if err != nil {
		return nil, false, err
	}
	defer r.Close() //nolint:errcheck
	b, err := w.dst.Receive(w.Context(), r)
	if err != nil {
		return nil, false, err
	}
	defer w.dst.Discard(w.Context(), b)
	return w.dst.Import(w.Context(), transfers.Caller{ID: "i", Principal: "i"}, w.dst.repo, transfers.ImportRequest{
		Key: key, SourceFortID: "fort_a", OfferID: w.offer.OfferID, BaseRef: "refs/heads/main", BundleSHA256: w.offer.BundleSHA256, HeadSHA: w.offer.HeadSHA,
	}, b)
}

func (w *world) quarantined() []string {
	w.Helper()
	ids, err := w.dst.files.QuarantinedIDs(w.dst.repo.ID)
	if err != nil {
		w.Fatal(err)
	}
	return ids
}

func (w *world) promote(id, branch string) (*domain.RevisionImport, error) {
	return w.dst.Promote(w.Context(), transfers.Caller{ID: "p", Principal: "p"}, w.dst.repo, id, branch, w.offer.HeadSHA)
}

func refusedWith(err error, reason domain.TransferReason) bool {
	var refused *domain.TransferError
	return errors.As(err, &refused) && refused.Reason == reason
}

// Many calls at once make one offer, one import and one branch.
func TestTransferConcurrently(t *testing.T) {
	w := newWorld(t)
	before := runGit(t, w.dst.dir(), "for-each-ref")
	const calls = 8
	ids, created := map[string]bool{}, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for n := range calls {
		wg.Go(func() {
			i, isNew, err := w.importAs(fmt.Sprint("key", n%4))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
				return
			}
			ids[i.ID] = true
			if isNew {
				created++
			}
		})
	}
	wg.Wait()
	if len(ids) != 1 || created != 1 || len(w.quarantined()) != 1 {
		t.Fatalf("%d imports, %d created, quarantine %v", len(ids), created, w.quarantined())
	}
	if after := runGit(t, w.dst.dir(), "for-each-ref"); after != before {
		t.Errorf("an import changed the refs: %s", after)
	}
	if left, _ := os.ReadDir(filepath.Join(w.dst.files.DataPath, "transfers", "tmp")); len(left) != 0 {
		t.Errorf("left %v", left)
	}

	id := w.quarantined()[0]
	done, already := 0, 0
	for n := range calls {
		wg.Go(func() {
			_, err := w.promote(id, fmt.Sprint("review/", n))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				done++
			case refusedWith(err, domain.TransferAlreadyPromoted):
				already++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if done != 1 || already != calls-1 {
		t.Errorf("%d promoted, %d refused", done, already)
	}
	if refs := strings.Count(runGit(t, w.dst.dir(), "for-each-ref"), "\n") - strings.Count(before, "\n"); refs != 1 {
		t.Errorf("%d new refs", refs)
	}
}

// cutOff is a store that stops working while an import is saved.
type cutOff struct {
	domain.Store
	at func() error
}

func (c cutOff) Transaction(context.Context, func(domain.Store) error) error { return c.at() }

// What a crash leaves between the quarantine and the receipt goes away, and doesn't stop
// the next call.
func TestImportCutOff(t *testing.T) {
	w := newWorld(t)
	// The process ends right after the quarantine was made.
	r, err := w.src.OpenBundle(w.offer)
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.dst.Receive(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if _, err := w.dst.files.Inspect(t.Context(), "app", b, w.offer.BaseSHA, w.offer.HeadSHA, w.dst.Limits()); err != nil {
		t.Fatal(err)
	}
	if err := w.dst.files.Quarantine(t.Context(), b, w.dst.repo.ID, "rim_left", w.offer.HeadSHA); err != nil {
		t.Fatal(err)
	}
	if err := w.dst.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(w.dst.files.DataPath, "transfers", "tmp")); len(left) != 0 {
		t.Errorf("Recover left %v", left)
	}
	if _, err := w.dst.Get(t.Context(), w.dst.repo, "rim_left"); !refusedWith(err, domain.TransferImportNotFound) {
		t.Errorf("an import without a receipt: %v", err)
	}

	// The database fails: nothing stays in quarantine.
	down := *w.dst
	down.Service = transfers.New(transfers.Config{
		Store: cutOff{w.dst.st, func() error { return errors.New("down") }}, Files: w.dst.files, Sources: peer{w.src},
		Repos: git.NewRepositories(filepath.Join(w.dst.files.DataPath, "repos")), Branches: rules{}, FortID: "fort_b", Limits: domain.DefaultTransferLimits(),
	})
	failing := &world{T: t, src: w.src, dst: &down, offer: w.offer}
	if _, _, err := failing.importAs("k"); err == nil || !strings.Contains(err.Error(), "down") {
		t.Errorf("import without a database: %v", err)
	}
	if left := w.quarantined(); len(left) != 0 {
		t.Errorf("quarantine has %v", left)
	}

	i, created, err := w.importAs("k")
	if err != nil || !created {
		t.Fatalf("import after that: %v, %v", created, err)
	}
	if left := w.quarantined(); len(left) != 1 || left[0] != i.ID {
		t.Errorf("quarantine has %v, want %s", left, i.ID)
	}
}

// A promotion that was cut off after the branch was made counts, and one before doesn't.
func TestPromotionCutOff(t *testing.T) {
	for _, made := range []bool{true, false} {
		w := newWorld(t)
		i, _, err := w.importAs("k")
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		if _, err := w.dst.st.SetRevisionImportPromotion(t.Context(), w.dst.repo.ID, i.ID, domain.Promotion{Branch: "review/a", By: "x", At: at}, false); err != nil {
			t.Fatal(err)
		}
		if made {
			if err := w.dst.files.PromoteImport(t.Context(), w.dst.repo.ID, i.ID, "app", "review/a", i.HeadSHA); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := w.dst.Get(t.Context(), w.dst.repo, i.ID); err != nil || got.Promoted {
			t.Errorf("made %v: promoted %v, %v before the next call", made, got.Promoted, err)
		}
		if _, err = w.promote(i.ID, "review/b"); refusedWith(err, domain.TransferAlreadyPromoted) != made || !made && err != nil {
			t.Errorf("made %v: promoting elsewhere: %v", made, err)
		}
		want := "review/b"
		if made {
			want = "review/a"
		}
		if got, err := w.promote(i.ID, want); err != nil || !got.Promoted || got.Promotion.Branch != want {
			t.Errorf("made %v: %+v, %v", made, got, err)
		}
	}
}

// The bytes of an offer go away with it.
func TestOfferBundlesAreRemoved(t *testing.T) {
	w := newWorld(t)
	orphan := filepath.Join(w.src.files.DataPath, "transfers", "offers", "rof_orphan.bundle")
	if err := os.WriteFile(orphan, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.src.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ids, err := w.src.files.OfferIDs(); err != nil || len(ids) != 1 || ids[0] != w.offer.OfferID {
		t.Errorf("after Recover: %v, %v", ids, err)
	}
	for range 2 {
		o, err := w.src.Revoke(t.Context(), w.offer.OfferID)
		if err != nil || w.src.Status(o) != domain.OfferRevoked {
			t.Errorf("revoke: %+v, %v", o, err)
		}
	}
	if ids, err := w.src.files.OfferIDs(); err != nil || len(ids) != 0 {
		t.Errorf("after the revocation: %v, %v", ids, err)
	}
}
