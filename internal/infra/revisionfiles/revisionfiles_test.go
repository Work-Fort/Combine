package revisionfiles

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fort has a served repository "app" and a work tree to make commits in.
type fort struct {
	*testing.T
	files Files
	work  string
}

func newFort(t *testing.T) *fort {
	t.Helper()
	f := &fort{T: t, work: t.TempDir()}
	data := t.TempDir()
	f.files = Files{DataPath: data, RepoDir: func(name string) string { return filepath.Join(data, "repos", name+".git") }}
	f.git("init", "-q", "-b", "main")
	return f
}

func gitIn(t *testing.T, dir string, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f *fort) git(args ...string) string {
	f.Helper()
	out, err := gitIn(f.T, f.work, "", args...)
	if err != nil {
		f.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

func (f *fort) commit(files map[string]string) string {
	f.Helper()
	for name, content := range files {
		path := filepath.Join(f.work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			f.Fatal(err)
		}
	}
	f.git("add", "-A")
	f.git("commit", "-q", "--allow-empty", "-m", "c")
	return f.git("rev-parse", "HEAD")
}

func (f *fort) app() string { return f.files.RepoDir("app") }

// publish makes "app" a mirror of the work tree.
func (f *fort) publish() {
	f.Helper()
	if err := os.MkdirAll(filepath.Dir(f.app()), 0o755); err != nil {
		f.Fatal(err)
	}
	f.git("clone", "-q", "--bare", f.work, f.app())
}

func (f *fort) refused(what string, err error, reason domain.TransferReason, field string) {
	f.Helper()
	var refusal *domain.TransferError
	if !errors.As(err, &refusal) || refusal.Reason != reason || refusal.Field != field {
		f.Errorf("%s: %v, want %s %s", what, err, reason, field)
	}
}

var limits = domain.DefaultTransferLimits()

func (f *fort) receive(bundle []byte) *domain.ReceivedBundle {
	f.Helper()
	b, err := f.files.Receive(f.Context(), bytes.NewReader(bundle), limits.BundleBytes)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = f.files.Discard(b) })
	return b
}

func (f *fort) offered(id string) []byte {
	f.Helper()
	r, err := f.files.OpenOffer(id)
	if err != nil {
		f.Fatal(err)
	}
	defer r.Close() //nolint:errcheck
	b, err := io.ReadAll(r)
	if err != nil {
		f.Fatal(err)
	}
	return b
}

// manyLines makes a file that Git stores as a small change of its last version.
func manyLines(last string) string { return strings.Repeat("a line that is the same\n", 400) + last }

// A bundle goes from one Fort to another one that only has the base, stays invisible there
// until it is promoted, and then only adds a branch.
func TestTransfer(t *testing.T) {
	src, dst := newFort(t), newFort(t)
	src.commit(map[string]string{"old": "first version", "big": manyLines("1")})
	base := src.commit(map[string]string{"old": "second version", "sub/a": "a"})
	src.publish()
	dst.git("fetch", "-q", src.app(), "main")
	dst.git("reset", "-q", "--hard", "FETCH_HEAD")
	dst.publish()
	// This restores a file, which only the history of base has, and changes a large one.
	src.commit(map[string]string{"old": "first version", "big": manyLines("2")})
	head := src.commit(map[string]string{"sub/b": "b"})
	src.git("push", "-q", src.app(), "main:refs/heads/topic")

	made, err := src.files.MakeOffer(t.Context(), "app", "rof_1", base, head, limits)
	if err != nil {
		t.Fatal(err)
	}
	// 2 commits, 2 trees, big, and then tree and b of sub.
	if len(made.Commits) != 2 || made.ObjectCount != 7 || made.Commits[1].SHA != head || made.Commits[1].Tree != src.git("rev-parse", "HEAD^{tree}") {
		t.Errorf("offer = %+v", made)
	}
	bundle := src.offered("rof_1")
	if int64(len(bundle)) != made.Size || !bytes.HasPrefix(bundle, []byte("# v2 git bundle\n-"+base)) || !bytes.Contains(bundle, []byte("\n"+head+" refs/workfort/offer\n\n")) {
		t.Errorf("bundle of %d bytes: %.200q", len(bundle), bundle)
	}
	if len(bundle) > 2000 {
		t.Errorf("the pack isn't thin: %d bytes", len(bundle))
	}

	b := dst.receive(bundle)
	found, err := dst.files.Inspect(t.Context(), "app", b, base, head, limits)
	if err != nil {
		t.Fatal(err)
	}
	if found.ObjectCount != made.ObjectCount || found.DecompressedBytes != made.DecompressedBytes || b.SHA256 != made.SHA256 || found.Commits[1].Tree != made.Commits[1].Tree {
		t.Errorf("found %+v, offered %+v", found, made)
	}
	if err := dst.files.Quarantine(t.Context(), b, 7, "rim_1", head); err != nil {
		t.Fatal(err)
	}
	if ids, err := dst.files.QuarantinedIDs(7); err != nil || len(ids) != 1 || ids[0] != "rim_1" {
		t.Errorf("quarantined %v, %v", ids, err)
	}

	// Nothing that Combine serves knows of it.
	client := t.TempDir()
	if out, err := gitIn(t, client, "", "init", "-q", "."); err != nil {
		t.Fatal(out)
	}
	if out, err := gitIn(t, dst.app(), "", "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		t.Fatal(out)
	}
	before, _ := gitIn(t, dst.app(), "", "for-each-ref")
	objects, _ := gitIn(t, src.app(), "", "rev-list", "--objects", "--no-object-names", head, "^"+base)
	for _, id := range strings.Fields(objects) {
		if out, err := gitIn(t, client, "", "fetch", "-q", dst.app(), id); err == nil && id != src.git("rev-parse", base+"~:old") {
			t.Errorf("fetched %s before the promotion: %s", id, out)
		}
	}
	for _, args := range [][]string{{"cat-file", "-e", head}, {"diff", base, head}, {"log", head}} {
		if _, err := gitIn(t, dst.app(), "", args...); err == nil {
			t.Errorf("git %v works before the promotion", args)
		}
	}

	// No hook runs, and only the one branch appears.
	ran := filepath.Join(t.TempDir(), "ran")
	for _, hook := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction"} {
		if err := os.MkdirAll(filepath.Join(dst.app(), "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst.app(), "hooks", hook), []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // again after a cut-off call
		if err := dst.files.PromoteImport(t.Context(), 7, "rim_1", "app", "review/x", head); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a hook ran")
	}
	after, _ := gitIn(t, dst.app(), "", "for-each-ref")
	if want := before + "\n" + head + " commit\trefs/heads/review/x"; after != want {
		t.Errorf("refs\n%s\nwant\n%s", after, want)
	}
	if out, err := gitIn(t, client, "", "fetch", "-q", dst.app(), "review/x"); err != nil {
		t.Errorf("fetch after the promotion: %s", out)
	}
	if out, err := gitIn(t, dst.app(), "", "fsck", "--strict"); err != nil {
		t.Errorf("fsck: %s", out)
	}
	if keep, _ := filepath.Glob(filepath.Join(dst.app(), "objects", "pack", "*.keep")); len(keep) != 0 {
		t.Errorf("left %v", keep)
	}
	for _, branch := range []string{"main", "review"} { // another commit, and a name that can't be
		if err := dst.files.PromoteImport(t.Context(), 7, "rim_1", "app", branch, head); !errors.Is(err, domain.ErrRefConflict) {
			t.Errorf("promote to %s: %v", branch, err)
		}
	}

	if err := src.files.RemoveOffer("rof_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.files.OpenOffer("rof_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("removed offer: %v", err)
	}
	if err := dst.files.RemoveQuarantined(7, "rim_1"); err != nil {
		t.Fatal(err)
	}
	if ids, err := dst.files.QuarantinedIDs(7); err != nil || len(ids) != 0 {
		t.Errorf("left %v, %v", ids, err)
	}
}

// rawBundle makes a bundle with Git's own means, so that it can break the rules.
func (f *fort) rawBundle(header string, revs string) []byte {
	f.Helper()
	cmd := exec.CommandContext(f.Context(), "git", "-C", f.work, "pack-objects", "--revs", "--stdout", "-q", "--thin")
	cmd.Stdin = strings.NewReader(revs)
	pack, err := cmd.Output()
	if err != nil {
		f.Fatal(err)
	}
	return append([]byte("# v2 git bundle\n"+header+"\n"), pack...)
}

// Both sides refuse what isn't one safe chain. A bundle can't get around it, whoever made it.
func TestTransferRefusals(t *testing.T) {
	f := newFort(t)
	root := f.commit(map[string]string{"a": "1"})
	base := f.commit(map[string]string{"a": "2"})
	on := func(branch string, fn func()) string {
		f.git("checkout", "-q", "-B", branch, base)
		fn()
		return f.git("rev-parse", "HEAD")
	}
	good := on("good", func() { f.commit(map[string]string{"b": "good 1"}); f.commit(map[string]string{"b": "good 2"}) })
	merge := on("merge", func() {
		f.commit(map[string]string{"c": "side"})
		f.git("merge", "-q", "-m", "m", "good")
	})
	modules := on("modules", func() {
		f.commit(map[string]string{"sub/.gitmodules": "x"})
		f.git("rm", "-q", "-r", "sub")
		f.commit(nil)
	})
	link := on("link", func() {
		f.git("update-index", "--add", "--cacheinfo", "160000,"+root+",vendor")
		f.git("commit", "-q", "-m", "link")
	})
	f.git("reset", "-q", "--hard")
	lfs := on("lfs", func() {
		f.commit(map[string]string{"x.bin": "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("a", 64) + "\nsize 5\n"})
	})
	f.git("checkout", "-q", "--orphan", "alone")
	alone := f.commit(map[string]string{"z": "alone"})
	f.git("checkout", "-q", "-f", "good")
	f.git("tag", "-a", "-m", "t", "note", good)
	tag := f.git("rev-parse", "note")
	f.publish()
	f.git("branch", "-f", "main", base)

	small := func(change func(*domain.TransferLimits)) domain.TransferLimits {
		l := limits
		change(&l)
		return l
	}
	for _, c := range []struct {
		name, base, head string
		lim              domain.TransferLimits
		reason           domain.TransferReason
		field            string
		// onlyOffer is set if a bundle of it can't be made at all.
		onlyOffer bool
	}{
		{"merge", base, merge, limits, domain.TransferNonLinearHistory, "", false},
		{"unrelated", base, alone, limits, domain.TransferNonLinearHistory, "", false},
		{"backwards", good, base, limits, domain.TransferEmptyRange, "", true},
		{"tag as head", base, tag, limits, domain.TransferInvalidRequest, "head_sha", true},
		{"tree as base", f.git("rev-parse", base+"^{tree}"), good, limits, domain.TransferInvalidRequest, "base_sha", true},
		{"unknown head", base, strings.Repeat("1", 40), limits, domain.TransferInvalidRequest, "head_sha", true},
		{".gitmodules in the middle", base, modules, limits, domain.TransferUnsafeContent, "", false},
		{"submodule", base, link, limits, domain.TransferUnsafeContent, "", false},
		{"LFS pointer", base, lfs, limits, domain.TransferUnsafeContent, "", false},
		{"commits", base, good, small(func(l *domain.TransferLimits) { l.Commits = 1 }), domain.TransferLimitExceeded, "commit_shas", false},
		{"objects", base, good, small(func(l *domain.TransferLimits) { l.Objects = 5 }), domain.TransferLimitExceeded, "object_count", false},
		{"decompressed", base, good, small(func(l *domain.TransferLimits) { l.DecompressedBytes = 50 }), domain.TransferLimitExceeded, "decompressed_bytes", false},
		{"time", base, good, small(func(l *domain.TransferLimits) { l.Verification = time.Nanosecond }), domain.TransferLimitExceeded, "verification_time", false},
		{"size", base, good, small(func(l *domain.TransferLimits) { l.BundleBytes = 100 }), domain.TransferLimitExceeded, "bundle_size_bytes", true},
	} {
		_, err := f.files.MakeOffer(t.Context(), "app", "rof_x", c.base, c.head, c.lim)
		f.refused("offer "+c.name, err, c.reason, c.field)
		if _, err := f.files.OpenOffer("rof_x"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s left a bundle: %v", c.name, err)
		}
		if c.onlyOffer {
			continue
		}
		b := f.receive(f.rawBundle("-"+c.base+"\n"+c.head+" refs/workfort/offer\n", c.head+"\n^"+c.base+"\n"))
		_, err = f.files.Inspect(t.Context(), "app", b, c.base, c.head, c.lim)
		f.refused("import "+c.name, err, c.reason, c.field)
	}
	if left, err := os.ReadDir(f.files.offersDir()); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}

	one := " refs/workfort/offer\n"
	pack := good + "\n^" + base + "\n"
	whole := f.rawBundle("-"+base+"\n"+good+one, pack)
	broken := bytes.Clone(whole)
	broken[len(broken)-30] ^= 1
	for _, c := range []struct {
		name   string
		bundle []byte
		reason domain.TransferReason
		field  string
	}{
		{"two refs", f.rawBundle("-"+base+"\n"+good+one+good+" refs/heads/x\n", pack), domain.TransferExtraRefs, ""},
		{"no ref", f.rawBundle("-"+base+"\n", pack), domain.TransferExtraRefs, ""},
		{"another ref", f.rawBundle("-"+base+"\n"+merge+one, pack), domain.TransferExtraRefs, ""},
		{"no prerequisite", f.rawBundle(good+one, good+"\n"), domain.TransferUnexpectedPrerequisite, ""},
		{"two prerequisites", f.rawBundle("-"+base+"\n-"+root+"\n"+good+one, pack), domain.TransferUnexpectedPrerequisite, ""},
		{"another prerequisite", f.rawBundle("-"+root+"\n"+good+one, pack), domain.TransferUnexpectedPrerequisite, ""},
		{"more objects", f.rawBundle("-"+base+"\n"+good+one, good+"\n"+lfs+"\n^"+base+"\n"), domain.TransferUnexpectedObjects, ""},
		{"objects of the base", f.rawBundle("-"+base+"\n"+good+one, good+"\n"), domain.TransferUnexpectedObjects, ""},
		{"a commit missing", f.rawBundle("-"+base+"\n"+good+one, good+"\n^"+good+"~\n"), domain.TransferNonLinearHistory, ""},
		{"broken pack", broken, domain.TransferInvalidRequest, "bundle"},
		{"cut off", whole[:len(whole)-10], domain.TransferInvalidRequest, "bundle"},
		{"more bytes", append(bytes.Clone(whole), "more"...), domain.TransferInvalidRequest, "bundle"},
		{"no bundle", []byte("hello"), domain.TransferInvalidRequest, "bundle"},
		{"empty", nil, domain.TransferInvalidRequest, "bundle"},
	} {
		_, err := f.files.Inspect(t.Context(), "app", f.receive(c.bundle), base, good, limits)
		var refusal *domain.TransferError
		if !errors.As(err, &refusal) || refusal.Reason != c.reason || refusal.Field != c.field {
			t.Errorf("%s: %v, want %s %s", c.name, err, c.reason, c.field)
		}
	}
	if _, err := f.files.Inspect(t.Context(), "app", f.receive(whole), base, good, limits); err != nil {
		t.Errorf("a good bundle: %v", err)
	}
	if _, err := f.files.Receive(t.Context(), bytes.NewReader(whole), 100); err == nil {
		t.Error("received more than allowed")
	} else {
		f.refused("upload", err, domain.TransferLimitExceeded, "bundle_size_bytes")
	}
	if err := f.files.Clean(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.files.tmpDir()); !os.IsNotExist(err) {
		t.Errorf("Clean left something: %v", err)
	}
	if _, err := f.files.OpenOffer("../x"); err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a path as ID: %v", err)
	}
}

func TestCommandEnvironment(t *testing.T) {
	for _, name := range []string{"COMBINE_TEST_SECRET_ENV", "AWS_SECRET_ACCESS_KEY", "DATABASE_URL", "GIT_DIR"} {
		t.Setenv(name, "leaked-value")
	}
	cmd := gitDir(t.TempDir()).command(t.Context(), "version")
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "leaked-value") {
		t.Errorf("git gets a secret:\n%s", env)
	}
	for _, want := range []string{"PATH=", "HOME=/nonexistent", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_REPLACE_OBJECTS=1"} {
		if !strings.Contains(env, want) {
			t.Errorf("git lacks %s:\n%s", want, env)
		}
	}
	if args := strings.Join(cmd.Args, " "); !strings.Contains(args, "-c core.hooksPath=/dev/null") {
		t.Errorf("git may run hooks: %s", args)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("git: %v: %s", err, out)
	}
}
