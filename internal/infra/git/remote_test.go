package git

import (
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

type plainNetwork struct{}

func (plainNetwork) GitEnv(env []string, _ string) ([]string, error) { return env, nil }
func (plainNetwork) Redact(text string) string                       { return text }

// The token goes to the upstream's host only, and never into the arguments.
func TestUpstreamCommandToken(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "7")
	m := &Remote{Repos: NewRepositories(t.TempDir()), SSHKeyPath: "/key", SSHKnownHostsPath: "/hosts"}
	const auth = "GIT_CONFIG_VALUE_0=Authorization: Basic eC1hY2Nlc3MtdG9rZW46c2VjcmV0" // x-access-token:secret

	run := func(up domain.GitUpstream) []string {
		t.Helper()
		up.Network = plainNetwork{}
		cmd, err := m.upstreamCommand(t.Context(), up, "", "ls-remote", up.URL)
		if err != nil {
			t.Fatal(err)
		}
		if args := strings.Join(cmd.Args, " "); strings.Contains(args, "secret") || strings.Contains(args, "eC1h") {
			t.Errorf("the arguments have the token: %s", args)
		}
		if slices.Contains(cmd.Env, "GIT_CONFIG_COUNT=7") || !slices.Contains(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null") {
			t.Error("Git reads settings of the server's environment")
		}
		return cmd.Env
	}
	env := run(domain.GitUpstream{URL: "https://GitHub.com:8443/a/b", Token: "secret"})
	if !slices.Contains(env, auth) || !slices.Contains(env, "GIT_CONFIG_KEY_0=http.https://github.com:8443/.extraHeader") {
		t.Errorf("env = %v", env)
	}
	hasHeader := func(env []string) bool {
		return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_CONFIG_VALUE_") })
	}
	if hasHeader(run(domain.GitUpstream{URL: "https://github.com/a/b"})) {
		t.Error("a header without a token")
	}
	env = run(domain.GitUpstream{URL: "git@github.com:a/b", SSH: true, Token: "secret"})
	if hasHeader(env) || !slices.ContainsFunc(env, func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_SSH_COMMAND=") && strings.Contains(kv, `-i "/key"`) && strings.Contains(kv, `"/hosts"`)
	}) {
		t.Errorf("ssh env = %v", env)
	}
}

// A name never leads out of the directory.
func TestRepositoriesPath(t *testing.T) {
	s := NewRepositories("/r")
	for name, want := range map[string]string{"a/b": "/r/a/b.git", "../x": "/r/x.git", "a/../../x": "/r/x.git", "/x": "/r/x.git"} {
		if got := s.Path(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
