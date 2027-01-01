package runtime

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/app/storageusage"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// storedBuilds answers for one build, by digest.
type storedBuilds string

func (b storedBuilds) Manifest(_ context.Context, _, _, digest string) (*combinev1.WebBundleManifest, error) {
	switch digest {
	case string(b):
		return &combinev1.WebBundleManifest{}, nil
	case "broken":
		return nil, errors.New("database is down")
	}
	return nil, bundles.ErrNotFound
}

// The app state module gets Combine's answer to who may open a build.
func TestBuildAccess(t *testing.T) {
	rule := appaccess.NewAccess(nil, nil, "owner")
	for _, c := range []struct {
		name         string
		rule         *appaccess.Access
		user, digest string
		want, fails  bool
	}{
		{"local owner", rule, "owner", "stored", true, false},
		{"someone else", rule, "other", "stored", false, false},
		{"unknown build", rule, "owner", "none", false, false},
		{"failed lookup", rule, "owner", "broken", false, true},
		{"no access, failed lookup", rule, "other", "broken", false, false},
		{"no rule", nil, "owner", "stored", false, false},
	} {
		got, err := buildAccess{c.rule, storedBuilds("stored")}.MayUse(t.Context(), c.user, "prj_1", "app", c.digest)
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: MayUse = %t, %v; want %t", c.name, got, err, c.want)
		}
	}
}

// People see each other by name, also before the other one has signed in.
func TestUserNames(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, id := range [][3]string{{"sub-ann", "ann", "Ann A."}, {"sub-bob", "bob", ""}} {
		if _, err := st.UpsertIdentity(t.Context(), id[0], id[1], id[2], domain.IdentityTypeUser); err != nil {
			t.Fatal(err)
		}
	}
	teams := []domain.Team{{ID: "t1", Slug: "red", Members: []domain.TeamMember{
		{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "sub-cat"}, Username: "a bot"},
		{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-cat"}, Username: "cat"},
	}}}
	if err := st.ReplaceTeamDirectory(t.Context(), "e", teams, time.Now()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"sub-ann": "Ann A.", "sub-bob": "bob", "sub-cat": "cat", "sub-dan": ""} {
		if got, err := (userNames{st}).name(t.Context(), id); err != nil || got != want {
			t.Errorf("name of %s = %q, %v; want %q", id, got, err, want)
		}
	}
}

// storedBytes answers with what the module would. Only cmd/appstate.go may import the
// module, so its type is a parameter.
type storedBytes[T any] struct {
	answer T
	err    error
}

func (s storedBytes[T]) StoredBytes(context.Context) (T, error) { return s.answer, s.err }

func answering[T any](answer T, err error) storedBytes[T] { return storedBytes[T]{answer, err} }

func appSizes[A ~struct{ ProjectID, ID string }](into *map[A]int64, sizes map[storageusage.App]int64) {
	*into = make(map[A]int64)
	for app, size := range sizes {
		(*into)[A(app)] = size
	}
}

// The report on storage usage counts app state once the module runs.
func TestAppStateUsage(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.DB.DataSource = filepath.Join(cfg.DataPath, "combine.db")
	if err := os.MkdirAll(cfg.AppStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard)
	usage := storageusage.New(t.Context(), st, nil, func(context.Context) (int, error) { return 1, nil }, logger)
	_, m, err := startAppState(t.Context(), cfg, nil, nil, userNames{st}, usage, health.NewRegistry(), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	stored, err := m.StoredBytes(t.Context())
	if err != nil || stored.Problem != "" || stored.Pending == nil {
		t.Fatalf("stored = %+v, %v", stored, err)
	}

	// The service asks the module: with a closed database it can't tell.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	u, err := usage.Report(t.Context(), storageusage.Viewer{ServiceAdmin: true}, nil)
	if err != nil || !u.GetIncomplete() || u.GetFortTotals().LiveBytes != nil {
		t.Errorf("report = %v, %v; want it incomplete", u, err)
	}

	sizes := map[storageusage.App]int64{{ProjectID: "prj_1", ID: "one"}: 5, {ProjectID: "prj_1", ID: "two"}: 7}
	ann := stored.Users["ann"]
	appSizes(&ann.Apps, sizes)
	ann.Total = 9
	stored.Users["ann"] = ann
	*stored.Pending = 3
	got, err := (appStateUsage{answering(stored, nil)}).AppStateUsage(t.Context())
	if err != nil || got.Unavailable || *got.Pending != 3 || len(got.Users) != 1 || got.Users["ann"].Size != 9 || !maps.Equal(got.Users["ann"].Apps, sizes) {
		t.Errorf("usage = %+v, %v", got, err)
	}
	stored.Problem, stored.Pending = "gone", nil
	if got, err := (appStateUsage{answering(stored, nil)}).AppStateUsage(t.Context()); err != nil || !got.Unavailable || got.Pending != nil || len(got.Users) != 1 {
		t.Errorf("usage without a folder = %+v, %v", got, err)
	}
	if got, err := (appStateUsage{answering(stored, errors.New("down"))}).AppStateUsage(t.Context()); err == nil {
		t.Errorf("usage without a database = %+v", got)
	}
}
