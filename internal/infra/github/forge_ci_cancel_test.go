package github

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestCancelRun(t *testing.T) {
	var perm *domain.ForgePermissionError
	var status *StatusError
	is := func(target error) func(error) bool {
		return func(err error) bool { return errors.Is(err, target) }
	}
	for _, tc := range []struct {
		name     string
		force    bool
		status   int
		message  string
		match    func(error) bool // nil for success
		contains string
	}{
		{"accepted", false, 202, "", nil, ""},
		{"forced", true, 202, "", nil, ""},
		{"unknown", false, 404, "Not Found", is(domain.ErrForgeNotFound), "workflow run 900"},
		{"finished", false, 409, "Cannot cancel a workflow run that is completed.", is(domain.ErrForgeCIRunFinished), "run already finished"},
		{"finished, forced", true, 409, "Cannot cancel a workflow run that is completed.", is(domain.ErrForgeCIRunFinished), "run already finished"},
		{"not queued yet", false, 409, "Cannot cancel a workflow re-run that has not yet queued.", is(domain.ErrForgeCICancelRejected), "not yet queued"},
		{"no permission", false, 403, "Resource not accessible by personal access token", func(err error) bool {
			return errors.As(err, &perm) && perm.Permission == "actions:write"
		}, "actions:write"},
		{"forge down", false, 503, "down", func(err error) bool { return errors.As(err, &status) && status.Status == 503 }, "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			g := newFakeGitHub(t)
			g.override = func(w http.ResponseWriter, r *http.Request) bool {
				requests = append(requests, r.Method+" "+r.URL.Path)
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": tc.message})
				return true
			}
			err := g.forge(t, adminToken).CancelRun(t.Context(), appRef, 900, tc.force)
			if tc.match == nil {
				if err != nil {
					t.Error(err)
				}
			} else if err == nil || !tc.match(err) || !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("err = %v", err)
			}
			want := "POST /repos/acme/app/actions/runs/900/cancel"
			if tc.force {
				want = "POST /repos/acme/app/actions/runs/900/force-cancel"
			}
			if !slices.Equal(requests, []string{want}) {
				t.Errorf("requests = %v, want one %s", requests, want)
			}
		})
	}
}
