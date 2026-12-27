package github

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestForgeCreateRepo(t *testing.T) {
	g := newFakeGitHub(t)
	var got map[string]any
	var contentType string
	g.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/orgs/acme/repos" {
			return false
		}
		if r.Header.Get("Authorization") != "Bearer "+adminToken {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		contentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"name":"new","owner":{"login":"acme"},"private":true,
			"clone_url":"https://github.com/acme/new.git","html_url":"https://github.com/acme/new","default_branch":"main"}`))
		return true
	}

	f := g.forge(t, adminToken)
	if !f.Capabilities().CreateRepo {
		t.Error("capabilities do not include create_repo")
	}
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "new"}
	created, err := f.CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: ref, Description: "New repo", Private: true})
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q", contentType)
	}
	want := map[string]any{"name": "new", "description": "New repo", "private": true, "auto_init": false}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("request %s = %v, want %v (body %v)", k, got[k], v, got)
		}
	}
	if created.Ref != ref || !created.Private || created.CloneURL != "https://github.com/acme/new.git" || created.HTMLURL != "https://github.com/acme/new" {
		t.Errorf("created = %+v", created)
	}
}

func TestForgeCreateRepoErrors(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
		perm   bool
	}{
		{
			"already exists", http.StatusUnprocessableEntity,
			`{"message":"Repository creation failed.","errors":[{"resource":"Repository","code":"custom","field":"name","message":"name already exists on this account"}]}`,
			domain.ErrForgeRepoExists, false,
		},
		{"conflict", http.StatusConflict, `{"message":"Conflict"}`, domain.ErrForgeRepoExists, false},
		{"forbidden", http.StatusForbidden, `{"message":"Resource not accessible by personal access token"}`, domain.ErrForgeAccessDenied, true},
		{"unauthorized", http.StatusUnauthorized, `{"message":"Bad credentials"}`, domain.ErrForgeAccessDenied, true},
		{"no org", http.StatusNotFound, `{"message":"Not Found"}`, domain.ErrForgeRepoNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGitHub(t)
			g.override = func(w http.ResponseWriter, r *http.Request) bool {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
				return true
			}
			_, err := g.forge(t, adminToken).CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: ref})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			var perm *domain.ForgePermissionError
			if errors.As(err, &perm) != tc.perm {
				t.Errorf("ForgePermissionError = %v, want %v", errors.As(err, &perm), tc.perm)
			}
		})
	}

	t.Run("other 422", func(t *testing.T) {
		g := newFakeGitHub(t)
		g.override = func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":[{"field":"name","code":"invalid"}]}`))
			return true
		}
		_, err := g.forge(t, adminToken).CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: ref})
		if err == nil || errors.Is(err, domain.ErrForgeRepoExists) || !strings.Contains(err.Error(), "name invalid") {
			t.Errorf("err = %v, want a validation error naming the field", err)
		}
	})
}

// A person's token can create a repository of its own account, or one that everybody
// in an organization can see.
func TestForgeCreateRepoFor(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "new"}
	for _, tc := range []struct {
		req        domain.ForgeCreateRepoRequest
		path       string
		private    bool
		visibility any
	}{
		{domain.ForgeCreateRepoRequest{Ref: ref, OwnAccount: true, Visibility: domain.ForgePrivate}, "/user/repos", true, nil},
		{domain.ForgeCreateRepoRequest{Ref: ref, OwnAccount: true, Visibility: domain.ForgePublic}, "/user/repos", false, nil},
		{domain.ForgeCreateRepoRequest{Ref: ref, Visibility: domain.ForgeInternal}, "/orgs/acme/repos", true, "internal"},
	} {
		g := newFakeGitHub(t)
		var path string
		var got map[string]any
		g.override = func(w http.ResponseWriter, r *http.Request) bool {
			path = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":4711,"name":"new","owner":{"login":"acme"}}`))
			return true
		}
		created, err := g.forge(t, adminToken).CreateRepo(t.Context(), tc.req)
		if err != nil || created.ID != "4711" {
			t.Errorf("created = %+v, %v", created, err)
		}
		if path != tc.path || got["private"] != tc.private || got["visibility"] != tc.visibility {
			t.Errorf("POST %s %v, want %s, private %t, visibility %v", path, got, tc.path, tc.private, tc.visibility)
		}
	}
	_, err := newFakeGitHub(t).forge(t, adminToken).CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: ref, OwnAccount: true, Visibility: domain.ForgeInternal})
	if !errors.Is(err, domain.ErrUnsupported) {
		t.Errorf("an internal repository of an account: %v", err)
	}
}
