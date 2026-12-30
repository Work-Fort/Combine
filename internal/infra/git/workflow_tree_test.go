package git

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/githubworkflows"
)

const submoduleCommit = "1234567890123456789012345678901234567890"

func gitWithInput(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"--git-dir=" + dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=tester@example.com")
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("git %v: %v\n%s", args, err, exit.Stderr)
		}
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func newBareRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo.git")
	if _, err := Init(dir, true); err != nil {
		t.Fatal(err)
	}
	return dir
}

// commitFiles adds a commit with exactly these files to main, without a working tree.
// The content of a submodule is the ID of its commit.
func commitFiles(t *testing.T, dir string, files ...domain.WorkflowFile) string {
	t.Helper()
	var in strings.Builder
	in.WriteString("commit refs/heads/main\ncommitter Tester <tester@example.com> 1700000000 +0000\ndata 4\ntest\ndeleteall\n")
	for _, f := range files {
		if f.Mode == domain.GitModeSubmodule {
			fmt.Fprintf(&in, "M %s %s %s\n", f.Mode, f.Raw, f.Path)
			continue
		}
		fmt.Fprintf(&in, "M %s inline %s\ndata %d\n%s\n", f.Mode, f.Path, len(f.Raw), f.Raw)
	}
	gitWithInput(t, dir, in.String(), "fast-import", "--quiet", "--force")
	return gitWithInput(t, dir, "", "rev-parse", "refs/heads/main")
}

func treeFile(name, content string) domain.WorkflowFile {
	return domain.WorkflowFile{Path: name, Mode: domain.GitModeFile, Raw: []byte(content)}
}

func openTree(t *testing.T, dir, commit string) *WorkflowTree {
	t.Helper()
	tree, err := NewWorkflowTree(t.Context(), dir, commit)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// The order of a.txt and a differs between Git and List.
var treeFiles = []domain.WorkflowFile{
	treeFile("README.md", "hello\n"),
	treeFile("a.txt", "x"),
	treeFile("a/b/deep.txt", "deep"),
	treeFile("a/one", "1"),
	treeFile("bin.dat", "\x00\r\n\xff no newline"),
	treeFile("empty", ""),
	{Path: "link", Mode: domain.GitModeSymlink, Raw: []byte("README.md")},
	{Path: "linkdir", Mode: domain.GitModeSymlink, Raw: []byte("a")},
	{Path: "run.sh", Mode: domain.GitModeExecutable, Raw: []byte("#!/bin/sh\n")},
	{Path: "sub", Mode: domain.GitModeSubmodule, Raw: []byte(submoduleCommit)},
}

func TestWorkflowTreeEntriesAndLists(t *testing.T) {
	dir := newBareRepo(t)
	commit := commitFiles(t, dir, treeFiles...)
	tree := openTree(t, dir, commit)
	if tree.Commit() != commit {
		t.Errorf("Commit() = %s, want %s", tree.Commit(), commit)
	}
	for list, want := range map[string][]domain.WorkflowTreeEntry{
		"": {
			{Path: "README.md", Mode: 0o100644, Size: 6},
			{Path: "a", Mode: 0o040000},
			{Path: "a.txt", Mode: 0o100644, Size: 1},
			{Path: "bin.dat", Mode: 0o100644, Size: 15},
			{Path: "empty", Mode: 0o100644},
			{Path: "link", Mode: 0o120000, Size: 9},
			{Path: "linkdir", Mode: 0o120000, Size: 1},
			{Path: "run.sh", Mode: 0o100755, Size: 10},
			{Path: "sub", Mode: 0o160000},
		},
		"a":   {{Path: "a/b", Mode: 0o040000}, {Path: "a/one", Mode: 0o100644, Size: 1}},
		"a/b": {{Path: "a/b/deep.txt", Mode: 0o100644, Size: 4}},
	} {
		for _, limit := range []int{len(want), len(want) + 1} {
			got, err := tree.List(t.Context(), list, limit)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("List(%q, %d) = %v, %v, want %v", list, limit, got, err, want)
			}
		}
		for _, limit := range []int{len(want) - 1, 0, -1} {
			if got, err := tree.List(t.Context(), list, limit); !errors.Is(err, domain.ErrWorkflowLimit) || got != nil {
				t.Errorf("List(%q, %d) = %v, %v, want ErrWorkflowLimit", list, limit, got, err)
			}
		}
		for _, e := range want {
			if got, err := tree.Entry(t.Context(), e.Path); err != nil || got != e {
				t.Errorf("Entry(%q) = %v, %v, want %v", e.Path, got, err, e)
			}
		}
	}
	for _, name := range []string{"README.md", "link", "linkdir", "linkdir/b", "sub", "sub/x", "gone", "a/gone", "README.md/x"} {
		if got, err := tree.List(t.Context(), name, 100); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("List(%q) = %v, %v, want ErrFileNotFound", name, got, err)
		}
	}
}

func TestWorkflowTreeReadBlob(t *testing.T) {
	dir := newBareRepo(t)
	tree := openTree(t, dir, commitFiles(t, dir, treeFiles...))
	for _, f := range treeFiles {
		size := int64(len(f.Raw))
		got, err := tree.ReadBlob(t.Context(), f.Path, size)
		if !f.Mode.Regular() {
			if !errors.Is(err, domain.ErrFileNotFound) {
				t.Errorf("ReadBlob(%q) = %q, %v, want ErrFileNotFound", f.Path, got, err)
			}
			continue
		}
		if err != nil || !bytes.Equal(got, f.Raw) {
			t.Errorf("ReadBlob(%q) = %q, %v, want %q", f.Path, got, err, f.Raw)
		}
		if got, err := tree.ReadBlob(t.Context(), f.Path, size-1); !errors.Is(err, domain.ErrWorkflowLimit) || got != nil {
			t.Errorf("ReadBlob(%q) with a smaller limit = %q, %v, want ErrWorkflowLimit", f.Path, got, err)
		}
	}
	for _, name := range []string{"a", "gone", "linkdir/one", "sub/x", "README.md/x"} {
		if got, err := tree.ReadBlob(t.Context(), name, 100); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("ReadBlob(%q) = %q, %v, want ErrFileNotFound", name, got, err)
		}
	}
}

// A blob that is larger than a pipe holds.
func TestWorkflowTreeLargeBlob(t *testing.T) {
	dir := newBareRepo(t)
	const size = 5 << 20
	content := strings.Repeat("0123456789abcdef", size/16)
	tree := openTree(t, dir, commitFiles(t, dir, treeFile("big", content)))
	if got, err := tree.ReadBlob(t.Context(), "big", size); err != nil || string(got) != content {
		t.Errorf("got %d bytes, %v", len(got), err)
	}
	if got, err := tree.ReadBlob(t.Context(), "big", size-1); !errors.Is(err, domain.ErrWorkflowLimit) || got != nil {
		t.Errorf("got %d bytes, %v, want ErrWorkflowLimit", len(got), err)
	}
	// The second check holds too, if the size weren't checked first.
	err := tree.withObjects(t.Context(), func(o *objectReader) error {
		e, err := tree.find(o, "big")
		if err != nil {
			return err
		}
		_, err = o.blob(e.id, size-1)
		return err
	})
	if !errors.Is(err, domain.ErrWorkflowLimit) {
		t.Errorf("blob: %v, want ErrWorkflowLimit", err)
	}
}

func TestWorkflowTreeInvalidPaths(t *testing.T) {
	dir := newBareRepo(t)
	tree := openTree(t, dir, commitFiles(t, dir, treeFiles...))
	for _, name := range []string{
		"", "/", "/README.md", "a/", "a//one", ".", "./README.md", "a/.", "a/./one", "..", "../repo.git/HEAD", "a/..", "a/../README.md",
		"README.md\x00", "\x00", "a\\one", "..\\README.md", "a\\..\\README.md", "HEAD:README.md", "README.md\ninfo HEAD", strings.Repeat("x/", 200_000) + "x",
	} {
		if e, err := tree.Entry(t.Context(), name); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("Entry(%.40q) = %v, %v, want ErrFileNotFound", name, e, err)
		}
		if b, err := tree.ReadBlob(t.Context(), name, 100); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("ReadBlob(%.40q) = %q, %v, want ErrFileNotFound", name, b, err)
		}
		if name == "" {
			continue
		}
		if l, err := tree.List(t.Context(), name, 100); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("List(%.40q) = %v, %v, want ErrFileNotFound", name, l, err)
		}
	}
}

// commitRawTree commits a tree that git itself wouldn't write.
func commitRawTree(t *testing.T, dir string, entries ...rawEntry) string {
	t.Helper()
	var raw strings.Builder
	for _, e := range entries {
		id, err := hex.DecodeString(e.id)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&raw, "%o %s\x00%s", uint32(e.mode), e.name, id)
	}
	tree := gitWithInput(t, dir, raw.String(), "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
	return gitWithInput(t, dir, "", "commit-tree", "-m", "raw", tree)
}

func TestWorkflowTreeUnusualEntries(t *testing.T) {
	dir := newBareRepo(t)
	blob := gitWithInput(t, dir, "old", "hash-object", "-w", "--stdin")
	const strange = "wörld *?[x]\n:(top)\t"
	tree := openTree(t, dir, commitRawTree(t, dir, rawEntry{0o100664, "old.txt", blob}, rawEntry{0o100644, strange, blob}))
	want := []domain.WorkflowTreeEntry{{Path: "old.txt", Mode: 0o100664, Size: 3}, {Path: strange, Mode: 0o100644, Size: 3}}
	if got, err := tree.List(t.Context(), "", 2); err != nil || !slices.Equal(got, want) {
		t.Errorf("List = %v, %v, want %v", got, err, want)
	}
	for _, e := range want {
		if got, err := tree.Entry(t.Context(), e.Path); err != nil || got != e {
			t.Errorf("Entry(%q) = %v, %v, want %v", e.Path, got, err, e)
		}
		if got, err := tree.ReadBlob(t.Context(), e.Path, 3); err != nil || string(got) != "old" {
			t.Errorf("ReadBlob(%q) = %q, %v", e.Path, got, err)
		}
	}

	empty := openTree(t, dir, commitRawTree(t, dir))
	if got, err := empty.List(t.Context(), "", 0); err != nil || len(got) != 0 {
		t.Errorf("List of an empty commit = %v, %v", got, err)
	}

	// An object that should be there isn't reported as a missing file.
	broken := openTree(t, dir, commitRawTree(t, dir, rawEntry{0o100644, "file", submoduleCommit}))
	if _, err := broken.ReadBlob(t.Context(), "file", 10); err == nil || errors.Is(err, domain.ErrFileNotFound) {
		t.Errorf("ReadBlob of a missing object: %v", err)
	}
	if _, err := broken.List(t.Context(), "", 10); err == nil || errors.Is(err, domain.ErrFileNotFound) {
		t.Errorf("List with a missing object: %v", err)
	}
}

func TestNewWorkflowTreeRefusesOtherObjects(t *testing.T) {
	dir := newBareRepo(t)
	commit := commitFiles(t, dir, treeFiles[0])
	gitWithInput(t, dir, "", "tag", "-a", "-m", "v1", "v1", commit)
	for name, rev := range map[string]string{
		"tag":         gitWithInput(t, dir, "", "rev-parse", "refs/tags/v1"),
		"tree":        gitWithInput(t, dir, "", "rev-parse", commit+"^{tree}"),
		"blob":        gitWithInput(t, dir, "", "rev-parse", commit+":README.md"),
		"missing":     submoduleCommit,
		"empty":       "",
		"branch":      "main",
		"HEAD":        "HEAD",
		"short":       commit[:12],
		"upper case":  "ABCDEF" + commit[6:],
		"peeled":      commit + "^{commit}",
		"new line":    commit + "\n",
		"option":      "--batch-all-objects",
		"with a path": commit + ":README.md",
	} {
		if tree, err := NewWorkflowTree(t.Context(), dir, rev); !errors.Is(err, domain.ErrRevisionNotExist) || tree != nil {
			t.Errorf("%s: %v, want ErrRevisionNotExist", name, err)
		}
	}
}

func TestNewWorkflowTreeNeedsBareRepository(t *testing.T) {
	work := filepath.Join(t.TempDir(), "work")
	runGitTestCmd(t, filepath.Dir(work), "init", "-q", work)
	runGitTestCmd(t, work, "commit", "-q", "--allow-empty", "-m", "x")
	commit := runGitTestCmd(t, work, "rev-parse", "HEAD")
	for _, dir := range []string{filepath.Join(work, ".git"), work, t.TempDir(), filepath.Join(work, "gone")} {
		if _, err := NewWorkflowTree(t.Context(), dir, commit); !errors.Is(err, ErrNotAGitRepository) {
			t.Errorf("%s: %v, want ErrNotAGitRepository", dir, err)
		}
	}
}

// In a SHA-256 repository, the first 40 digits of an ID are only an abbreviation.
func TestNewWorkflowTreeSHA256(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo.git")
	runGitTestCmd(t, filepath.Dir(dir), "init", "-q", "--bare", "--object-format=sha256", dir)
	commit := commitFiles(t, dir, treeFiles[0])
	for _, id := range []string{commit, commit[:40]} {
		if _, err := NewWorkflowTree(t.Context(), dir, id); !errors.Is(err, domain.ErrRevisionNotExist) {
			t.Errorf("%s: %v, want ErrRevisionNotExist", id, err)
		}
	}
}

// Neither a later push, a replaced object nor the environment changes what is read.
func TestWorkflowTreeIsImmutable(t *testing.T) {
	dir := newBareRepo(t)
	first := commitFiles(t, dir, treeFile("f", "first"))
	tree := openTree(t, dir, first)
	second := commitFiles(t, dir, treeFile("f", "second"))
	gitWithInput(t, dir, "", "replace", first, second)
	gitWithInput(t, dir, "", "replace", first+":f", second+":f")
	other := newBareRepo(t)
	t.Setenv("GIT_DIR", other)
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(other, "objects"))
	t.Setenv("GIT_CONFIG_COUNT", "broken")
	for _, tree := range []*WorkflowTree{tree, openTree(t, dir, first)} {
		if got, err := tree.ReadBlob(t.Context(), "f", 100); err != nil || string(got) != "first" {
			t.Errorf("ReadBlob = %q, %v, want first", got, err)
		}
	}
}

// The process can hold credentials, so Git gets exactly these variables and no others.
func TestWorkflowTreeCommandEnvironment(t *testing.T) {
	t.Setenv("COMBINE_TEST_SENTINEL", "must-not-leak")
	t.Setenv("GIT_TRACE", "/tmp/trace")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	fixed := []string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_TERMINAL_PROMPT=0", "HOME=/nonexistent", "LC_ALL=C",
	}
	for _, args := range [][]string{{"rev-parse", "--is-bare-repository"}, {"cat-file", "--batch-command"}} {
		for _, searchPath := range []string{os.Getenv("PATH"), ""} {
			t.Run(fmt.Sprintf("%s/PATH=%t", args[0], searchPath != ""), func(t *testing.T) {
				t.Setenv("PATH", searchPath)
				cmd := workflowTreeCommand(t.Context(), "/r.git", args...)
				wantArgs := append([]string{"git", "--git-dir=/r.git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
				if !slices.Equal(cmd.Args, wantArgs) {
					t.Errorf("args %q, want %q", cmd.Args, wantArgs)
				}
				want := slices.Clone(fixed)
				if searchPath != "" {
					want = append(want, "PATH="+searchPath)
				}
				got := slices.Sorted(slices.Values(cmd.Env))
				if !slices.Equal(got, want) {
					t.Errorf("environment %q, want %q", got, want)
				}
			})
		}
	}
}

// Checks what the Git processes of checkBare and withObjects really receive.
func TestWorkflowTreeSubprocessEnvironment(t *testing.T) {
	repo := newBareRepo(t)
	commit := commitFiles(t, repo, treeFiles[0])
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := fmt.Sprintf("#!/bin/sh\n{ echo \"args: $*\"; env; } >> '%s'\nexec '%s' \"$@\"\n", log, git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("COMBINE_TEST_SENTINEL", "must-not-leak")
	openTree(t, repo, commit)
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rev-parse --is-bare-repository", "cat-file --batch-command", "HOME=/nonexistent"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%q isn't in the log of the Git processes", want)
		}
	}
	if strings.Contains(string(raw), "COMBINE_TEST_SENTINEL") {
		t.Error("a Git process received COMBINE_TEST_SENTINEL")
	}
}

func TestWorkflowTreeCancelled(t *testing.T) {
	dir := newBareRepo(t)
	commit := commitFiles(t, dir, treeFiles[0])
	tree := openTree(t, dir, commit)
	ctx, cancel := context.WithCancel(t.Context())
	// While Git runs.
	err := tree.withObjects(ctx, func(o *objectReader) error {
		cancel()
		_, err := o.out.ReadByte()
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("while reading: %v", err)
	}
	for name, call := range map[string]func() error{
		"NewWorkflowTree": func() error { _, err := NewWorkflowTree(ctx, dir, commit); return err },
		"Entry":           func() error { _, err := tree.Entry(ctx, "README.md"); return err },
		"List":            func() error { _, err := tree.List(ctx, "", 10); return err },
		"ReadBlob":        func() error { _, err := tree.ReadBlob(ctx, "README.md", 10); return err },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v, want context.Canceled", name, err)
		}
	}
}

// A backslash is a normal character in a Git tree.
func TestWorkflowTreeBackslash(t *testing.T) {
	const (
		odd    = `.github/workflows/a\b.yml`
		parent = `.github/workflows/..\..\up.yml`
		plain  = ".github/workflows/z.yml"
		nested = `dir\sub/x\y`
		text   = "on: push\njobs: {a: {runs-on: ubuntu-latest, steps: [run: x]}}\n"
	)
	dir := newBareRepo(t)
	tree := openTree(t, dir, commitFiles(t, dir, treeFile(odd, text), treeFile(parent, text), treeFile(plain, text), treeFile(nested, "n")))
	for name, want := range map[string]string{odd: text, parent: text, nested: "n"} {
		if e, err := tree.Entry(t.Context(), name); err != nil || e.Path != name || e.Size != int64(len(want)) {
			t.Errorf("Entry(%q) = %v, %v", name, e, err)
		}
		if got, err := tree.ReadBlob(t.Context(), name, 1000); err != nil || string(got) != want {
			t.Errorf("ReadBlob(%q) = %q, %v", name, got, err)
		}
	}
	want := []domain.WorkflowTreeEntry{{Path: nested, Mode: domain.GitModeFile, Size: 1}}
	if got, err := tree.List(t.Context(), `dir\sub`, 10); err != nil || !slices.Equal(got, want) {
		t.Errorf("List = %v, %v, want %v", got, err, want)
	}
	// It doesn't separate directories.
	for _, name := range []string{"dir/sub/x/y", `.github\workflows\z.yml`, `.github/workflows\z.yml`} {
		if e, err := tree.Entry(t.Context(), name); !errors.Is(err, domain.ErrFileNotFound) {
			t.Errorf("Entry(%q) = %v, %v, want ErrFileNotFound", name, e, err)
		}
	}

	set, err := githubworkflows.New().Read(t.Context(), tree, domain.WorkflowLimits{})
	if err != nil {
		t.Fatal(err)
	}
	var plans []string
	for _, p := range set.Plans {
		plans = append(plans, p.Path)
	}
	if !slices.Equal(plans, []string{parent, odd, plain}) || len(set.Diagnostics) > 0 {
		t.Errorf("plans %q, diagnostics %v", plans, set.Diagnostics)
	}
}

func TestWorkflowTreeWithGitHubFormat(t *testing.T) {
	const (
		ci     = ".github/workflows/ci.yml"
		script = ".github/actions/setup/action.yml"
	)
	files := []domain.WorkflowFile{
		{Path: ci, Mode: domain.GitModeExecutable, Raw: []byte("name: CI\r\non: push\r\njobs:\r\n  build:\r\n    runs-on: ubuntu-latest\r\n    steps:\r\n      - uses: ./.github/actions/setup\r\n      - run: make")},
		treeFile(".github/workflows/nightly.yaml", "on: workflow_dispatch\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: ./linked\n"),
		treeFile(".github/workflows/notes.txt", "not a workflow\n"),
		{Path: ".github/workflows/linked.yml", Mode: domain.GitModeSymlink, Raw: []byte("ci.yml")},
		{Path: ".github/workflows/module.yml", Mode: domain.GitModeSubmodule, Raw: []byte(submoduleCommit)},
		treeFile(script, "name: Setup\ndescription: Prepares\nruns:\n  using: composite\n  steps:\n    - run: echo hi\n      shell: bash\n"),
		treeFile(".github/CODEOWNERS", "* @someone\n"),
		treeFile(".github/ISSUE_TEMPLATE/bug.md", "Bug\n"),
		treeFile(".github/pull_request_template.md", "What?\n"),
		{Path: "linked", Mode: domain.GitModeSymlink, Raw: []byte(".github/actions/setup")},
		{Path: "vendor/lib", Mode: domain.GitModeSubmodule, Raw: []byte(submoduleCommit)},
	}
	byPath := map[string]domain.WorkflowFile{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	dir := newBareRepo(t)
	commit := commitFiles(t, dir, files...)
	set, err := githubworkflows.New().Read(t.Context(), openTree(t, dir, commit), domain.DefaultWorkflowLimits())
	if err != nil {
		t.Fatal(err)
	}
	if set.Commit != commit {
		t.Errorf("commit %s, want %s", set.Commit, commit)
	}
	same := func(f domain.WorkflowFile) {
		if want := byPath[f.Path]; f.Mode != want.Mode || !bytes.Equal(f.Raw, want.Raw) {
			t.Errorf("%s: got mode %s and %q, want %s and %q", f.Path, f.Mode, f.Raw, want.Mode, want.Raw)
		}
	}
	var plans, inventory, diagnostics []string
	for _, p := range set.Plans {
		same(p.WorkflowFile)
		plans = append(plans, p.Path)
	}
	for _, f := range set.Inventory.Files {
		same(f.WorkflowFile)
		inventory = append(inventory, string(f.Kind)+" "+f.Path)
	}
	for _, d := range set.Diagnostics {
		diagnostics = append(diagnostics, string(d.Code)+" "+d.Path)
	}
	for _, c := range []struct {
		what      string
		got, want []string
	}{
		{"plans", plans, []string{ci, ".github/workflows/nightly.yaml"}},
		{"inventory", inventory, []string{
			"code_owners .github/CODEOWNERS", "issue_template .github/ISSUE_TEMPLATE/bug.md",
			"local_action " + script, "pull_request_template .github/pull_request_template.md",
		}},
		{"diagnostics", diagnostics, []string{
			"unsupported_file_mode .github/workflows/linked.yml", "unsupported_file_mode .github/workflows/module.yml",
			// The action is behind a symbolic link, which isn't followed.
			"missing_local_reference .github/workflows/nightly.yaml", "ignored_file .github/workflows/notes.txt",
		}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: got %q, want %q", c.what, c.got, c.want)
		}
	}
	if len(set.Actions) != 1 || set.Actions[0].Path != script || set.Plans[0].Jobs[0].Steps[0].Uses.Path != script {
		t.Errorf("the local action wasn't resolved: %v", set.Actions)
	}
	if _, err := os.Stat(filepath.Join(dir, "index")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("reading made an index: %v", err)
	}
}
