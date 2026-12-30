package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// Two Forts, each with its own Combine, data and database, exchange exact revisions. The
// source knows the target only by its client certificate, combine-fort-b.

const (
	peerB = "combine-fort-b"
	peerC = "combine-fort-c"
	// hostile is a configured source that vouches for any bundle, so that only the checks
	// of the target itself are left.
	hostile = "fort_x"
)

type forts struct {
	*testing.T
	ca             *harness.CA
	source, target *harness.Daemon
	sourceURL      string // of the mTLS listener
	work           string // a clone with everything that the source has, and more
	// appID is the repository "app" of the target.
	appID string

	base, head string
	// chain is base..head, parents first.
	chain []string
	// secrets are commits of the source that have nothing to do with the offer.
	secrets map[string]string

	mu       sync.Mutex
	vouched  map[string]map[string]any // offers of the hostile source
	template map[string]any            // a real offer
}

// answer is what a transfer route said.
type answer struct {
	status int
	raw    []byte
	body   map[string]any
}

func (a answer) str(field string) string { s, _ := a.body[field].(string); return s }

// code is the error code without the prefix of the enum.
func (a answer) code() string {
	return strings.ToUpper(strings.TrimPrefix(a.str("code"), "REVISION_TRANSFER_ERROR_CODE_"))
}

func (f *forts) git(args ...string) string {
	f.Helper()
	out, err := runGitE2E(f.T, f.work, nil, args...)
	if err != nil {
		f.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// commit adds a commit with one file on the current branch.
func (f *forts) commit(name, content string) string {
	f.Helper()
	path := filepath.Join(f.work, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.Fatal(err)
	}
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "change "+name)
	return f.git("rev-parse", "HEAD")
}

// on makes commits on a new branch and returns its tip.
func (f *forts) on(branch, from string, fn func()) string {
	f.Helper()
	f.git("checkout", "-q", "-f", "-B", branch, from)
	fn()
	return f.git("rev-parse", "HEAD")
}

func pushAs(t *testing.T, d *harness.Daemon, dir, user, repo string, refs ...string) {
	t.Helper()
	token := d.SignJWT("uuid-"+user, user, user, "user")
	args := append([]string{"-c", "http.extraHeader=Authorization: Bearer " + token, "push", "-q", "http://" + d.HTTPAddr + "/" + repo + ".git"}, refs...)
	if out, err := runGitE2E(t, dir, nil, args...); err != nil {
		t.Fatalf("push %v: %v\n%s", refs, err, out)
	}
}

func rule(repo, who string, capabilities ...string) map[string]any {
	return map[string]any{"repo": repo, "principals": []string{who}, "capabilities": capabilities}
}

// allow replaces the rules of a daemon.
func (f *forts) allow(d *harness.Daemon, rules ...map[string]any) {
	f.Helper()
	if a := f.as(d, "root", "PUT", "/api/v1/policy", map[string]any{"combine": rules}); a.status != http.StatusOK {
		f.Fatalf("policy = %d %s", a.status, a.raw)
	}
}

// sourceRules let the peers fetch offers, and nothing else.
func sourceRules() []map[string]any {
	return []map[string]any{
		rule("app", "offerer", "revision_transfer:offer"),
		rule("*", peerB, "revision_transfer:fetch"), rule("*", peerC, "revision_transfer:fetch"),
	}
}

func targetRules() []map[string]any {
	return []map[string]any{
		rule("app", "importer", "revision_transfer:import"), rule("other", "importer", "revision_transfer:import"),
		rule("app", "promoter", "revision_transfer:promote"),
		rule("app", "reader", "repo:read"),
	}
}

// recheck repeats a call that succeeded after its caller lost the right to it, which must be
// refused, and once more with the right back. The caller has no other right in "app".
func (f *forts) recheck(what, user string, first answer, call func() answer) {
	f.Helper()
	var rest []map[string]any
	for _, r := range targetRules() {
		if r["principals"].([]string)[0] != user {
			rest = append(rest, r)
		}
	}
	f.allow(f.target, rest...)
	f.expect(what+" without any right", call(), http.StatusNotFound, "REPOSITORY_NOT_FOUND")
	f.allow(f.target, append(rest, rule("app", user, "repo:read"))...)
	f.expect(what+" with only the right to read", call(), http.StatusForbidden, "PERMISSION_DENIED")
	f.allow(f.target, targetRules()...)
	if a := call(); a.status != http.StatusOK || !bytes.Equal(a.raw, first.raw) {
		f.Errorf("%s with the right back = %d %s, want %s", what, a.status, a.raw, first.raw)
	}
}

func newForts(t *testing.T, targetEnv ...string) *forts {
	t.Helper()
	f := &forts{T: t, ca: harness.NewCA(t), work: t.TempDir(), secrets: map[string]string{}, vouched: map[string]map[string]any{}}

	cert, key := f.ca.Issue(t, "combine-fort-a")
	addr := harness.FreePort()
	f.sourceURL = "https://" + addr
	f.source = harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_MTLS_ADDR=" + addr, "COMBINE_MTLS_CERT=" + cert, "COMBINE_MTLS_KEY=" + key, "COMBINE_MTLS_CLIENT_CA=" + f.ca.File,
		"COMBINE_TRANSFER_FORT_ID=fort_a", "COMBINE_TRANSFER_RECIPIENTS=fort_b=" + peerB + ",fort_c=" + peerC,
	})
	liarCert, liarKey := f.ca.Issue(t, "liar")
	liar := httptest.NewUnstartedServer(http.HandlerFunc(f.vouch))
	liar.TLS = f.ca.TLSConfig(t, liarCert, liarKey)
	liar.StartTLS()
	t.Cleanup(liar.Close)
	cert, key = f.ca.Issue(t, peerB)
	f.target = harness.StartDaemonWithEnv(t, combineBin, append([]string{
		"COMBINE_BOOTSTRAP_ADMINS=root", "COMBINE_TRANSFER_FORT_ID=fort_b",
		"COMBINE_TRANSFER_SOURCES=fort_a=" + f.sourceURL + "," + hostile + "=" + liar.URL,
		"COMBINE_TRANSFER_SOURCE_IDENTITIES=fort_a=" + peerB + "," + hostile + "=" + peerB,
		"COMBINE_TRANSFER_CERT=" + cert, "COMBINE_TRANSFER_KEY=" + key, "COMBINE_TRANSFER_CA_CERT=" + f.ca.File,
	}, targetEnv...))

	root := f.source.APIClient(t, "root")
	root.CreateRepo(t, "app", true)
	f.allow(f.source, sourceRules()...)
	root = f.target.APIClient(t, "root")
	root.CreateRepo(t, "app", true)
	root.CreateRepo(t, "other", true)
	f.allow(f.target, targetRules()...)
	f.appID = fmt.Sprint(root.GetRepo(t, "app")["id"])

	f.git("init", "-q", "-b", "main")
	f.commit("README", "first\n")
	f.base = f.commit("README", "second\n")
	pushAs(t, f.target, f.work, "root", "app", "main")

	f.on("topic", f.base, func() {
		f.chain = append(f.chain, f.commit("feature/a", "one\n"), f.commit(".github/workflows/ci.yaml", "on: push\n"), f.commit("feature/a", "two\n"))
	})
	f.head = f.chain[2]
	f.secrets["after the head"] = f.commit("later", "not offered yet\n")
	f.secrets["private sibling"] = f.on("private/plans", f.base, func() { f.commit("plans", "secret plans\n") })
	f.secrets["side branch"] = f.on("side", f.chain[0], func() { f.commit("side", "side work\n") })
	f.secrets["merged elsewhere"] = f.on("integration", f.chain[1], func() { f.git("merge", "-q", "--no-ff", "-m", "merge side", "side") })
	f.git("checkout", "-q", "--orphan", "detached-history")
	f.git("rm", "-q", "-r", "-f", ".")
	f.secrets["unrelated root"] = f.commit("customer", "secret customer\n")
	f.git("tag", "-a", "-m", "secret tag", "customer-1", f.secrets["unrelated root"])
	f.git("checkout", "-q", "-f", "main")
	f.git("branch", "-q", "-D", "detached-history") // only the tag has it
	pushAs(t, f.source, f.work, "root", "app", "main", "topic", "private/plans", "side", "integration", "customer-1")
	return f
}

func (f *forts) request(method, url, token, kind string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(f.Context(), method, url, body)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	return req, nil
}

func (f *forts) do(c *http.Client, method, url, token, kind string, body io.Reader) (answer, error) {
	req, err := f.request(method, url, token, kind, body)
	if err != nil {
		return answer{}, err
	}
	return send(c, req)
}

func send(c *http.Client, req *http.Request) (answer, error) {
	resp, err := c.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode}
	if a.raw, err = io.ReadAll(resp.Body); err != nil {
		return a, err
	}
	_ = json.Unmarshal(a.raw, &a.body) // bundles and Git answers aren't JSON
	return a, nil
}

var transferClient = &http.Client{Timeout: 90 * time.Second}

// as calls a daemon with the token of a user.
func (f *forts) as(d *harness.Daemon, user, method, path string, body any) answer {
	f.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.Fatal(err)
	}
	a, err := f.do(transferClient, method, "http://"+d.HTTPAddr+path, d.SignJWT("uuid-"+user, user, user, "user"), "application/json", bytes.NewReader(raw))
	if err != nil {
		f.Fatalf("%s %s: %v", method, path, err)
	}
	return a
}

// asPeer calls the source with a client certificate only.
func (f *forts) asPeer(name, method, path string) answer {
	f.Helper()
	return f.asPeerWith(name, method, path, nil)
}

func (f *forts) asPeerWith(name, method, path string, body map[string]any) answer {
	f.Helper()
	var kind string
	var content io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.Fatal(err)
		}
		kind, content = "application/json", bytes.NewReader(raw)
	}
	cert, key := f.ca.Issue(f.T, name)
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: f.ca.TLSConfig(f.T, cert, key), DisableKeepAlives: true}}
	a, err := f.do(c, method, f.sourceURL+path, "", kind, content)
	if err != nil {
		f.Fatalf("%s %s as %s: %v", method, path, name, err)
	}
	return a
}

func (f *forts) expect(what string, a answer, status int, code string) {
	f.Helper()
	if a.status != status || a.code() != code {
		f.Errorf("%s = %d %s, want %d %q", what, a.status, a.raw, status, code)
	}
}

func (f *forts) offerRequest(key string, change map[string]any) map[string]any {
	req := map[string]any{
		"idempotency_key": key, "target_fort_id": "fort_b", "target_repo_id": f.appID, "peer_principal": peerB, "base_sha": f.base, "head_sha": f.head,
	}
	maps.Copy(req, change)
	return req
}

func (f *forts) offer(key string, change map[string]any) answer {
	f.Helper()
	a := f.as(f.source, "offerer", "POST", "/api/v1/repos/app/revision-offers", f.offerRequest(key, change))
	if a.status != http.StatusCreated {
		f.Fatalf("offer = %d %s, log:\n%s", a.status, a.raw, f.source.Log(f.T))
	}
	return a
}

func (f *forts) download(offer answer) []byte {
	f.Helper()
	a := f.asPeer(peerB, "GET", "/api/v1/revision-offers/"+offer.str("offer_id")+"/bundle")
	if a.status != http.StatusOK || hexSum(a.raw) != offer.str("bundle_sha256") {
		f.Fatalf("bundle = %d, %d bytes", a.status, len(a.raw))
	}
	return a.raw
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func importRequest(key string, offer map[string]any) map[string]any {
	return map[string]any{
		"idempotency_key": key, "source_fort_id": offer["source_fort_id"], "offer_id": offer["offer_id"], "approved_base_ref": "refs/heads/main",
		"expected_bundle_sha256": offer["bundle_sha256"], "expected_head_sha": offer["head_sha"],
	}
}

// tryImport uploads a bundle. Unlike upload, it can run in any goroutine.
func (f *forts) tryImport(user, repo string, req map[string]any, bundle []byte) (answer, error) {
	r, err := f.importCall(user, repo, req, bundle)
	if err != nil {
		return answer{}, err
	}
	return send(transferClient, r)
}

func (f *forts) importCall(user, repo string, req map[string]any, bundle []byte) (*http.Request, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	for _, p := range []struct {
		name, kind string
		body       []byte
	}{{"request", "application/json", raw}, {"bundle", "application/x-git-bundle", bundle}} {
		part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + p.name + `"`}, "Content-Type": {p.kind}})
		if err != nil {
			return nil, err
		}
		_, _ = part.Write(p.body)
	}
	_ = mw.Close()
	return f.request("POST", "http://"+f.target.HTTPAddr+"/api/v1/repos/"+repo+"/revision-imports",
		f.target.SignJWT("uuid-"+user, user, user, "user"), mw.FormDataContentType(), &form)
}

func (f *forts) upload(repo string, req map[string]any, bundle []byte) answer {
	f.Helper()
	a, err := f.tryImport("importer", repo, req, bundle)
	if err != nil {
		f.Fatalf("import: %v", err)
	}
	return a
}

func (f *forts) imports() []any {
	f.Helper()
	a := f.as(f.target, "importer", "GET", "/api/v1/repos/app/revision-imports", nil)
	if a.status != http.StatusOK {
		f.Fatalf("list imports = %d %s", a.status, a.raw)
	}
	list, _ := a.body["imports"].([]any)
	return list
}

// quarantined returns the quarantine repositories of the target.
func (f *forts) quarantined() []string {
	f.Helper()
	found, err := filepath.Glob(filepath.Join(f.target.DataDir, "quarantine", "*", "*"))
	if err != nil {
		f.Fatal(err)
	}
	return found
}

func (f *forts) appDir() string { return filepath.Join(f.target.DataDir, "repos", "app.git") }

// served identifies every file of the repositories that the target serves: refs, objects,
// configuration and hooks.
func (f *forts) served() string {
	f.Helper()
	sum := sha256.New()
	root := filepath.Join(f.target.DataDir, "repos")
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(sum, path, e.Type())
		if !e.Type().IsRegular() {
			return nil
		}
		content, err := os.ReadFile(path)
		fmt.Fprintln(sum, hexSum(content))
		return err
	})
	if err != nil {
		f.Fatal(err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// untouched returns a check that nothing was imported since.
func (f *forts) untouched() func(what string) {
	f.Helper()
	before := f.served()
	return func(what string) {
		f.Helper()
		if f.served() != before {
			f.Errorf("%s changed a served repository", what)
		}
		if q := f.quarantined(); len(q) != 0 {
			f.Errorf("%s left %v in quarantine", what, q)
		}
		if left, _ := os.ReadDir(filepath.Join(f.target.DataDir, "transfers", "tmp")); len(left) != 0 {
			f.Errorf("%s left %v", what, left)
		}
		if list := f.imports(); len(list) != 0 {
			f.Errorf("%s left the receipts %v", what, list)
		}
	}
}

// hidden checks that no reader of the target can get at the head.
func (f *forts) hidden(when string) {
	f.Helper()
	for _, user := range []string{"reader", "root"} {
		for _, path := range []string{"/commits/" + f.head, "/commits?ref=" + f.head, "/compare?base=main&head=" + f.head, "/blobs/lines?path=feature/a&start=1&end=2&ref=" + f.head} {
			if a := f.as(f.target, user, "GET", "/api/v1/repos/app"+path, nil); a.status != http.StatusNotFound {
				f.Errorf("%s: GET %s as %s = %d %s", when, path, user, a.status, a.raw)
			}
		}
		// The control shows that it is the commit that is missing, not the right to read.
		if a := f.as(f.target, user, "GET", "/api/v1/repos/app/commits/"+f.base, nil); a.status != http.StatusOK {
			f.Errorf("%s: the base as %s = %d %s", when, user, a.status, a.raw)
		}
		if out, err := f.fetch(user, f.base); err != nil {
			f.Errorf("%s: fetch of the base by its ID as %s: %v\n%s", when, user, err, out)
		}
		if out, err := f.fetch(user, f.head); err == nil || !strings.Contains(out, "not our ref") {
			f.Errorf("%s: fetch of the head by its ID as %s: %v\n%s", when, user, err, out)
		}
	}
}

// fetch asks the target for a commit or branch, into an empty repository.
func (f *forts) fetch(user, what string) (string, error) {
	f.Helper()
	dir := f.TempDir()
	if out, err := runGitE2E(f.T, dir, nil, "init", "-q"); err != nil {
		f.Fatal(out)
	}
	token := f.target.SignJWT("uuid-"+user, user, user, "user")
	return runGitE2E(f.T, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+token, "fetch", "-q", "http://"+f.target.HTTPAddr+"/app.git", what)
}

// The peer gets base..head and nothing else, and has no way to read the repository.
func TestRevisionTransferSendsOnlyTheRange(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	offer := f.offer("k", nil)
	id := offer.str("offer_id")

	// The repository is closed to the peer, before and after it has the bundle.
	closed := func(when string) {
		t.Helper()
		for _, path := range []string{"", "/branches", "/tags", "/commits", "/commits/" + f.head, "/compare?base=main&head=topic", "/pulls"} {
			if a := f.asPeer(peerB, "GET", "/api/v1/repos/app"+path); a.status != http.StatusForbidden {
				t.Errorf("%s: GET /repos/app%s = %d %s, want 403", when, path, a.status, a.raw)
			}
		}
		// Git answers as for a repository that doesn't exist.
		for _, repo := range []string{"app", "no-such-repo"} {
			if a := f.asPeer(peerB, "GET", "/"+repo+".git/info/refs?service=git-upload-pack"); a.status != http.StatusNotFound || bytes.Contains(a.raw, []byte("refs/")) {
				t.Errorf("%s: refs of %s = %d %s, want 404", when, repo, a.status, a.raw)
			}
			if a := f.asPeer(peerB, "POST", "/"+repo+".git/git-upload-pack"); a.status != http.StatusNotFound {
				t.Errorf("%s: upload-pack of %s = %d %s, want 404", when, repo, a.status, a.raw)
			}
		}
		cert, key := f.ca.Issue(t, peerB)
		git := func(args ...string) {
			t.Helper()
			ssl := []string{"-c", "http.sslCert=" + cert, "-c", "http.sslKey=" + key, "-c", "http.sslCAInfo=" + f.ca.File}
			dir := t.TempDir()
			if out, err := runGitE2E(t, dir, nil, "init", "-q"); err != nil {
				t.Fatal(out)
			}
			if out, err := runGitE2E(t, dir, []string{"GIT_TERMINAL_PROMPT=0"}, append(ssl, args...)...); err == nil || !strings.Contains(out, "not found") {
				t.Errorf("%s: git %v: %v\n%s", when, args, err, out)
			}
		}
		git("clone", f.sourceURL+"/app.git", "clone")
		git("fetch", f.sourceURL+"/app.git", "main")
		git("fetch", f.sourceURL+"/app.git", f.head)
		git("fetch", f.sourceURL+"/app.git", f.secrets["private sibling"])
	}
	closed("before the download")
	bundle := f.download(offer)
	closed("after the download")

	// What the peer sees of the offer names the range only.
	seen := f.asPeer(peerB, "GET", "/api/v1/revision-offers/"+id)
	if seen.status != http.StatusOK || fmt.Sprint(seen.body["commit_shas"]) != fmt.Sprint(f.chain) || seen.str("base_sha") != f.base || seen.str("head_sha") != f.head {
		t.Errorf("offer for the peer = %d %s", seen.status, seen.raw)
	}
	for _, private := range []string{"private/plans", "topic", "integration", "customer-1", "idempotency_key"} {
		if bytes.Contains(seen.raw, []byte(private)) || bytes.Contains(bundle, []byte(private)) {
			t.Errorf("the peer learns of %q", private)
		}
	}

	header, pack, ok := bytes.Cut(bundle, []byte("\n\n"))
	lines := strings.Split(string(header), "\n")
	if !ok || len(lines) != 3 || !strings.HasPrefix(lines[1], "-"+f.base) || !strings.HasPrefix(lines[2], f.head+" ") {
		t.Fatalf("bundle header = %q", header)
	}
	// Unpack it where only the history of base is, and look at every object that arrives.
	bare := filepath.Join(t.TempDir(), "bare.git")
	f.git("clone", "-q", "--bare", "--single-branch", "--no-tags", "--branch", "main", "file://"+f.work, bare)
	cmd := exec.CommandContext(t.Context(), "git", "unpack-objects", "-q", "--strict")
	cmd.Dir, cmd.Stdin = bare, bytes.NewReader(pack)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unpack: %v\n%s", err, out)
	}
	loose, err := filepath.Glob(filepath.Join(bare, "objects", "??", "*"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, path := range loose {
		got[filepath.Base(filepath.Dir(path))+filepath.Base(path)] = true
	}
	want := map[string]bool{}
	for _, id := range strings.Fields(f.git("rev-list", "--objects", "--no-object-names", f.head, "^"+f.base)) {
		want[id] = true
	}
	if !maps.Equal(got, want) || int(binary.BigEndian.Uint32(pack[8:12])) != len(want) {
		t.Errorf("the pack has %d objects, %v; want %v", binary.BigEndian.Uint32(pack[8:12]), got, want)
	}
	for what, secret := range f.secrets {
		if _, err := runGitE2E(t, bare, nil, "cat-file", "-e", secret); err == nil {
			t.Errorf("the bundle has the commit %s", what)
		}
		for _, object := range strings.Fields(f.git("rev-list", "--objects", "--no-object-names", secret, "^"+f.head)) {
			if got[object] {
				t.Errorf("the bundle has the object %s (%s)", object, what)
			}
		}
	}
	parent := f.base
	for _, id := range f.chain {
		if out, err := runGitE2E(t, bare, nil, "show", "-s", "--format=%P", id); err != nil || out != parent {
			t.Errorf("parents of %s = %q, %v, want only %s", id, out, err, parent)
		}
		parent = id
	}
}

// The peer never sees the idempotency key of its offer, also when it may make offers itself.
func TestRevisionTransferHidesKeyFromPeer(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	const secret = "key-of-the-offerer"
	offer := f.offer(secret, nil)
	path := "/api/v1/revision-offers/" + offer.str("offer_id")
	f.allow(f.source, append(sourceRules(), rule("app", peerB, "revision_transfer:offer"), rule("app", peerC, "revision_transfer:offer"))...)

	redacted := func(what string, a answer, status int, key string) {
		t.Helper()
		if a.status != status || !bytes.Contains(a.raw, []byte(offer.str("bundle_sha256"))) {
			t.Errorf("%s = %d %s, want %d with the offer", what, a.status, a.raw, status)
		}
		if bytes.Contains(a.raw, []byte("idempotency_key")) || bytes.Contains(a.raw, []byte(key)) {
			t.Errorf("%s shows the idempotency key: %s", what, a.raw)
		}
	}
	redacted("the offer for its peer", f.asPeer(peerB, "GET", path), http.StatusOK, secret)
	// The same right to make offers shows the key to everyone else.
	if a := f.asPeer(peerC, "GET", path); a.status != http.StatusOK || a.str("idempotency_key") != secret {
		t.Errorf("the offer for another offerer = %d %s", a.status, a.raw)
	}
	if a := f.as(f.source, "offerer", "GET", path, nil); a.status != http.StatusOK || a.str("idempotency_key") != secret {
		t.Errorf("the offer for its offerer = %d %s", a.status, a.raw)
	}
	// Only the right to make offers allows these two, so the peer does have it.
	const own = "key-of-the-peer"
	const offers = "/api/v1/repos/app/revision-offers"
	redacted("an offer that the peer makes", f.asPeerWith(peerB, "POST", offers, f.offerRequest(own, nil)), http.StatusCreated, own)
	redacted("the same offer again", f.asPeerWith(peerB, "POST", offers, f.offerRequest(own, nil)), http.StatusOK, own)
	redacted("a revocation by the peer", f.asPeerWith(peerB, "POST", path+"/revoke", map[string]any{}), http.StatusOK, secret)
	redacted("the revoked offer for its peer", f.asPeer(peerB, "GET", path), http.StatusOK, secret)
}

// Only the peer of an offer, for its repository, while it is active and the source says so.
func TestRevisionTransferRefusesOthersAndRevoked(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	offer := f.offer("k", nil)
	path := "/api/v1/revision-offers/" + offer.str("offer_id")
	bundle := f.download(offer)
	unchanged := f.untouched()
	refused := func(what string, a answer, status int, code string) {
		t.Helper()
		f.expect(what, a, status, code)
		unchanged(what)
	}

	for _, who := range []string{peerC, "stranger"} {
		f.expect("offer as "+who, f.asPeer(who, "GET", path), http.StatusNotFound, "OFFER_NOT_FOUND")
		f.expect("bundle as "+who, f.asPeer(who, "GET", path+"/bundle"), http.StatusNotFound, "OFFER_NOT_FOUND")
	}
	f.expect("bundle as an admin", f.as(f.source, "root", "GET", path+"/bundle", nil), http.StatusNotFound, "OFFER_NOT_FOUND")
	f.expect("revocation by the peer", f.asPeer(peerB, "POST", path+"/revoke"), http.StatusNotFound, "OFFER_NOT_FOUND")
	for what, change := range map[string]map[string]any{
		"unknown Fort": {"target_fort_id": "fort_z"}, "peer of another Fort": {"peer_principal": peerC},
	} {
		f.expect("offer to "+what, f.as(f.source, "offerer", "POST", "/api/v1/repos/app/revision-offers", f.offerRequest(what, change)), http.StatusUnprocessableEntity, "PEER_UNCONFIGURED")
	}

	req := importRequest("i", offer.body)
	with := func(change map[string]any) map[string]any {
		out := maps.Clone(req)
		maps.Copy(out, change)
		return out
	}
	refused("import into another repository", f.upload("other", req, bundle), http.StatusUnprocessableEntity, "RECIPIENT_MISMATCH")
	refused("import from an unknown Fort", f.upload("app", with(map[string]any{"source_fort_id": "fort_z"}), bundle), http.StatusUnprocessableEntity, "PEER_UNCONFIGURED")
	toC := f.offer("c", map[string]any{"target_fort_id": "fort_c", "peer_principal": peerC})
	refused("import of an offer to another Fort", f.upload("app", with(map[string]any{"offer_id": toC.str("offer_id")}), bundle), http.StatusNotFound, "OFFER_NOT_FOUND")
	f.template = offer.body
	for what, change := range map[string]map[string]any{
		"another target Fort": {"target_fort_id": "fort_c"}, "another peer": {"peer_principal": peerC},
	} {
		refused("import of an offer with "+what, f.upload("app", f.vouchFor(what, bundle, f.base, f.head, change), bundle), http.StatusUnprocessableEntity, "RECIPIENT_MISMATCH")
	}
	// Neither all rights nor another transfer right are enough.
	for _, who := range []string{"root", "promoter", "reader"} {
		a, err := f.tryImport(who, "app", req, bundle)
		if err != nil {
			t.Fatal(err)
		}
		refused("import by "+who, a, http.StatusForbidden, "PERMISSION_DENIED")
	}

	f.source.Kill(t)
	refused("import while the source is down", f.upload("app", req, bundle), http.StatusServiceUnavailable, "SOURCE_UNAVAILABLE")
	f.source.Start(t)

	// The target has the right bytes already when the source revokes them.
	if a := f.as(f.source, "offerer", "POST", path+"/revoke", map[string]any{}); a.status != http.StatusOK {
		t.Fatalf("revoke = %d %s", a.status, a.raw)
	}
	refused("import after the revocation", f.upload("app", req, bundle), http.StatusGone, "OFFER_REVOKED")
	f.expect("bundle after the revocation", f.asPeer(peerB, "GET", path+"/bundle"), http.StatusNotFound, "OFFER_NOT_FOUND")
	f.hidden("after the revocation")

	// It was only the revocation: a new offer of the same revision goes through.
	again := f.offer("again", nil)
	if a := f.upload("app", importRequest("again", again.body), f.download(again)); a.status != http.StatusCreated {
		t.Errorf("import of a new offer = %d %s", a.status, a.raw)
	}
}

// vouch answers as the hostile source.
func (f *forts) vouch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.vouched[strings.TrimPrefix(r.URL.Path, "/api/v1/revision-offers/")]
	if o == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o)
}

// vouchFor makes the hostile source offer a bundle, and returns the request to import it.
func (f *forts) vouchFor(name string, bundle []byte, base, head string, change map[string]any) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := maps.Clone(f.template)
	delete(o, "idempotency_key")
	o["offer_id"], o["source_fort_id"] = fmt.Sprintf("rof_%x", name), hostile
	o["base_sha"], o["head_sha"] = base, head
	o["bundle_sha256"] = hexSum(bundle)
	if _, text := o["bundle_size_bytes"].(string); text {
		o["bundle_size_bytes"] = fmt.Sprint(len(bundle))
	} else {
		o["bundle_size_bytes"] = len(bundle)
	}
	maps.Copy(o, change)
	f.vouched[o["offer_id"].(string)] = o
	return importRequest("import "+name, o)
}

// rawBundle makes a bundle that can break every rule: header has its prerequisites and
// refs, and revs says which objects are in it.
func (f *forts) rawBundle(header, revs string) []byte {
	f.Helper()
	cmd := exec.CommandContext(f.Context(), "git", "pack-objects", "--revs", "--stdout", "-q", "--thin")
	cmd.Dir, cmd.Stdin = f.work, strings.NewReader(revs)
	pack, err := cmd.Output()
	if err != nil {
		f.Fatalf("pack-objects: %v", err)
	}
	return append([]byte("# v2 git bundle\n"+header+"\n"), pack...)
}

// fastImport makes commits on top of base from the lines that write returns for each.
func (f *forts) fastImport(branch string, commits int, write func(w io.Writer, n int)) string {
	f.Helper()
	var in bytes.Buffer
	for n := range commits {
		fmt.Fprintf(&in, "commit refs/heads/%s\ncommitter T <t@example.com> 1700000000 +0000\ndata 1\nc\n", branch)
		if n == 0 {
			fmt.Fprintf(&in, "from %s\n", f.base)
		}
		write(&in, n)
	}
	cmd := exec.CommandContext(f.Context(), "git", "fast-import", "--quiet", "--force")
	cmd.Dir, cmd.Stdin = f.work, &in
	if out, err := cmd.CombinedOutput(); err != nil {
		f.Fatalf("fast-import: %v\n%s", err, out)
	}
	return f.git("rev-parse", branch)
}

// The target refuses every bundle that isn't one safe chain within the limits on an approved
// base, even if the source vouches for it. The source itself doesn't offer such revisions.
func TestRevisionTransferRejectsBadBundles(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	good := f.offer("k", nil)
	f.template = good.body
	bundle := f.download(good)

	merge := f.secrets["merged elsewhere"]
	modules := f.on("modules", f.base, func() { f.commit(".gitmodules", "[submodule \"x\"]\n\tpath = x\n\turl = https://example.com/x\n") })
	submodule := f.on("submodule", f.base, func() {
		f.git("update-index", "--add", "--cacheinfo", "160000,"+f.base+",vendor")
		f.git("commit", "-q", "-m", "link")
	})
	lfs := f.on("lfs", f.base, func() {
		f.commit("x.bin", "version https://git-lfs.github.com/spec/v1\noid sha256:"+strings.Repeat("a", 64)+"\nsize 5\n")
	})
	unapproved := f.on("feat/unapproved", f.base, func() { f.commit("wip", "wip\n") })
	pushAs(t, f.target, f.work, "root", "app", "feat/unapproved")
	onUnapproved := f.on("on-unapproved", unapproved, func() { f.commit("more", "more\n") })
	long := f.fastImport("long", 65, func(w io.Writer, n int) { fmt.Fprintf(w, "M 100644 inline f\ndata <<E\n%d\nE\n", n) })
	many := f.fastImport("many", 1, func(w io.Writer, _ int) {
		for n := range 50000 { // and a tree and a commit
			fmt.Fprintf(w, "M 100644 inline d/%d\ndata <<E\n%d\nE\n", n, n)
		}
	})
	huge := f.on("huge", f.base, func() {
		path := filepath.Join(f.work, "zeros") // small as a bundle
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, 256<<20+1); err != nil {
			t.Fatal(err)
		}
		f.git("add", "-A")
		f.git("commit", "-q", "-m", "zeros")
	})
	f.git("checkout", "-q", "-f", "main")

	const ref = " refs/workfort/offer\n"
	plain := func(base, head string) []byte { return f.rawBundle("-"+base+"\n"+head+ref, head+"\n^"+base+"\n") }
	pack := f.head + "\n^" + f.base + "\n"
	first := f.git("rev-parse", f.base+"~")
	tampered := bytes.Clone(bundle)
	tampered[len(tampered)-30] ^= 1

	unchanged := f.untouched()
	for _, c := range []struct {
		name       string
		bundle     []byte
		base, head string
		status     int
		code       string
		field      string
	}{
		{"merge commit", plain(f.base, merge), f.base, merge, 422, "NON_LINEAR_HISTORY", ""},
		{"empty range", plain(f.base, f.base), f.base, f.base, 422, "EMPTY_RANGE", ""},
		{"extra ref", f.rawBundle("-"+f.base+"\n"+f.head+ref+f.head+" refs/heads/main\n", pack), f.base, f.head, 422, "EXTRA_REFS", ""},
		{"extra ref to another commit", f.rawBundle("-"+f.base+"\n"+f.head+ref+lfs+" refs/tags/x\n", pack), f.base, f.head, 422, "EXTRA_REFS", ""},
		{"second prerequisite", f.rawBundle("-"+f.base+"\n-"+first+"\n"+f.head+ref, pack), f.base, f.head, 422, "UNEXPECTED_PREREQUISITE", ""},
		{"other prerequisite", f.rawBundle("-"+first+"\n"+f.head+ref, pack), f.base, f.head, 422, "UNEXPECTED_PREREQUISITE", ""},
		{"no prerequisite", f.rawBundle(f.head+ref, f.head+"\n"), f.base, f.head, 422, "UNEXPECTED_PREREQUISITE", ""},
		{"unreferenced objects", f.rawBundle("-"+f.base+"\n"+f.head+ref, f.head+"\n"+f.secrets["private sibling"]+"\n^"+f.base+"\n"), f.base, f.head, 422, "UNEXPECTED_OBJECTS", ""},
		{"objects of the base", f.rawBundle("-"+f.base+"\n"+f.head+ref, f.head+"\n"), f.base, f.head, 422, "UNEXPECTED_OBJECTS", ""},
		{"base on another branch", plain(unapproved, onUnapproved), unapproved, onUnapproved, 422, "BASE_NOT_APPROVED", ""},
		{"unknown base", plain(f.chain[0], f.head), f.chain[0], f.head, 422, "BASE_NOT_APPROVED", ""},
		{".gitmodules", plain(f.base, modules), f.base, modules, 422, "UNSAFE_CONTENT", ""},
		{"submodule", plain(f.base, submodule), f.base, submodule, 422, "UNSAFE_CONTENT", ""},
		{"LFS pointer", plain(f.base, lfs), f.base, lfs, 422, "UNSAFE_CONTENT", ""},
		{"commits", plain(f.base, long), f.base, long, 413, "LIMIT_EXCEEDED", "commit_shas"},
		{"objects", plain(f.base, many), f.base, many, 413, "LIMIT_EXCEEDED", "object_count"},
		{"decompressed size", plain(f.base, huge), f.base, huge, 413, "LIMIT_EXCEEDED", "decompressed_bytes"},
		{"wire size", make([]byte, 32<<20+1), f.base, f.head, 413, "LIMIT_EXCEEDED", "bundle_size_bytes"},
		{"broken pack", tampered, f.base, f.head, 400, "INVALID_REQUEST", "bundle"},
	} {
		a := f.upload("app", f.vouchFor(c.name, c.bundle, c.base, c.head, nil), c.bundle)
		f.expect(c.name, a, c.status, c.code)
		if a.str("field") != c.field {
			t.Errorf("%s: field %q, want %q", c.name, a.str("field"), c.field)
		}
		unchanged(c.name)
	}
	// An approved base doesn't help if the caller names a branch that isn't.
	req := f.vouchFor("named branch", bundle, f.base, f.head, nil)
	req["approved_base_ref"] = "refs/heads/feat/unapproved"
	f.expect("base on a branch that isn't approved", f.upload("app", req, bundle), 422, "BASE_NOT_APPROVED")
	unchanged("base on a branch that isn't approved")

	// The digest is of the bytes, of the request and of what the source says.
	honest := importRequest("digest", good.body)
	f.expect("tampered bytes", f.upload("app", honest, tampered), 422, "DIGEST_MISMATCH")
	unchanged("tampered bytes")
	honest["expected_bundle_sha256"] = hexSum(tampered)
	f.expect("tampered bytes with their own digest", f.upload("app", honest, tampered), 422, "DIGEST_MISMATCH")
	unchanged("tampered bytes with their own digest")
	f.expect("tampered digest", f.upload("app", honest, bundle), 422, "DIGEST_MISMATCH")
	unchanged("tampered digest")
	req = f.vouchFor("other commits", bundle, f.base, f.head, map[string]any{"commit_shas": []string{f.head}})
	f.expect("other commits than offered", f.upload("app", req, bundle), 422, "SOURCE_MISMATCH")
	unchanged("other commits than offered")

	// The source refuses to make such offers in the first place.
	pushAs(t, f.source, f.work, "root", "app", "modules", "submodule", "lfs", "long")
	for _, c := range []struct {
		name, head, code string
		status           int
	}{
		{"merge", merge, "NON_LINEAR_HISTORY", 422},
		{"empty", f.base, "EMPTY_RANGE", 422},
		{"modules", modules, "UNSAFE_CONTENT", 422},
		{"submodule", submodule, "UNSAFE_CONTENT", 422},
		{"lfs", lfs, "UNSAFE_CONTENT", 422},
		{"long", long, "LIMIT_EXCEEDED", 413},
	} {
		f.expect("offer of "+c.name, f.as(f.source, "offerer", "POST", "/api/v1/repos/app/revision-offers", f.offerRequest(c.name, map[string]any{"head_sha": c.head})), c.status, c.code)
	}

	// The same way in works for the real thing.
	if a := f.upload("app", importRequest("good", good.body), bundle); a.status != http.StatusCreated {
		t.Errorf("import of the good bundle = %d %s", a.status, a.raw)
	}
}

// An import is invisible and has no effects. Only a promotion shows it, on a branch that
// isn't a main one, and from there on it is reviewed like any other branch.
func TestRevisionTransferQuarantineAndPromotion(t *testing.T) {
	t.Parallel()
	upstream := filepath.Join(t.TempDir(), "upstream.git")
	if out, err := runGitE2E(t, t.TempDir(), nil, "init", "-q", "--bare", "-b", "main", upstream); err != nil {
		t.Fatal(out)
	}
	upstreamURL, upstreamCA, upstreamCalls := startE2EUpstreamServer(t, upstream, "")
	// The mirror syncs by itself, but not by the clock while this test counts the calls.
	f := newForts(t, "COMBINE_JOBS_UPSTREAM_SYNC=@every 1000h", "COMBINE_UPSTREAM_ALLOWED_HOSTS=127.0.0.1", "COMBINE_UPSTREAM_ALLOW_PRIVATE=true", "COMBINE_UPSTREAM_CA_CERT="+upstreamCA)
	f.git("push", "-q", upstream, "main")
	root := f.target.APIClient(t, "root")
	if a := f.as(f.target, "root", "PATCH", "/api/v1/repos/app/upstream", map[string]any{
		"upstream_url": upstreamURL, "sync_mode": "auto", "allow_trunk_push": true, "public_branches": []string{"main", "release/*"},
	}); a.status != http.StatusOK {
		t.Fatalf("set upstream = %d %s", a.status, a.raw)
	}
	// Nothing is ever at this address (RFC 6666), so each delivery fails and is recorded.
	hook := root.CreateWebhook(t, "app", "http://[100::1]:9/hook", []string{"push", "branch_tag_create", "pull_request_opened"})
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

	// Git runs this hook for each change of a ref, unless the caller turned hooks off.
	ran := filepath.Join(t.TempDir(), "ran")
	if err := os.WriteFile(filepath.Join(f.appDir(), "hooks", "reference-transaction"), []byte("#!/bin/sh\necho \"$1\" >>'"+ran+"'\n"), 0o755); err != nil { //nolint:gosec // Git runs it
		t.Fatal(err)
	}

	offer := f.offer("k", nil)
	bundle := f.download(offer)
	before, calls := f.served(), len(upstreamCalls())
	receipt := f.upload("app", importRequest("i", offer.body), bundle)
	if receipt.status != http.StatusCreated || receipt.str("head_sha") != f.head || receipt.str("base_sha") != f.base || receipt.str("offer_id") != offer.str("offer_id") {
		t.Fatalf("import = %d %s", receipt.status, receipt.raw)
	}
	id := receipt.str("import_id")

	quiet := func(when string) {
		t.Helper()
		if n := len(upstreamCalls()); n != calls {
			t.Errorf("%s: %d calls to the upstream", when, n-calls)
		}
		if _, err := os.Stat(ran); !os.IsNotExist(err) {
			t.Errorf("%s: a Git hook ran, %v", when, err)
		}
		if prs := root.ListPullRequests(t, "app"); len(prs) != 0 {
			t.Errorf("%s: pull requests %v", when, prs)
		}
		if tip, err := runGitE2E(t, f.appDir(), nil, "rev-parse", "refs/heads/main"); err != nil || tip != f.base {
			t.Errorf("%s: main is at %s, %v", when, tip, err)
		}
	}
	isolated := func(when string) {
		t.Helper()
		if f.served() != before {
			t.Errorf("%s: a served repository changed", when)
		}
		if q := f.quarantined(); len(q) != 1 || filepath.Base(q[0]) != id+".git" {
			t.Errorf("%s: quarantine has %v", when, q)
		}
		f.hidden(when)
		quiet(when)
	}
	isolated("after the import")
	// Not even if the repository itself allows every ID, on top of what the server sets.
	if out, err := runGitE2E(t, f.appDir(), nil, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		t.Fatal(out)
	}
	before = f.served()
	f.hidden("with allowAnySHA1InWant")
	f.target.Restart(t)
	isolated("after a restart")

	promote := func(user, branch string) answer {
		t.Helper()
		return f.as(f.target, user, "POST", "/api/v1/repos/app/revision-imports/"+id+"/promote", map[string]any{"target_branch": branch, "expected_head_sha": f.head})
	}
	for _, branch := range []string{"main", "master", "release/1"} {
		f.expect("promotion to "+branch, promote("promoter", branch), http.StatusForbidden, "TRUNK_FORBIDDEN")
	}
	f.expect("promotion to a full ref", promote("promoter", "refs/heads/main"), http.StatusBadRequest, "INVALID_REQUEST")
	for _, user := range []string{"importer", "root"} {
		f.expect("promotion by "+user, promote(user, "review/x"), http.StatusForbidden, "PERMISSION_DENIED")
	}
	isolated("after refused promotions")

	done := promote("promoter", "review/fort-a")
	if done.status != http.StatusOK {
		t.Fatalf("promote = %d %s", done.status, done.raw)
	}
	quiet("after the promotion")
	promoted := f.served()
	again := func() answer { t.Helper(); return promote("promoter", "review/fort-a") }
	if a := again(); a.status != http.StatusOK || !bytes.Equal(a.raw, done.raw) {
		t.Errorf("promotion replay = %d %s, want %s", a.status, a.raw, done.raw)
	}
	quiet("after promotion replay")
	f.recheck("promotion replay", "promoter", done, again)
	quiet("after promotion replays without the right")
	if f.served() != promoted {
		t.Error("a promotion replay changed a served repository")
	}
	refs, err := runGitE2E(t, f.appDir(), nil, "for-each-ref", "--format=%(refname) %(objectname)")
	if want := "refs/heads/main " + f.base + "\nrefs/heads/review/fort-a " + f.head; err != nil || refs != want {
		t.Errorf("refs after the promotion:\n%s\nwant\n%s", refs, want)
	}
	if a := f.as(f.target, "reader", "GET", "/api/v1/repos/app/commits/"+f.head, nil); a.status != http.StatusOK {
		t.Errorf("the promoted commit = %d %s", a.status, a.raw)
	}
	if out, err := f.fetch("reader", "review/fort-a"); err != nil {
		t.Errorf("fetch of the review branch: %v\n%s", err, out)
	}
	f.expect("promotion to a second branch", promote("promoter", "review/more"), http.StatusConflict, "ALREADY_PROMOTED")

	pr := root.CreatePullRequest(t, "app", "From Fort A", "", "review/fort-a", "main")
	number, err := strconv.Atoi(fmt.Sprint(pr["number"]))
	if err != nil {
		t.Fatalf("pull request = %v", pr)
	}
	if diff := root.GetPullRequestDiff(t, "app", number); !strings.Contains(diff, "feature/a") {
		t.Errorf("diff of the pull request = %q", diff)
	}
	root.SubmitReview(t, "app", number, "commented", "looks right", nil)

	// The detectors work: the pull request is the only event there ever was, a sync is seen by
	// the upstream, and a push runs the hook.
	redeliver := fmt.Sprintf("/api/v1/repos/app/webhooks/%v/deliveries/redeliver?failed=true&since=%s", hook["id"], since)
	var a answer
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if a = f.as(f.target, "root", "POST", redeliver, nil); a.status != http.StatusOK || fmt.Sprint(a.body["failed"]) != "0" && a.body["failed"] != nil {
			break
		}
	}
	if fmt.Sprint(a.body["failed"]) != "1" {
		t.Errorf("webhook deliveries = %d %s, want only that of the pull request", a.status, a.raw)
	}
	f.as(f.target, "root", "POST", "/api/v1/repos/app/sync", map[string]any{})
	if len(upstreamCalls()) == calls {
		t.Error("a sync doesn't reach the upstream")
	}
	pushAs(t, f.target, f.work, "root", "app", f.base+":refs/heads/pushed")
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("a push doesn't run the hook: %v", err)
	}
}

// Calls at the same time and calls that are repeated make one import.
func TestRevisionTransferRetries(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	offer := f.offer("k", nil)
	bundle := f.download(offer)
	// On PostgreSQL, first sign-ins of the same new user at the same time can fail with 403.
	// That is about identities, not imports, so this one is known before.
	f.imports()
	const calls = 12
	answers, errs := make([]answer, calls), make([]error, calls)
	var wg sync.WaitGroup
	for n := range calls {
		wg.Go(func() { // most have the same key
			answers[n], errs[n] = f.tryImport("importer", "app", importRequest(fmt.Sprint("i", max(0, n-8)), offer.body), bundle)
		})
	}
	wg.Wait()
	created := 0
	for n, a := range answers {
		if errs[n] != nil || a.status != http.StatusOK && a.status != http.StatusCreated || !bytes.Equal(a.raw, answers[0].raw) {
			t.Errorf("call %d = %d %s, %v; the first %s", n, a.status, a.raw, errs[n], answers[0].raw)
		}
		if a.status == http.StatusCreated {
			created++
		}
	}
	once := func(when string) {
		t.Helper()
		if q, list := f.quarantined(), f.imports(); len(q) != 1 || len(list) != 1 {
			t.Fatalf("%s: quarantine %v, receipts %v", when, q, list)
		}
		refs, err := runGitE2E(t, f.quarantined()[0], nil, "for-each-ref", "--format=%(refname) %(objectname)")
		if want := answers[0].str("quarantine_ref") + " " + f.head; err != nil || refs != want {
			t.Errorf("%s: quarantine refs %q, want %q", when, refs, want)
		}
	}
	if created != 1 {
		t.Errorf("%d calls made an import", created)
	}
	once("after calls at the same time")

	other := bytes.Clone(bundle)
	other[len(other)-1] ^= 1
	for _, key := range []string{"i0", "new key"} {
		req := importRequest(key, offer.body)
		req["expected_bundle_sha256"] = hexSum(other)
		a := f.upload("app", req, other)
		f.expect("other bytes with "+key, a, http.StatusConflict, "CONFLICT")
		if a.str("existing_import_id") != answers[0].str("import_id") {
			t.Errorf("the conflict is with %q", a.str("existing_import_id"))
		}
	}
	once("after conflicts")

	// A key that only ever repeated an import (B after A) belongs to that request too. The
	// other offer is of a revision that isn't here yet, so only the key can be the conflict.
	replay := func() answer { t.Helper(); return f.upload("app", importRequest("B", offer.body), bundle) }
	if a := replay(); a.status != http.StatusOK || !bytes.Equal(a.raw, answers[0].raw) {
		t.Errorf("replay with the key B = %d %s", a.status, a.raw)
	}
	shorter := f.offer("shorter", map[string]any{"head_sha": f.chain[1]})
	shorterBundle := f.download(shorter)
	a := f.upload("app", importRequest("B", shorter.body), shorterBundle)
	f.expect("another offer with the key B", a, http.StatusConflict, "CONFLICT")
	if a.str("existing_import_id") != answers[0].str("import_id") {
		t.Errorf("the conflict of the key B is with %q", a.str("existing_import_id"))
	}
	once("after another offer with the key B")

	f.recheck("import replay", "importer", answers[0], replay)
	once("after replays without the right")

	// A receipt stays an answer when the source is gone.
	f.source.Kill(t)
	if a := f.upload("app", importRequest("i0", offer.body), bundle); a.status != http.StatusOK || !bytes.Equal(a.raw, answers[0].raw) {
		t.Errorf("replay without the source = %d %s", a.status, a.raw)
	}
	f.source.Start(t)

	// The other offer was fine, but for the key.
	if a := f.upload("app", importRequest("C", shorter.body), shorterBundle); a.status != http.StatusCreated || a.str("head_sha") != f.chain[1] {
		t.Errorf("import of the other offer with a new key = %d %s", a.status, a.raw)
	}
	if log := f.target.Log(t); strings.Contains(log, "revision transfer") && strings.Contains(log, "status=500") {
		t.Errorf("an import failed in the target:\n%s", log)
	}
}

// The target dies after the quarantine ref was written and before the receipt was saved.
func TestRevisionTransferCrash(t *testing.T) {
	t.Parallel()
	f := newForts(t)
	offer := f.offer("k", nil)
	bundle := f.download(offer)
	before := f.served()
	waitFor := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(2 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: not in time, log:\n%s", what, f.target.Log(t))
			}
		}
	}

	// The end of the upload waits until the caller is signed in, which writes to the
	// database too, and the receipt can't be saved any more.
	req, err := f.importCall("importer", "app", importRequest("i", offer.body), bundle)
	if err != nil {
		t.Fatal(err)
	}
	call, err := httputil.DumpRequestOut(req, true)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", f.target.HTTPAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write(call[:len(call)-10]); err != nil {
		t.Fatal(err)
	}
	waitFor("upload", func() bool {
		running, _ := os.ReadDir(filepath.Join(f.target.DataDir, "transfers", "tmp"))
		return len(running) == 1
	})
	release := f.target.HoldImportReceipts(t)
	defer func() { release() }()
	if _, err := conn.Write(call[len(call)-10:]); err != nil {
		t.Fatal(err)
	}
	waitFor("quarantine", func() bool { return len(f.quarantined()) == 1 })
	f.target.Kill(t)
	release()
	release = func() {}
	if said, _ := io.ReadAll(conn); len(said) != 0 {
		t.Fatalf("the import was answered before the crash: %s", said)
	}
	left := f.quarantined()
	if len(left) != 1 {
		t.Fatalf("the crash left %v", left)
	}
	orphan := strings.TrimSuffix(filepath.Base(left[0]), ".git")
	if refs, err := runGitE2E(t, left[0], nil, "for-each-ref", "--format=%(objectname)"); err != nil || refs != f.head {
		t.Fatalf("the quarantine ref wasn't written: %q, %v", refs, err)
	}

	f.target.Start(t)
	if list := f.imports(); len(list) != 0 {
		t.Errorf("receipts after the crash: %v", list)
	}
	f.expect("the import that was cut off", f.as(f.target, "importer", "GET", "/api/v1/repos/app/revision-imports/"+orphan, nil), http.StatusNotFound, "IMPORT_NOT_FOUND")
	f.expect("its promotion", f.as(f.target, "promoter", "POST", "/api/v1/repos/app/revision-imports/"+orphan+"/promote",
		map[string]any{"target_branch": "review/x", "expected_head_sha": f.head}), http.StatusNotFound, "IMPORT_NOT_FOUND")
	f.hidden("after the crash")

	a := f.upload("app", importRequest("i", offer.body), bundle)
	if a.status != http.StatusCreated || a.str("import_id") == orphan {
		t.Fatalf("retry = %d %s", a.status, a.raw)
	}
	id := a.str("import_id")
	if q, list := f.quarantined(), f.imports(); len(q) != 1 || filepath.Base(q[0]) != id+".git" || len(list) != 1 {
		t.Errorf("after the retry: quarantine %v, receipts %v", q, list)
	}
	if again := f.upload("app", importRequest("i", offer.body), bundle); again.status != http.StatusOK || !bytes.Equal(again.raw, a.raw) {
		t.Errorf("replay = %d %s", again.status, again.raw)
	}
	if f.served() != before {
		t.Error("the crash or the retry changed a served repository")
	}
	f.hidden("after the retry")

	// What came back is whole.
	if p := f.as(f.target, "promoter", "POST", "/api/v1/repos/app/revision-imports/"+id+"/promote", map[string]any{"target_branch": "review/x", "expected_head_sha": f.head}); p.status != http.StatusOK {
		t.Fatalf("promote = %d %s", p.status, p.raw)
	}
	if out, err := runGitE2E(t, f.appDir(), nil, "fsck", "--strict", "--full"); err != nil {
		t.Errorf("fsck: %v\n%s", err, out)
	}
	if out, err := f.fetch("reader", "review/x"); err != nil {
		t.Errorf("fetch of the review branch: %v\n%s", err, out)
	}
}
