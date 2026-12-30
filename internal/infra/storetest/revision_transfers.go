package storetest

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// RevisionTransfers checks the domain.RevisionTransferStore of st, which has no transfers
// yet.
func RevisionTransfers(t *testing.T, st domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1700000000123).UTC()
	revision := func(offer, head string) domain.TransferRevision {
		return domain.TransferRevision{
			OfferID: offer, SourceFortID: "fa", SourceRepoID: "7", TargetFortID: "fb", TargetRepoID: "801", PeerPrincipal: "combine@fb",
			BaseSHA: "base", HeadSHA: head, HeadTree: "tree", Commits: []string{"c1", head}, BundleSHA256: "sum",
			BundleSize: 5 << 32, DecompressedBytes: 6 << 32, ObjectCount: 9,
		}
	}

	o := domain.RevisionOffer{TransferRevision: revision("o1", "h1"), RepoID: 800, IdempotencyKey: "k", CreatedAt: at, ExpiresAt: at.Add(time.Hour)}
	if err := st.AddRevisionOffer(ctx, &o); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRevisionOffer(ctx, &o); err == nil {
		t.Error("added an offer twice")
	}
	for _, revoked := range []time.Time{{}, at.Add(time.Minute), at.Add(time.Hour)} {
		if !revoked.IsZero() {
			if err := st.RevokeRevisionOffer(ctx, "o1", revoked); err != nil {
				t.Fatal(err)
			}
			o.RevokedAt = at.Add(time.Minute) // the first time stays
		}
		if got, err := st.GetRevisionOffer(ctx, "o1"); err != nil || !reflect.DeepEqual(*got, o) {
			t.Errorf("offer = %+v, %v; want %+v", got, err, o)
		}
	}
	if _, err := st.GetRevisionOffer(ctx, "o2"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing offer = %v", err)
	}

	add := func(id, offer, head string, repoID int64, imported time.Time, want bool) *domain.RevisionImport {
		t.Helper()
		i := &domain.RevisionImport{ID: id, RepoID: repoID, TransferRevision: revision(offer, head), ImportedAt: imported}
		if ok, err := st.AddRevisionImport(ctx, i); err != nil || ok != want {
			t.Fatalf("add %s = %v, %v; want %v", id, ok, err, want)
		}
		return i
	}
	a := add("a", "o1", "h1", 801, at, true)
	add("x", "o9", "h1", 801, at, false) // the same revision
	add("x", "o1", "h9", 801, at, false) // the same offer
	b := add("b", "o2", "h2", 801, at, true)
	c := add("c", "o3", "h3", 801, at.Add(time.Second), true)
	add("d", "o1", "h1", 802, at, true)
	same := func(what string, got *domain.RevisionImport, err error, want *domain.RevisionImport) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v; want %+v", what, got, err, want)
		}
	}
	got, err := st.GetRevisionImport(ctx, 801, "a")
	same("import", got, err, a)
	got, err = st.FindRevisionImportByOffer(ctx, 801, "fa", "o2")
	same("import by offer", got, err, b)
	got, err = st.FindRevisionImport(ctx, 801, revision("other", "h3"))
	same("import by revision", got, err, c)
	if _, err := st.GetRevisionImport(ctx, 802, "a"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("import of another repository = %v", err)
	}
	for _, page := range []struct {
		after *domain.RevisionImportPosition
		limit int
		want  []*domain.RevisionImport
	}{
		{nil, 9, []*domain.RevisionImport{c, a, b}},
		{nil, 2, []*domain.RevisionImport{c, a}},
		{&domain.RevisionImportPosition{ImportedAt: at.Add(time.Second), ID: "c"}, 9, []*domain.RevisionImport{a, b}},
		{&domain.RevisionImportPosition{ImportedAt: at, ID: "a"}, 9, []*domain.RevisionImport{b}},
	} {
		if got, err := st.ListRevisionImports(ctx, 801, page.after, page.limit); err != nil || !reflect.DeepEqual(got, page.want) {
			t.Errorf("list after %v = %v, %v", page.after, got, err)
		}
	}

	promote := func(branch string, done, want bool) {
		t.Helper()
		p := domain.Promotion{Branch: branch, By: "bob", At: at.Add(time.Hour)}
		if ok, err := st.SetRevisionImportPromotion(ctx, 801, "a", p, done); err != nil || ok != want {
			t.Fatalf("promote to %s = %v, %v; want %v", branch, ok, err, want)
		}
		if want {
			a.Promotion, a.Promoted = p, done
		}
		got, err := st.GetRevisionImport(ctx, 801, "a")
		same("promoted import", got, err, a)
	}
	promote("review", false, true)
	promote("other", false, true)
	promote("other", true, true)
	promote("again", true, false)

	call := domain.TransferCall{Kind: domain.TransferCallImport, CallerID: "bob", RepoID: 801, Key: "k", Request: "r", ResultID: "a"}
	if ok, err := st.AddTransferCall(ctx, call); err != nil || !ok {
		t.Fatalf("add call = %v, %v", ok, err)
	}
	taken := call
	taken.Request = "r2"
	if ok, err := st.AddTransferCall(ctx, taken); err != nil || ok {
		t.Errorf("add call again = %v, %v", ok, err)
	}
	if got, err := st.GetTransferCall(ctx, call.Kind, "bob", 801, "k"); err != nil || *got != call {
		t.Errorf("call = %+v, %v", got, err)
	}
	if _, err := st.GetTransferCall(ctx, domain.TransferCallOffer, "bob", 801, "k"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("call of another kind = %v", err)
	}

	// Of imports of one revision at the same time, one wins.
	var won atomic.Int32
	var wg sync.WaitGroup
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		wg.Go(func() {
			err := st.Transaction(ctx, func(tx domain.Store) error {
				ok, err := tx.AddRevisionImport(context.WithoutCancel(ctx), &domain.RevisionImport{ID: id, RepoID: 803, TransferRevision: revision(id, "h1"), ImportedAt: at})
				if ok {
					won.Add(1)
				}
				return err
			})
			if err != nil {
				t.Errorf("import at the same time: %v", err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("%d imports of the same revision", won.Load())
	}
}
