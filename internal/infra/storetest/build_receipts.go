package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// BuildReceipts checks the domain.BuildReceiptStore of st, which has no records yet.
func BuildReceipts(t *testing.T, st domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1700000000123).UTC()
	one, two := domain.ImageTarget{FactoryID: "f1", NamespaceID: "n", ImageRepoID: "i"}, domain.ImageTarget{FactoryID: "f2", NamespaceID: "n", ImageRepoID: "i"}
	d := domain.BuildDispatch{
		RepoID: 901, NexusAuthority: "nexus-a", BuildJobID: "job", OutputKey: "image", Attempts: []int32{1, 2}, CommitSHA: "c1",
		WorkflowRef: "build.yml", WorkflowRevision: "r1", BuilderIdentity: "builder", Target: one, CreatedAt: at,
	}
	add := func(d domain.BuildDispatch, want bool) {
		t.Helper()
		if ok, err := st.AddBuildDispatch(ctx, &d); err != nil || ok != want {
			t.Fatalf("add record = %v, %v; want %v", ok, err, want)
		}
	}
	add(d, true)
	taken := d
	taken.NexusAuthority, taken.CommitSHA, taken.Target = "nexus-b", "c2", two
	add(taken, false)
	if got, err := st.GetBuildDispatch(ctx, 901, "job", "image"); err != nil || !reflect.DeepEqual(*got, d) {
		t.Errorf("record = %+v, %v; want %+v", got, err, d)
	}
	other := taken
	other.OutputKey = "other"
	add(other, true)
	elsewhere := d
	elsewhere.RepoID = 902
	add(elsewhere, true)
	if _, err := st.GetBuildDispatch(ctx, 903, "job", "image"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("record of another repository = %v", err)
	}
	if got, err := st.ListImageTargets(ctx, 901); err != nil || !reflect.DeepEqual(got, []domain.ImageTarget{one, two}) {
		t.Errorf("targets = %v, %v", got, err)
	}

	receipt := func(id, output, commit string, attempt int32, to domain.ImageTarget, verified time.Time) *domain.BuildReceipt {
		return &domain.BuildReceipt{
			ID: id, RepoID: 901, CommitSHA: commit, BuildJobID: "job", Attempt: attempt, OutputKey: output, WorkflowRef: "build.yml",
			WorkflowRevision: "r1", BuilderIdentity: "builder", Target: to, Digest: "sha256:1", MediaType: "m", VerifiedAt: verified,
		}
	}
	a, b, c := receipt("a", "image", "c1", 1, one, at), receipt("b", "image", "c1", 2, one, at), receipt("c", "other", "c2", 1, two, at.Add(time.Second))
	for _, r := range []*domain.BuildReceipt{a, b, c} {
		if ok, err := st.AddBuildReceipt(ctx, r); err != nil || !ok {
			t.Fatalf("add %s = %v, %v", r.ID, ok, err)
		}
	}
	again := receipt("d", "image", "c1", 1, one, at)
	again.Digest = "sha256:2"
	if ok, err := st.AddBuildReceipt(ctx, again); err != nil || ok {
		t.Errorf("a second receipt for an output = %v, %v", ok, err)
	}
	if got, err := st.FindBuildReceipt(ctx, 901, "job", 1, "image"); err != nil || !reflect.DeepEqual(got, a) {
		t.Errorf("receipt = %+v, %v; want %+v", got, err, a)
	}
	if got, err := st.GetBuildReceipt(ctx, 901, "c"); err != nil || !reflect.DeepEqual(got, c) {
		t.Errorf("receipt = %+v, %v; want %+v", got, err, c)
	}
	if _, err := st.GetBuildReceipt(ctx, 902, "c"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("receipt of another repository = %v", err)
	}

	both := []domain.ImageTarget{one, two}
	for name, q := range map[string]struct {
		domain.BuildReceiptQuery
		want []string
	}{
		"all":           {domain.BuildReceiptQuery{Targets: both, Limit: 9}, []string{"c", "a", "b"}},
		"limit":         {domain.BuildReceiptQuery{Targets: both, Limit: 2}, []string{"c", "a"}},
		"one commit":    {domain.BuildReceiptQuery{Targets: both, CommitSHA: "c2", Limit: 9}, []string{"c"}},
		"one registry":  {domain.BuildReceiptQuery{Targets: both[:1], Limit: 9}, []string{"a", "b"}},
		"nothing shown": {domain.BuildReceiptQuery{Limit: 9}, nil},
		"next page":     {domain.BuildReceiptQuery{Targets: both, After: &domain.BuildReceiptPosition{VerifiedAt: at, ID: "a"}, Limit: 9}, []string{"b"}},
	} {
		q.RepoID = 901
		found, err := st.ListBuildReceipts(ctx, q.BuildReceiptQuery)
		var got []string
		for _, r := range found {
			got = append(got, r.ID)
		}
		if err != nil || !reflect.DeepEqual(got, q.want) {
			t.Errorf("%s = %v, %v; want %v", name, got, err, q.want)
		}
	}

	call := domain.BuildReceiptCall{CallerID: "me", RepoID: 901, Key: "k", BuildJobID: "job", Attempt: 1, OutputKey: "image", Created: true, ReceiptID: "a"}
	if ok, err := st.AddBuildReceiptCall(ctx, call); err != nil || !ok {
		t.Fatalf("add call = %v, %v", ok, err)
	}
	later := call
	later.ReceiptID, later.Created = "b", false
	if ok, err := st.AddBuildReceiptCall(ctx, later); err != nil || ok {
		t.Errorf("the same key again = %v, %v", ok, err)
	}
	if got, err := st.GetBuildReceiptCall(ctx, "me", 901, "k"); err != nil || *got != call {
		t.Errorf("call = %+v, %v; want %+v", got, err, call)
	}
	if _, err := st.GetBuildReceiptCall(ctx, "you", 901, "k"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("call of another caller = %v", err)
	}
}
