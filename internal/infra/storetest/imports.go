package storetest

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Imports tests how s stores imports in the background.
func Imports(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_123)
	run := uuid.NewString()
	start := func(step string) *domain.RepoImport {
		return &domain.RepoImport{
			ID: uuid.NewString(), PlanID: "plan-1", RunID: run, StepID: step,
			ProvisioningKey: domain.ProvisioningKey{CallerID: "flow", ActorIssuer: "https://id.example.test", ActorSubject: "person-1", TeamID: "tm_1", Operation: "delegate:import-start", Key: uuid.NewString()},
			Caller:          domain.ImportCaller{Username: "flow", Scopes: []string{"a"}, AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "flow"}},
			ImportRef:       "imp_1", Provider: "github", SourceURL: "https://git.example.test/a/b", DefaultBranch: "trunk", Name: "orbit", Description: "An orbit", ProjectID: "prj-1",
			Ceiling: 2, Audience: 1, AudienceDigest: "aud-1", Run: "r", GrantID: "grant-1", UpstreamBaseRef: "main", State: domain.ImportRunning, Phase: domain.ImportFetching, CreatedAt: at, UpdatedAt: at,
		}
	}
	same := func(what string, want *domain.RepoImport) {
		t.Helper()
		got, err := s.LockImport(ctx, want.ID)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		for _, times := range [][2]*time.Time{
			{&got.LeaseUntil, &want.LeaseUntil},
			{&got.CreatedAt, &want.CreatedAt},
			{&got.UpdatedAt, &want.UpdatedAt},
			{&got.FetchedAt, &want.FetchedAt},
			{&got.StagedUntil, &want.StagedUntil},
			{&got.DisposedAt, &want.DisposedAt},
		} {
			if !times[0].Equal(*times[1]) || times[0].IsZero() != times[1].IsZero() {
				t.Errorf("%s: time = %s, want %s", what, times[0], times[1])
			}
			*times[0] = *times[1]
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", what, got, want)
		}
	}
	before, err := s.CountRunningImports(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Of several imports for one step only one is stored.
	var wg sync.WaitGroup
	all, created := make([]*domain.RepoImport, 5), make([]bool, 5)
	for i := range all {
		all[i] = start("s1")
		wg.Go(func() {
			var err error
			if created[i], err = s.CreateImport(ctx, all[i]); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(slices.DeleteFunc(slices.Clone(created), func(ok bool) bool { return !ok })); n != 1 {
		t.Fatalf("%d imports of one step", n)
	}
	first := all[slices.Index(created, true)]
	same("created", first)
	if found, err := s.FindStepImport(ctx, start("s1")); err != nil || found.ID != first.ID {
		t.Errorf("import of the step = %+v, %v", found, err)
	}
	if _, err := s.FindStepImport(ctx, start("s2")); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("import of another step: %v", err)
	}
	if ok, err := s.CreateImport(ctx, start("s2")); err != nil || !ok {
		t.Errorf("another step = %t, %v", ok, err)
	}
	if n, err := s.CountRunningImports(ctx); err != nil || n != before+2 {
		t.Errorf("running = %d, %v", n, err)
	}

	open := func() bool {
		t.Helper()
		ids, err := s.ListOpenImports(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(ids, first.ID)
	}
	first.State, first.Phase, first.ReceivedBytes, first.ErrorCode, first.ErrorMessage = domain.ImportWaiting, "", 1<<40, 3, "why"
	first.Audience, first.AudienceDigest, first.Worker, first.LeaseUntil = 2, "aud-2", "w", at.Add(time.Second)
	first.UpdatedAt, first.FetchedAt, first.StagedUntil = at.Add(2*time.Second), at.Add(3*time.Second), at.Add(4*time.Second)
	if err := s.SaveImport(ctx, first); err != nil {
		t.Fatal(err)
	}
	same("waiting", first)
	if !open() {
		t.Error("a waiting import isn't listed")
	}
	// Published ones need nothing more, but keep their step.
	first.State, first.RepoID, first.Revision = domain.ImportPublished, 1<<33, 1
	if err := s.SaveImport(ctx, first); err != nil {
		t.Fatal(err)
	}
	same("published", first)
	if open() {
		t.Error("a published import is listed")
	}
	if ok, err := s.CreateImport(ctx, start("s1")); err != nil || ok {
		t.Errorf("a second import of the step = %t, %v", ok, err)
	}
	// Failed ones do until their content is gone.
	first.State = domain.ImportFailed
	if err := s.SaveImport(ctx, first); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CreateImport(ctx, start("s1")); err != nil || ok || !open() {
		t.Errorf("before the content is gone = %t, %v", ok, err)
	}
	first.DisposedAt = at.Add(5 * time.Second)
	if err := s.SaveImport(ctx, first); err != nil {
		t.Fatal(err)
	}
	same("disposed", first)
	if ok, err := s.CreateImport(ctx, start("s1")); err != nil || !ok || open() {
		t.Errorf("a replacement = %t, %v", ok, err)
	}
	gone := start("s3")
	if err := s.SaveImport(ctx, gone); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("save one that isn't there: %v", err)
	}
	if _, err := s.LockImport(ctx, gone.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("read one that isn't there: %v", err)
	}
}

// ImportSources tests how s stores the sources of imports with a person's access.
func ImportSources(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	want := &domain.ImportSource{
		Ref: uuid.NewString(), Owner: domain.CredentialOwner{Issuer: "https://id.example.test", Subject: "person-1"}, TeamID: "tm_1",
		Provider: "github", URL: "https://git.example.test/a/b.git",
		Repo: domain.ForgeRepoInfo{
			ID: "gh-500", Ref: domain.ForgeRepoRef{Host: "git.example.test", Owner: "a", Name: "b"},
			Visibility: domain.ForgePrivate, DefaultBranch: "trunk", CanPush: true,
		},
		Account: domain.ForgeAccount{ID: "acct-1", Login: "person-one"}, Credential: uuid.NewString(), CredentialRevision: 1,
		CreatedAt: time.UnixMilli(1_800_000_000_123).UTC(), ExpiresAt: time.UnixMilli(1_800_003_600_123).UTC(),
	}
	if _, err := s.GetImportSource(ctx, want.Ref); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown source: %v", err)
	}
	if err := s.CreateImportSource(ctx, want); err != nil {
		t.Fatal(err)
	}
	same := func() {
		t.Helper()
		if got, err := s.GetImportSource(ctx, want.Ref); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("source = %+v, %v, want %+v", got, err, want)
		}
	}
	same()
	if err := s.UseImportSource(ctx, want.Ref, "op-1", 2); err != nil {
		t.Fatal(err)
	}
	want.OperationID, want.CredentialRevision = "op-1", 2
	same()
	if err := s.UseImportSource(ctx, want.Ref, "op-2", 3); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("used twice: %v", err)
	}
	same()
}
