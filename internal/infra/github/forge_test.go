package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

const (
	adminToken      = "ghp_forge_admin"
	restrictedToken = "ghp_forge_read"
)

// fakeGitHub serves the recorded responses in testdata/forge for acme/app.
// Like GitHub, it hides merge settings and ruleset bypass actors from tokens
// without admin rights, and answers conditional requests with 304.
type fakeGitHub struct {
	*httptest.Server
	requests    atomic.Int64
	notModified atomic.Int64
	// override, when set, answers before the recorded responses.
	override func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(g.serve(t)))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGitHub) serve(t *testing.T) func(w http.ResponseWriter, r *http.Request) {
	recorded := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", "forge", name))
		if err != nil {
			t.Error(err)
		}
		return data
	}
	return func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		if g.override != nil && g.override(w, r) {
			return
		}
		admin := r.Header.Get("Authorization") == "Bearer "+adminToken
		if !admin && r.Header.Get("Authorization") != "Bearer "+restrictedToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/orgs/acme/repos" {
			var req struct {
				Name    string `json:"name"`
				Private bool   `json:"private"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			if req.Name == "app" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Repository creation failed.","errors":[{"resource":"Repository","code":"custom","field":"name","message":"name already exists on this account"}]}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 4711, "name": req.Name, "owner": map[string]string{"login": "acme"}, "private": req.Private,
				"clone_url": "https://github.com/acme/" + req.Name + ".git", "html_url": "https://github.com/acme/" + req.Name,
			})
			return
		}
		var body []byte
		if branch, ok := strings.CutPrefix(r.URL.EscapedPath(), "/repos/acme/app/branches/"); ok {
			// A slash in the name of a branch must be escaped, or GitHub finds no route.
			answers := map[string]string{
				"main/protection":        "protection-main.json",
				"release%2F1/protection": "protection-release.json",
				"docs/protection":        "protection-docs.json",
			}
			switch {
			case !admin:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token","status":"403"}`))
				return
			case answers[branch] != "":
				_, _ = w.Write(recorded(answers[branch]))
				return
			case branch == "unprotected/protection" || branch == "feat%2Funprotected/protection":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Branch not protected","status":"404"}`))
				return
			}
		}
		switch r.URL.Path {
		case "/repos/acme/app":
			body = recorded("repo.json")
			if !admin {
				body = recorded("repo-restricted.json")
			}
		case "/repos/contributor/app":
			body = []byte(`{"id": 1296270, "name": "app", "owner": {"login": "contributor"}, "default_branch": "main", "visibility": "public",
				"fork": true, "parent": {"id": 1296269, "full_name": "acme/app"}, "source": {"id": 1296269, "full_name": "acme/app"}}`)
		case "/repositories/1296269":
			body = recorded("repo.json")
		case "/user":
			body = []byte(`{"login": "octo", "id": 583231, "type": "User"}`)
		case "/repos/acme/app/rulesets":
			if r.URL.Query().Get("includes_parents") != "true" || r.URL.Query().Get("per_page") != "100" {
				t.Errorf("rulesets query = %s", r.URL.RawQuery)
			}
			switch r.URL.Query().Get("page") {
			case "1":
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/app/rulesets?page=2>; rel="next"`, g.URL))
				body = recorded("rulesets-page1.json")
			case "2":
				body = recorded("rulesets-page2.json")
			default:
				body = []byte(`[]`)
			}
		case "/repos/acme/app/rulesets/101", "/repos/acme/app/rulesets/102":
			body = recorded("ruleset-" + filepath.Base(r.URL.Path) + ".json")
			if !admin {
				body = withoutKey(t, body, "bypass_actors")
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found","documentation_url":"https://docs.github.com/rest","status":"404"}`))
			return
		}
		etag := fmt.Sprintf(`"%x"`, len(body)) + r.Header.Get("Authorization")[7:12]
		if r.Header.Get("If-None-Match") == etag {
			g.notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

func withoutKey(t *testing.T, body []byte, key string) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, key)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (g *fakeGitHub) forge(t *testing.T, token string) *Forge {
	t.Helper()
	c, err := New(Config{BaseURL: g.URL, Transport: g.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	return NewForge(c, func(_ context.Context, repo domain.ForgeRepoRef) (string, error) {
		if repo.Owner != "acme" && repo.Owner != "" && repo != forkRef {
			return "", errors.New("no token for " + repo.Owner)
		}
		return token, nil
	})
}

var (
	appRef     = domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	forkRef    = domain.ForgeRepoRef{Host: "github.com", Owner: "contributor", Name: "app"}
	missingRef = domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "missing"}
)

func TestForgeConformance(t *testing.T) {
	g := newFakeGitHub(t)
	forgetest.Run(t, forgetest.Harness{
		Admin:      func(t *testing.T) domain.Forge { return g.forge(t, adminToken) },
		Restricted: func(t *testing.T) domain.Forge { return g.forge(t, restrictedToken) },
		Repo:       appRef,
		Missing:    missingRef,
		Fork:       forkRef,
		Creatable:  domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "new"},
	})
}

func TestForgeRestrictedSettingsUnknown(t *testing.T) {
	g := newFakeGitHub(t)
	got, err := g.forge(t, restrictedToken).GetRepoSettings(t.Context(), appRef)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{domain.ForgeFieldDeleteBranchOnMerge, domain.ForgeFieldMergeMethods}
	if !reflect.DeepEqual(got.Unknown, want) || got.MergeMethods != nil || got.DeleteBranchOnMerge != nil {
		t.Errorf("settings without admin rights = %+v, want %v unknown", got, want)
	}
	if got.Description == nil || *got.Description != "Fixture repository" {
		t.Errorf("description = %v", got.Description)
	}
}

func TestForgeUsesETags(t *testing.T) {
	g := newFakeGitHub(t)
	f := g.forge(t, adminToken)
	first, err := f.ListBranchRules(t.Context(), appRef)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.ListBranchRules(t.Context(), appRef)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("cached rules differ:\n%+v\n%+v", first, second)
	}
	// Two list pages and two rulesets, all answered 304 the second time.
	if n := g.notModified.Load(); n != 4 {
		t.Errorf("304 responses = %d, want 4", n)
	}
}

func TestForgeErrors(t *testing.T) {
	g := newFakeGitHub(t)
	f := g.forge(t, adminToken)

	if _, err := f.GetRepoSettings(t.Context(), domain.ForgeRepoRef{Host: "github.com", Owner: "other", Name: "app"}); err == nil || !strings.Contains(err.Error(), "no token") {
		t.Errorf("token error = %v", err)
	}
	if _, err := g.forge(t, "ghp_wrong").GetRepoSettings(t.Context(), appRef); !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("bad credentials = %v, want ErrForgeAccessDenied", err)
	}

	g.override = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit"}`))
		return true
	}
	var limited *domain.ForgeRateLimitError
	if _, err := f.ListBranchRules(t.Context(), appRef); !errors.As(err, &limited) {
		t.Errorf("rate limit = %v, want ForgeRateLimitError", err)
	}

	for _, fn := range []func() error{
		func() error { return f.ApplySettings(t.Context(), appRef, domain.ForgeRepoSettings{}) },
		func() error { return f.ApplyBranchRules(t.Context(), appRef, nil) },
	} {
		if err := fn(); !errors.Is(err, domain.ErrUnsupported) {
			t.Errorf("write = %v, want ErrUnsupported", err)
		}
	}
}

// Only a 404 that is about the branch says that it has no protection.
func TestBranchProtectionChecksStatus(t *testing.T) {
	for _, tc := range []struct {
		status  int
		message string
		want    error
	}{
		{http.StatusNotFound, "Branch not protected", nil},
		{http.StatusNotFound, "Branch not found", nil},
		{http.StatusNotFound, "Not Found", domain.ErrForgeAccessDenied},
		{http.StatusNotFound, "", domain.ErrForgeAccessDenied},
		{http.StatusForbidden, "Upgrade to GitHub Pro or make this repository public to enable this feature.", domain.ErrForgeAccessDenied},
		{http.StatusUnauthorized, "Bad credentials", domain.ErrForgeAccessDenied},
	} {
		g := newFakeGitHub(t)
		g.override = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": tc.message})
			return true
		}
		got, err := g.forge(t, adminToken).BranchProtectionChecks(t.Context(), appRef, "main")
		if !errors.Is(err, tc.want) || len(got) != 0 {
			t.Errorf("%d %q = %v, %v; want %v", tc.status, tc.message, got, err, tc.want)
		}
	}

	g := newFakeGitHub(t)
	g.override = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return true
	}
	if _, err := g.forge(t, adminToken).BranchProtectionChecks(t.Context(), appRef, "main"); err == nil || errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("another failure = %v", err)
	}
}

func TestMapRulesetUnmodeled(t *testing.T) {
	var rs ghRuleset
	if err := json.Unmarshal([]byte(`{"name":"pushers","conditions":{"ref_name":{"include":["~ALL"]}},
		"bypass_actors":[{"actor_id":null,"actor_type":"OrganizationAdmin","bypass_mode":"always"},{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}],
		"rules":[{"type":"update","parameters":{"update_allows_fetch_and_merge":false}},{"type":"required_signatures"}]}`), &rs); err != nil {
		t.Fatal(err)
	}
	r, err := mapRuleset(&rs)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Unmodeled, []string{"github:update", "github:required_signatures"}) {
		t.Errorf("unmodeled = %v", r.Unmodeled)
	}
	want := []domain.ForgeBypassActor{{Type: domain.ForgeActorOrgAdmin, Mode: "always"}, {Type: domain.ForgeActorRole, ID: "5", Mode: "pull_request"}}
	if !reflect.DeepEqual(*r.BypassActors, want) {
		t.Errorf("bypass actors = %+v", *r.BypassActors)
	}
}
