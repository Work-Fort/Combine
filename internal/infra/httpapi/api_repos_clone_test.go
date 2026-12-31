package web

import (
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

func TestRepoCloneURLs(t *testing.T) {
	for _, c := range []struct{ name, http, ssh, repo, wantHTTP, wantSSH string }{
		{"both", "https://combine.example", "ssh://combine.example:23231", "app", "https://combine.example/app.git", "ssh://combine.example:23231/app.git"},
		{"slashes at the end", "https://combine.example/git//", "ssh://combine.example/", "app", "https://combine.example/git/app.git", "ssh://combine.example/app.git"},
		{"nested name", "https://combine.example", "ssh://combine.example", "org/app", "https://combine.example/org/app.git", "ssh://combine.example/org/app.git"},
		{"no SSH", "https://combine.example", "", "app", "https://combine.example/app.git", ""},
		{"no HTTP", "", "ssh://combine.example", "app", "", "ssh://combine.example/app.git"},
		{"neither", "", "", "app", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var s domain.ServerSettings
			s.HTTP.PublicURL, s.SSH.PublicURL = c.http, c.ssh
			s.HTTP.MTLSPublicURL = "https://mtls.example"
			got := repoToProto(domain.WithServerSettings(t.Context(), s), &domain.Repo{Name: c.repo})
			if got.HttpUrl != c.wantHTTP || got.SshUrl != c.wantSSH {
				t.Errorf("got %q and %q, want %q and %q", got.HttpUrl, got.SshUrl, c.wantHTTP, c.wantSSH)
			}
		})
	}
}

// Every answer with a repository has its clone addresses.
func TestRepoAnswersHaveCloneURLs(t *testing.T) {
	for _, ssh := range []bool{true, false} {
		cfg := config.DefaultConfig()
		cfg.HTTP.PublicURL = "https://combine.example/"
		cfg.SSH.PublicURL = "ssh://combine.example:23231"
		cfg.SSH.Enabled = ssh
		cfg.MTLS.PublicURL = "https://mtls.example"
		a := &browseAPI{t: t, router: newPolicyRouterWithConfig(t, cfg, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
			backend.BackendConfig{}, log.New(&strings.Builder{}))}
		for _, r := range []struct {
			status             int
			method, path, body string
		}{
			{201, "POST", "/repos", `{"name":"org/app"}`},
			{200, "GET", "/repos", ""},
			{200, "GET", "/repos/org/app", ""},
			{200, "PATCH", "/repos/org/app", `{"description":"d"}`},
		} {
			body := a.expect(r.status, "root", r.method, r.path, r.body, `"http_url":"https://combine.example/org/app.git"`)
			if got := strings.Contains(body, `"ssh_url":"ssh://combine.example:23231/org/app.git"`); got != ssh {
				t.Errorf("%s %s with SSH %t: %s", r.method, r.path, ssh, body)
			}
			if !ssh && strings.Contains(body, "ssh://") {
				t.Errorf("%s %s has an SSH address without SSH: %s", r.method, r.path, body)
			}
		}
	}
}
