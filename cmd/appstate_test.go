package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/bundles"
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
