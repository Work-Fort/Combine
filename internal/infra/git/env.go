package git

import (
	"context"
	"os"
	"os/exec"
)

// tlsEnv names the certificates to trust. Git needs them to reach other servers, and
// Combine's hooks to reach Hive and webhooks.
var tlsEnv = []string{"SSL_CERT_FILE", "SSL_CERT_DIR"}

// proxyEnv names the proxies of the host, which count until some are saved in the database.
var proxyEnv = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
}

// baseEnv returns the whole environment for a Git command: fixed values, and of this
// process only PATH, TMPDIR, TZ and the variables called names, if set. Everything else
// stays out, because it can hold credentials, or settings that change what Git does.
func baseEnv(names ...string) []string {
	env := []string{
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
	for _, name := range append([]string{"PATH", "TMPDIR", "TZ"}, names...) {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// withoutHooks returns args for a Git command that starts no program that the
// repository names.
func withoutHooks(args ...string) []string {
	return append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
}

// internalCommand returns a Git command of Combine itself in dir. It runs no hooks and
// gets only baseEnv.
func internalCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", withoutHooks(args...)...)
	cmd.Dir = dir
	cmd.Env = baseEnv()
	return cmd
}
