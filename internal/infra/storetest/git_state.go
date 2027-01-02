package storetest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// GitState checks the domain.GitStateStore of st, which has no repositories in object
// storage yet.
func GitState(t *testing.T, st domain.Store) {
	t.Run("repository", func(t *testing.T) { gitRepoState(t, st) })
	t.Run("refs", func(t *testing.T) { gitRefs(t, st) })
	t.Run("fencing", func(t *testing.T) { gitFencing(t, st) })
	t.Run("race", func(t *testing.T) { gitRefRace(t, st) })
	t.Run("packs", func(t *testing.T) { gitPacks(t, st) })
	t.Run("pushes", func(t *testing.T) { gitPushes(t, st) })
	t.Run("deletions", func(t *testing.T) { objectDeletions(t, st) })
}

func gitOID(c string) string { return strings.Repeat(c, 40) }

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s = %v; want %v", what, got, want)
	}
}

func createGitRepo(t *testing.T, st domain.Store, id int64) {
	t.Helper()
	if err := st.CreateGitRepoState(t.Context(), id, "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
}

// refsOf returns the refs as "name=first digit of the object".
func refsOf(t *testing.T, st domain.Store, id int64) string {
	t.Helper()
	refs, err := st.ListGitRefs(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, r := range refs {
		s = append(s, strings.TrimPrefix(r.Name, "refs/")+"="+r.OID[:1])
	}
	return strings.Join(s, " ")
}

func gitRepoState(t *testing.T, st domain.Store) {
	ctx := t.Context()
	_, err := st.GetGitRepoState(ctx, 801)
	wantErr(t, "state of no repository", err, domain.ErrNotFound)
	wantErr(t, "bad HEAD", st.CreateGitRepoState(ctx, 801, "main"), domain.ErrInvalidGitState)
	createGitRepo(t, st, 801)
	wantErr(t, "second creation", st.CreateGitRepoState(ctx, 801, "refs/heads/main"), domain.ErrAlreadyExists)
	if err := st.SetGitHead(ctx, 801, 1, "refs/heads/trunk"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "HEAD of another generation", st.SetGitHead(ctx, 801, 2, "refs/heads/x"), domain.ErrGitGenerationStale)
	s, err := st.GetGitRepoState(ctx, 801)
	if err != nil || !s.LastModified.IsZero() || s.LFSURL != "" {
		t.Errorf("new state = %+v, %v", s, err)
	}
	at := time.UnixMilli(1700000000123).UTC()
	wantErr(t, "time of another generation", st.SetGitLastModified(ctx, 801, 2, at), domain.ErrGitGenerationStale)
	wantErr(t, "LFS endpoint of another generation", st.SetGitLFSURL(ctx, 801, 2, "x"), domain.ErrGitGenerationStale)
	if err := errors.Join(st.SetGitLastModified(ctx, 801, 1, at), st.SetGitLFSURL(ctx, 801, 1, "https://lfs.example.com")); err != nil {
		t.Fatal(err)
	}
	s, err = st.GetGitRepoState(ctx, 801)
	if err != nil || !s.LastModified.Equal(at) || s.LFSURL != "https://lfs.example.com" || s.Generation != 1 || s.ManifestVersion != 0 || s.HeadTarget != "refs/heads/trunk" || !s.DeletedAt.IsZero() || s.UpdatedAt.IsZero() {
		t.Errorf("state = %+v, %v", s, err)
	}
}

func gitRefs(t *testing.T, st domain.Store) {
	ctx := t.Context()
	createGitRepo(t, st, 802)
	zero, a, b := domain.ZeroOID, gitOID("a"), gitOID("b")
	swap := func(s domain.Store, updates ...domain.GitRefUpdate) error {
		return s.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 802, Generation: 1, Updates: updates})
	}
	must := func(want string, updates ...domain.GitRefUpdate) {
		t.Helper()
		if err := swap(st, updates...); err != nil {
			t.Fatal(err)
		}
		if got := refsOf(t, st, 802); got != want {
			t.Fatalf("refs = %q; want %q", got, want)
		}
	}
	must("heads/B=a heads/a=a tags/v1=b",
		domain.GitRefUpdate{Name: "refs/heads/a", Old: zero, New: a},
		domain.GitRefUpdate{Name: "refs/heads/B", Old: zero, New: a},
		domain.GitRefUpdate{Name: "refs/tags/v1", Old: zero, New: b})
	must("heads/a=b heads/c=a tags/v1=b",
		domain.GitRefUpdate{Name: "refs/heads/a", Old: a, New: b},
		domain.GitRefUpdate{Name: "refs/heads/B", Old: a, New: zero},
		domain.GitRefUpdate{Name: "refs/heads/c", Old: zero, New: a})
	if r, err := st.GetGitRef(ctx, 802, "refs/heads/a"); err != nil || r.OID != b || r.UpdatedAt.IsZero() {
		t.Errorf("ref = %+v, %v", r, err)
	}
	_, err := st.GetGitRef(ctx, 802, "refs/heads/B")
	wantErr(t, "deleted ref", err, domain.ErrReferenceNotExist)

	const before = "heads/a=b heads/c=a tags/v1=b"
	good := domain.GitRefUpdate{Name: "refs/heads/new", Old: zero, New: a}
	for name, c := range map[string]struct {
		update domain.GitRefUpdate
		want   error
	}{
		"stale old":              {domain.GitRefUpdate{Name: "refs/heads/a", Old: a, New: gitOID("c")}, domain.ErrRefConflict},
		"create existing":        {domain.GitRefUpdate{Name: "refs/heads/a", Old: zero, New: a}, domain.ErrRefConflict},
		"update missing":         {domain.GitRefUpdate{Name: "refs/heads/gone", Old: a, New: b}, domain.ErrRefConflict},
		"delete missing":         {domain.GitRefUpdate{Name: "refs/heads/gone", Old: a, New: zero}, domain.ErrRefConflict},
		"delete stale":           {domain.GitRefUpdate{Name: "refs/heads/a", Old: a, New: zero}, domain.ErrRefConflict},
		"below a ref":            {domain.GitRefUpdate{Name: "refs/heads/a/b", Old: zero, New: a}, domain.ErrRefConflict},
		"above a ref":            {domain.GitRefUpdate{Name: "refs/tags", Old: zero, New: a}, domain.ErrRefConflict},
		"below a new ref":        {domain.GitRefUpdate{Name: "refs/heads/new/b", Old: zero, New: a}, domain.ErrRefConflict},
		"nothing to nothing":     {domain.GitRefUpdate{Name: "refs/heads/x", Old: zero, New: zero}, domain.ErrInvalidGitState},
		"the same ref twice":     {good, domain.ErrInvalidGitState},
		"short ID":               {domain.GitRefUpdate{Name: "refs/heads/x", Old: zero, New: "abc"}, domain.ErrInvalidGitState},
		"name outside refs":      {domain.GitRefUpdate{Name: "HEAD", Old: zero, New: a}, domain.ErrInvalidGitState},
		"name with parent parts": {domain.GitRefUpdate{Name: "refs/../x", Old: zero, New: a}, domain.ErrInvalidGitState},
	} {
		wantErr(t, name, swap(st, good, c.update), c.want)
		if got := refsOf(t, st, 802); got != before {
			t.Fatalf("%s: refs = %q; want %q", name, got, before)
		}
	}

	var conflict *domain.GitRefConflictError
	if err := swap(st, domain.GitRefUpdate{Name: "refs/heads/a", Old: a, New: b}); !errors.As(err, &conflict) ||
		*conflict != (domain.GitRefConflictError{Name: "refs/heads/a", Expected: a, Actual: b}) {
		t.Errorf("conflict = %v", err)
	}

	// A failed change leaves nothing behind in a transaction that goes on.
	if err := st.Transaction(ctx, func(tx domain.Store) error {
		wantErr(t, "conflict in a transaction", swap(tx, good, domain.GitRefUpdate{Name: "refs/heads/a", Old: a, New: b}), domain.ErrRefConflict)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := refsOf(t, st, 802); got != before {
		t.Errorf("refs = %q; want %q", got, before)
	}
	// And one that succeeded goes away with its transaction.
	stop := errors.New("stop")
	wantErr(t, "transaction", st.Transaction(ctx, func(tx domain.Store) error {
		if err := swap(tx, good); err != nil {
			t.Error(err)
		}
		return stop
	}), stop)
	if got := refsOf(t, st, 802); got != before {
		t.Errorf("refs = %q; want %q", got, before)
	}

	// A name becomes free in the same change, in both directions.
	must("heads/a/b=a heads/c=a tags/v1=b",
		domain.GitRefUpdate{Name: "refs/heads/a/b", Old: zero, New: a}, domain.GitRefUpdate{Name: "refs/heads/a", Old: b, New: zero})
	must("heads/a=b heads/c=a tags/v1=b",
		domain.GitRefUpdate{Name: "refs/heads/a", Old: zero, New: b}, domain.GitRefUpdate{Name: "refs/heads/a/b", Old: a, New: zero})
	// These only look alike.
	must("heads/a=b heads/a-b=a heads/a0=a heads/c=a tags/v1=b",
		domain.GitRefUpdate{Name: "refs/heads/a-b", Old: zero, New: a}, domain.GitRefUpdate{Name: "refs/heads/a0", Old: zero, New: a})
}

func gitFencing(t *testing.T, st domain.Store) {
	ctx := t.Context()
	create := []domain.GitRefUpdate{{Name: "refs/heads/main", Old: domain.ZeroOID, New: gitOID("a")}}
	wantErr(t, "refs of no repository", st.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 803, Generation: 1, Updates: create}), domain.ErrNotFound)
	createGitRepo(t, st, 803)
	wantErr(t, "refs of another generation", st.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 803, Generation: 2, Updates: create}), domain.ErrGitGenerationStale)
	if err := st.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 803, Generation: 1, Updates: create}); err != nil {
		t.Fatal(err)
	}
	if err := st.PublishGitPack(ctx, gitPack(803, "p1")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.DeleteGitRepoState(ctx, 803); err != nil {
			t.Fatal(err)
		}
	}
	wantErr(t, "deletion of no repository", st.DeleteGitRepoState(ctx, 899), domain.ErrNotFound)
	if got := refsOf(t, st, 803); got != "" {
		t.Errorf("refs after deletion = %q", got)
	}
	wantErr(t, "refs after deletion", st.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 803, Generation: 1, Updates: create}), domain.ErrGitRepoDeleted)
	wantErr(t, "pack after deletion", st.PublishGitPack(ctx, gitPack(803, "p2")), domain.ErrGitRepoDeleted)
	wantErr(t, "HEAD after deletion", st.SetGitHead(ctx, 803, 1, "refs/heads/x"), domain.ErrGitRepoDeleted)
	wantErr(t, "creation after deletion", st.CreateGitRepoState(ctx, 803, "refs/heads/main"), domain.ErrAlreadyExists)
	if s, err := st.GetGitRepoState(ctx, 803); err != nil || s.DeletedAt.IsZero() {
		t.Errorf("state after deletion = %+v, %v", s, err)
	}
	queued, err := st.ListObjectDeletions(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, d := range queued {
		keys = append(keys, d.StorageKey)
		if err := st.FinishObjectDeletion(ctx, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"f/git/803/1/p1.pack", "f/git/803/1/p1.idx"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("queued = %v; want %v", keys, want)
	}
}

// gitRefRace lets many change two refs from the same state. Exactly one may win.
func gitRefRace(t *testing.T, st domain.Store) {
	ctx := t.Context()
	createGitRepo(t, st, 804)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			updates := []domain.GitRefUpdate{
				{Name: "refs/heads/a", Old: domain.ZeroOID, New: gitOID(fmt.Sprint(i + 1))},
				{Name: "refs/heads/b", Old: domain.ZeroOID, New: gitOID(fmt.Sprint(i + 1))},
			}
			if i%2 == 1 {
				updates[0], updates[1] = updates[1], updates[0]
			}
			errs[i] = st.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 804, Generation: 1, Updates: updates})
		})
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		if err == nil && winner < 0 {
			winner = i
		} else {
			wantErr(t, "loser", err, domain.ErrRefConflict)
		}
	}
	if want := fmt.Sprintf("heads/a=%d heads/b=%[1]d", winner+1); refsOf(t, st, 804) != want {
		t.Errorf("refs = %q; want %q", refsOf(t, st, 804), want)
	}
}

func gitPack(repoID int64, id string) *domain.GitPack {
	base := fmt.Sprintf("f/git/%d/1/%s", repoID, id)
	return &domain.GitPack{RepoID: repoID, Generation: 1, ID: id, PackKey: base + ".pack", IdxKey: base + ".idx", Size: 100, ObjectCount: 3}
}

func gitPacks(t *testing.T, st domain.Store) {
	ctx := t.Context()
	createGitRepo(t, st, 805)
	one, two := gitPack(805, "p1"), gitPack(805, "p2")
	for _, p := range []*domain.GitPack{one, two} {
		if err := st.PublishGitPack(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if one.ManifestVersion != 1 || two.ManifestVersion != 2 || one.State != domain.GitPackLive || one.CreatedAt.IsZero() {
		t.Errorf("packs = %+v, %+v", one, two)
	}
	if got, err := st.ListGitPacks(ctx, 805, 1); err != nil || !reflect.DeepEqual(got, []domain.GitPack{*two, *one}) {
		t.Errorf("packs = %+v, %v", got, err)
	}
	if got, err := st.ListGitPacks(ctx, 805, 2); err != nil || len(got) != 0 {
		t.Errorf("packs of another generation = %+v, %v", got, err)
	}
	wantErr(t, "same pack", st.PublishGitPack(ctx, gitPack(805, "p1")), domain.ErrAlreadyExists)
	stale := gitPack(805, "p3")
	stale.Generation = 2
	wantErr(t, "pack of another generation", st.PublishGitPack(ctx, stale), domain.ErrGitGenerationStale)
	for _, key := range []string{"pending/f/x.pack", "f/combine/pending/x.pack"} {
		pending := gitPack(805, "p3")
		pending.PackKey = key
		wantErr(t, "pack at "+key, st.PublishGitPack(ctx, pending), domain.ErrInvalidGitState)
	}
	if err := st.QueueObjectDeletions(ctx, 805, []string{"f/git/805/1/p3.idx"}); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "pack to be deleted", st.PublishGitPack(ctx, gitPack(805, "p3")), domain.ErrObjectDeletionQueued)
	if s, err := st.GetGitRepoState(ctx, 805); err != nil || s.ManifestVersion != 2 {
		t.Errorf("state = %+v, %v", s, err)
	}
	queued, err := st.ListObjectDeletions(ctx, 1)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued = %v, %v", queued, err)
	}
	if err := st.FinishObjectDeletion(ctx, queued[0].ID); err != nil {
		t.Fatal(err)
	}

	// Packs, refs and the receipt are published together or not at all.
	push := &domain.GitPendingPush{ID: "atomic", RepoID: 805, Generation: 1, State: domain.GitPushPublishing}
	if err := st.CreateGitPendingPush(ctx, push); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "push with a stale ref", st.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.PublishGitPack(ctx, gitPack(805, "p3")); err != nil {
			return err
		}
		committed := *push
		committed.State = domain.GitPushCommitted
		if err := tx.UpdateGitPendingPush(ctx, &committed, domain.GitPushPublishing); err != nil {
			return err
		}
		return tx.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: 805, Generation: 1, Updates: []domain.GitRefUpdate{{Name: "refs/heads/main", Old: gitOID("a"), New: gitOID("b")}}})
	}), domain.ErrRefConflict)
	if got, err := st.ListGitPacks(ctx, 805, 1); err != nil || len(got) != 2 {
		t.Errorf("packs after a failed push = %+v, %v", got, err)
	}
	if got, err := st.GetGitPendingPush(ctx, "atomic"); err != nil || got.State != domain.GitPushPublishing {
		t.Errorf("failed push = %+v, %v", got, err)
	}
	if err := st.DeleteGitPendingPush(ctx, "atomic"); err != nil {
		t.Fatal(err)
	}
}

func gitPushes(t *testing.T, st domain.Store) {
	ctx := t.Context()
	p := &domain.GitPendingPush{ID: "push-1", RepoID: 806, Generation: 1, ReservationID: "r1", StagingKeys: []string{"pending/a", "pending/b"}, State: domain.GitPushStaging}
	if err := st.CreateGitPendingPush(ctx, p); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "same push", st.CreateGitPendingPush(ctx, p), domain.ErrAlreadyExists)
	if got, err := st.GetGitPendingPush(ctx, p.ID); err != nil || !reflect.DeepEqual(got, p) {
		t.Errorf("push = %+v, %v; want %+v", got, err, p)
	}
	p.State, p.StagingKeys = domain.GitPushPublishing, append(p.StagingKeys, "f/git/806/1/p.pack")
	if err := st.UpdateGitPendingPush(ctx, p, domain.GitPushStaging); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "push in another state", st.UpdateGitPendingPush(ctx, p, domain.GitPushStaging), domain.ErrGitPushStateChanged)
	later := time.Now().Add(time.Minute)
	if got, err := st.ListGitPendingPushes(ctx, later, 10); err != nil || !reflect.DeepEqual(got, []domain.GitPendingPush{*p}) {
		t.Errorf("pushes = %+v, %v; want %+v", got, err, p)
	}
	if got, err := st.ListGitPendingPushes(ctx, p.CreatedAt, 10); err != nil || len(got) != 0 {
		t.Errorf("earlier pushes = %+v, %v", got, err)
	}
	if err := st.DeleteGitPendingPush(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	_, err := st.GetGitPendingPush(ctx, p.ID)
	wantErr(t, "push that is gone", err, domain.ErrNotFound)
}

func objectDeletions(t *testing.T, st domain.Store) {
	ctx := t.Context()
	for range 2 {
		if err := st.QueueObjectDeletions(ctx, 807, []string{"k1", "k2"}); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := st.ListObjectDeletions(ctx, 10)
	if err != nil || len(queued) != 2 || queued[0].StorageKey != "k1" || queued[0].RepoID != 807 || queued[0].CreatedAt.IsZero() {
		t.Fatalf("queued = %+v, %v", queued, err)
	}
	if err := st.FailObjectDeletion(ctx, queued[0].ID, "offline"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ListObjectDeletions(ctx, 10); err != nil || len(got) != 2 || got[1].StorageKey != "k1" || got[1].Attempts != 1 || got[1].LastError != "offline" {
		t.Errorf("queued = %+v, %v", got, err)
	}
	for _, d := range queued {
		if err := st.FinishObjectDeletion(ctx, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.ListObjectDeletions(ctx, 10); err != nil || len(got) != 0 {
		t.Errorf("queued = %+v, %v", got, err)
	}
}
