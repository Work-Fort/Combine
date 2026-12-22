package cmd

import (
	"context"
	"errors"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/arcade"
	"github.com/Work-Fort/Combine/internal/app/bundles"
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
	rule := arcade.NewAccess(nil, nil, "owner")
	for _, c := range []struct {
		name         string
		rule         *arcade.Access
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
