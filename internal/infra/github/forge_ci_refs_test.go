package github

import (
	"errors"
	"net/http"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestGetRunHeadRef(t *testing.T) {
	for name, tc := range map[string]struct{ fields, want string }{
		"same repository": {`"head_branch":"feat/x","repository":{"id":1},"head_repository":{"id":1}`, "feat/x"},
		"fork":            {`"head_branch":"feat/x","repository":{"id":1},"head_repository":{"id":2}`, ""},
		"deleted fork":    {`"head_branch":"feat/x","repository":{"id":1},"head_repository":null`, ""},
		"no repositories": {`"head_branch":"feat/x"`, ""},
		"no IDs":          {`"head_branch":"feat/x","repository":{},"head_repository":{}`, ""},
		"no branch":       {`"head_branch":null,"repository":{"id":1},"head_repository":{"id":1}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeGitHub(t)
			g.override = func(w http.ResponseWriter, _ *http.Request) bool {
				_, _ = w.Write([]byte(`{"id":900,"status":"completed",` + tc.fields + `}`))
				return true
			}
			run, err := g.forge(t, adminToken).GetRun(t.Context(), appRef, 900)
			if err != nil || run.HeadRef != tc.want {
				t.Errorf("GetRun = %+v, %v, want the ref %q", run, err, tc.want)
			}
		})
	}
}

func TestIsBranch(t *testing.T) {
	g := newFakeGitHub(t)
	g.override = func(w http.ResponseWriter, r *http.Request) bool {
		const prefix = "/repos/acme/app/git/ref/"
		switch r.URL.EscapedPath() {
		case prefix + "heads/feat/x%231", prefix + "heads/both", prefix + "tags/both", prefix + "tags/v1", prefix + "heads/tag-denied":
			_, _ = w.Write([]byte(`{"ref":"refs/` + r.URL.Path[len(prefix):] + `"}`))
		case prefix + "heads/denied", prefix + "tags/tag-denied":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
		return true
	}
	fg := g.forge(t, adminToken)
	for name, want := range map[string]bool{"feat/x#1": true, "both": false, "v1": false, "gone": false, "": false} {
		if got, err := fg.IsBranch(t.Context(), appRef, name); err != nil || got != want {
			t.Errorf("IsBranch(%q) = %t, %v, want %t", name, got, err, want)
		}
	}
	for _, name := range []string{"denied", "tag-denied"} {
		var perm *domain.ForgePermissionError
		if got, err := fg.IsBranch(t.Context(), appRef, name); got || !errors.As(err, &perm) || perm.Permission != "contents:read" {
			t.Errorf("IsBranch(%q) = %t, %v", name, got, err)
		}
	}
}
