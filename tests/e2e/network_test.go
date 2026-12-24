package e2e

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// A company network: GitHub can only be reached through a proxy that needs a
// password and signs its own certificates.
func TestNetworkSettings(t *testing.T) {
	const (
		proxyPass = "c0rp/p@ss"
		token     = "ghp_network_token"
		unknown   = "git.upstream.invalid" // does not resolve here
		unrouted  = "203.0.113.10"         // has no route from here
		api       = "api.upstream.invalid"
	)
	secrets := []string{proxyPass, "c0rp%2Fp%40ss", "c0rp", base64.StdEncoding.EncodeToString([]byte("bob:" + proxyPass)), token}
	noSecrets := func(where, text string) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("%s has a secret: %s", where, text)
			}
		}
	}

	dir := t.TempDir()
	bare, work := filepath.Join(dir, "upstream.git"), filepath.Join(dir, "work")
	gitOK := func(cwd string, args ...string) string {
		t.Helper()
		out, err := runGitE2E(t, cwd, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	gitOK(dir, "init", "--bare", "-b", "main", bare)
	gitOK(bare, "config", "http.receivepack", "true")
	gitOK(dir, "init", "-b", "main", work)
	advance := func(msg string) string {
		t.Helper()
		gitOK(work, "commit", "--allow-empty", "-m", msg)
		gitOK(work, "push", bare, "main")
		return gitOK(work, "rev-parse", "HEAD")
	}
	advance("one")

	company, public := harness.NewCA(t), harness.NewCA(t)
	gitSite := gitUpstreamHandler(bare, "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)), func(string) {})
	proxy := harness.StartInterceptProxy(t, "bob", proxyPass, map[string]harness.Site{
		unknown:  {CA: company, Handler: gitSite},
		unrouted: {CA: public, Handler: gitSite}, // not intercepted
		api: {CA: company, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("Authorization") != "Bearer "+token:
				w.WriteHeader(http.StatusUnauthorized)
			case r.URL.Path == "/repos/acme/app/issues":
				fmt.Fprint(w, `[{"number":5,"title":"Broken","state":"open","user":{"login":"octocat"},"author_association":"NONE",
					"html_url":"https://github.com/acme/app/issues/5","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:00:00Z"}]`)
			default:
				fmt.Fprint(w, `[]`)
			}
		})},
	})

	companyPEM, err := os.ReadFile(company.File)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	idp, stopIdP, sign := harness.StartJWKSStub()
	defer stopIdP()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_OIDC_ISSUER=", "COMBINE_OIDC_CLIENT_ID=", "COMBINE_DEBUG=true",
		"COMBINE_LOCAL_MODE=true", "COMBINE_SEED_FILE=" + writeLocalSeed(t, "http://"+idp, "http://"+idp+"/jwks", nil),
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=" + strings.Join([]string{"github.com", unknown, unrouted, api}, ","),
		"COMBINE_UPSTREAM_TOKEN_DIR=" + dir,
		"COMBINE_UPSTREAM_GITHUB_API_URL=https://" + api,
		"SSL_CERT_FILE=" + public.File,
	})
	admin := sign("uuid-localuser", "localuser", "Local User", "user")
	call := func(want int, who, method, path string, body any) string {
		t.Helper()
		code, raw := doCombineAPI(t, d, who, method, "/api/v1"+path, body)
		if code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, code, want, raw)
		}
		noSecrets(method+" "+path, string(raw))
		return string(raw)
	}

	call(200, admin, "PUT", "/settings/upstream_token_files", map[string]any{"value": tokenFile})

	// Only policy:admin may use the API.
	stranger := sign("uuid-other", "other", "Other", "user")
	for _, who := range []string{stranger, seededFlowKey} {
		call(403, who, "GET", "/network", nil)
		call(403, who, "PUT", "/network", map[string]any{"https_proxy": "http://evil.invalid"})
	}

	settings := func(password string) map[string]any {
		return map[string]any{"https_proxy": "http://bob:" + password + "@" + proxy.Addr, "no_proxy": "corp.invalid", "ca_bundle": string(companyPEM)}
	}
	importBody := func(name, host string) map[string]any {
		return map[string]any{"name": name, "upstream_url": "https://" + host + "/upstream.git"}
	}
	call(400, admin, "POST", "/repos/import", importBody("app", unknown))
	if got := call(200, admin, "PUT", "/network", settings("wrong-c0rp")); !strings.Contains(got, `"https_proxy_has_credentials":true`) ||
		!strings.Contains(got, `"https_proxy":"http://`+proxy.Addr+`"`) {
		t.Errorf("saved = %s", got)
	}
	code, raw := doCombineAPI(t, d, admin, "POST", "/api/v1/repos/import", importBody("app", unknown))
	if code < 400 || !strings.Contains(string(raw), "407") {
		t.Errorf("import with a wrong password = %d: %s", code, raw)
	}
	noSecrets("failed import", string(raw))
	call(200, admin, "PUT", "/network", settings("c0rp%2Fp%40ss"))

	for name, host := range map[string]string{"intercepted": unknown, "public": unrouted} {
		call(201, admin, "POST", "/repos/import", importBody(name, host))
		head := advance("for " + name)
		if got := call(200, admin, "POST", "/repos/"+name+"/sync", map[string]any{}); !strings.Contains(got, head) {
			t.Errorf("%s: sync = %s, want %s", name, got, head)
		}
		branch := "feat/" + name
		gitOK(work, "-c", "http.extraHeader=Authorization: Bearer "+admin, "push", "http://"+d.HTTPAddr+"/"+name+".git", "HEAD:refs/heads/"+branch)
		call(200, admin, "POST", "/repos/"+name+"/upstream/publish", map[string]any{"branch": branch})
		if got := gitOK(bare, "rev-parse", branch); got != head {
			t.Errorf("%s: published %s, want %s", name, got, head)
		}
		if proxy.Hits(host) == 0 {
			t.Errorf("%s did not go through the proxy", name)
		}
	}

	// The settings outlive a restart, and the poller uses them.
	d.Restart(t)
	call(201, admin, "POST", "/repos", map[string]any{"name": "app"})
	call(200, admin, "PATCH", "/repos/app/upstream", map[string]any{"upstream_url": "https://github.com/acme/app", "upstream_events": true})
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if strings.Contains(call(200, admin, "GET", "/repos/app/upstream/events", nil), "github:issue:5:opened") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not polled: %s", call(200, admin, "GET", "/repos/app/upstream", nil))
		}
	}

	// Clearing applies to the next operation.
	call(200, admin, "PUT", "/network", map[string]any{})
	call(400, admin, "POST", "/repos/intercepted/sync", map[string]any{})

	logs, err := os.ReadFile(d.StderrPath())
	if err != nil {
		t.Fatal(err)
	}
	noSecrets("log", string(logs))
	if !strings.Contains(string(logs), "network settings changed") {
		t.Error("the change is not logged")
	}

	d.Restart(t, "COMBINE_LOCAL_MODE=false", "COMBINE_SEED_FILE=", "COMBINE_OIDC_ISSUER=http://"+idp, "COMBINE_OIDC_CLIENT_ID=combine")
	call(404, admin, "GET", "/network", nil)
	call(404, admin, "PUT", "/network", settings("x"))
}
