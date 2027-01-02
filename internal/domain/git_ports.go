package domain

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// GitRepositories is the port for the Git repositories that Combine hosts. It
// knows them by name, without ".git" at the end.
type GitRepositories interface {
	// Exists reports whether there is something in the place of a repository.
	Exists(name string) (bool, error)
	// Create creates an empty bare repository that stores refs as refFormat. It
	// keeps the content of one that was cloned to its place before.
	Create(ctx context.Context, name, refFormat string) (GitRepository, error)
	Open(name string) (GitRepository, error)
	Rename(oldName, newName string) error
	// Remove removes a repository, if there is one.
	Remove(name string) error
	// SetDescription writes the description that Git's own tools show.
	SetDescription(name, description string) error
	// LastModified returns the time that SetLastModified saved.
	LastModified(name string) (time.Time, error)
	SetLastModified(name string, t time.Time) error
	// Size returns the bytes of all files of a repository. It fails if it can't read
	// all of them, or there is no such repository.
	Size(ctx context.Context, name string) (int64, error)
}

// GitRepositoriesInStore is implemented by GitRepositories that keep their state in the
// Store, by the ID that the Store gives a repository.
type GitRepositoriesInStore interface {
	GitRepositories
	// In returns the repositories as tx sees them. Their changes are part of tx.
	In(tx Store) GitRepositories
}

// GitRepositoriesIn returns what to use of repos inside the transaction tx, and whether
// changes of it are undone together with tx.
func GitRepositoriesIn(tx Store, repos GitRepositories) (GitRepositories, bool) {
	if r, ok := repos.(GitRepositoriesInStore); ok {
		return r.In(tx), true
	}
	return repos, false
}

// GitRepository is a Git repository that Combine hosts. Branch names are short,
// ref names are full, e.g. "refs/heads/main".
type GitRepository interface {
	// DefaultBranch returns the branch that HEAD names, also if it has no
	// commit yet, or "".
	DefaultBranch() string
	SetDefaultBranch(branch string) error

	// RefID returns the object that ref points at, or ErrReferenceNotExist.
	RefID(ref string) (string, error)
	// RefIDs returns the object of each ref below prefix by full name.
	RefIDs(ctx context.Context, prefix string) (map[string]string, error)
	// ListRefs returns the refs below prefix, e.g. "refs/tags/", sorted by name
	// and without the prefix. Annotated tags stand for their commit.
	ListRefs(ctx context.Context, prefix string) ([]RefInfo, error)
	// BranchTips returns the commits of branches by name, without missing ones.
	BranchTips(ctx context.Context, branches []string) (map[string]string, error)
	// UpdateRefCAS moves ref from oldID to newID, or returns ErrRefConflict. The
	// oldID ZeroOID creates it.
	UpdateRefCAS(ctx context.Context, ref, newID, oldID string) error
	// DeleteRefCAS deletes ref if it is at oldID, or returns ErrRefConflict.
	DeleteRefCAS(ctx context.Context, ref, oldID string) error

	// ResolveCommit returns the commit that rev names, or ErrRevisionNotExist.
	ResolveCommit(ctx context.Context, rev string) (string, error)
	HasCommit(ctx context.Context, id string) bool
	IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error)
	// MergeBaseOf returns the merge base of two commits, or "" if there is none.
	MergeBaseOf(ctx context.Context, a, b string) (string, error)
	// CommitLog returns up to limit commits reachable from revs after the first
	// skip, newest first. "^rev" excludes what is reachable from rev. Unless path is
	// empty, only commits that changed this file or directory count.
	CommitLog(ctx context.Context, revs []string, path string, skip, limit int) ([]CommitInfo, error)
	// CountRevs counts the commits that CommitLog lists without a path and a limit.
	CountRevs(ctx context.Context, revs []string) (int, error)
	LatestCommitTime() (time.Time, error)

	// CommitsBetween returns the commits of the branch head since its merge base
	// with the branch base, newest first.
	CommitsBetween(base, head string) ([]CommitInfo, error)
	// PatchBetween returns the same change as text.
	PatchBetween(base, head string) (string, error)
	// StructuredDiff compares two commits or trees.
	StructuredDiff(ctx context.Context, from, to string, lim DiffLimits) (*StructuredDiff, error)
	// EmptyTree returns the ID of a tree without files.
	EmptyTree(ctx context.Context) (string, error)
	// BlobLines returns the lines start to end (from 1, inclusive) of a file, or
	// ErrFileNotFound or ErrNotBlob.
	BlobLines(ctx context.Context, commit, path string, start, end int) (*BlobLines, error)
	// FindPaths returns the paths of up to limit files of a commit, in Git's order, and
	// whether there are more. Unless query is empty, only paths that contain it count,
	// in any case. Submodules aren't files.
	FindPaths(ctx context.Context, commit, query string, limit int) (paths []string, more bool, err error)

	// IsMergeable reports whether head merges into base without conflicts.
	IsMergeable(ctx context.Context, base, head string) (bool, error)
	// MergeBranches, SquashBranches and RebaseBranches merge the branch head into
	// the branch base. Unless headSHA is empty, head must be at that commit, else
	// they return a HeadMovedError. ErrRefConflict means that base moved. Conflicting
	// changes are another error, ErrMergeConflict if the adapter can tell.
	MergeBranches(ctx context.Context, base, head, headSHA, message string) (*MergeResult, error)
	SquashBranches(ctx context.Context, base, head, headSHA, message string) (*MergeResult, error)
	RebaseBranches(ctx context.Context, base, head, headSHA string) (*MergeResult, error)

	// MigrateRefs changes how refs are stored. It reports whether it had to.
	MigrateRefs(ctx context.Context, refFormat string) (bool, error)
	// ApplyThroughputConfig sets Git's options for serving many clients.
	ApplyThroughputConfig(ctx context.Context) error
	// EachLFSPointer calls fn for the pointer files in all commits, until it
	// returns an error.
	EachLFSPointer(ctx context.Context, fn func(LFSPointer) error) error
	// LFSURL returns the LFS endpoint that a mirror gets its objects from, or "".
	LFSURL() (string, error)
	SetLFSURL(ctx context.Context, url string) error
	// Maintain does Git's housekeeping without blocking pushes and fetches.
	Maintain(ctx context.Context) error
}

// GitRemote is the port for Git with another server. repo is the name of a
// repository in GitRepositories. Errors hold what Git said, without credentials.
//
// It connects to whatever it is told: the caller checks the URL first, see
// CheckPublicHost.
type GitRemote interface {
	// Clone makes repo a bare copy of the repository at url.
	Clone(ctx context.Context, net GitNetwork, url, repo string, mirror bool) error
	// FetchMirror updates repo, a clone made as a mirror, from where it came.
	FetchMirror(ctx context.Context, net GitNetwork, repo string) error

	// UpstreamRefs returns the commits of all branches and the objects of all
	// tags by short name.
	UpstreamRefs(ctx context.Context, up GitUpstream, repo string) (branches, tags map[string]string, err error)
	// UpstreamDefaultBranch returns the default branch, or "" if the upstream
	// doesn't say.
	UpstreamDefaultBranch(ctx context.Context, up GitUpstream) (string, error)
	// UpstreamBranch returns the default branch and the commit of branch. Either
	// is empty if the upstream doesn't have it.
	UpstreamBranch(ctx context.Context, up GitUpstream, repo, branch string) (defaultBranch, commit string, err error)
	// FetchUpstream gets branches and tags into refs/remotes/upstream/heads and
	// refs/remotes/upstream/tags. No branch or tag of repo changes.
	FetchUpstream(ctx context.Context, up GitUpstream, repo string, branches, tags []string) error
	// PushUpstream makes branch on the upstream point at commit. Without a lease
	// it only fast-forwards; with one, branch must be at the commit lease. A push
	// that Git refuses is a GitPushError.
	PushUpstream(ctx context.Context, up GitUpstream, repo, commit, branch, lease string) error
	// DeleteUpstreamBranch deletes branch if it is at the commit expected. Its
	// errors are those of PushUpstream.
	DeleteUpstreamBranch(ctx context.Context, up GitUpstream, repo, branch, expected string) error
}

// GitNetwork is how Git reaches other servers during one operation.
type GitNetwork interface {
	// GitEnv returns env changed so that Git reaches url as configured.
	GitEnv(env []string, url string) ([]string, error)
	// Redact removes credentials from text that Git wrote.
	Redact(text string) string
}

// GitUpstream is an upstream that was checked, and how to reach it.
type GitUpstream struct {
	URL string
	// SSH is whether URL is an SSH address, else it is an HTTPS one.
	SSH bool
	// Token is sent to the host of an HTTPS URL. It may be empty.
	Token   string
	Network GitNetwork
}

// UpstreamRefsArgs returns the arguments with which Git lists the branches and tags
// at url, for ParseUpstreamRefs.
func UpstreamRefsArgs(url string) []string {
	return []string{"ls-remote", "--heads", "--tags", url}
}

// ParseUpstreamRefs reads what Git printed for UpstreamRefsArgs: the commits of the
// branches and the objects of the tags by short name.
func ParseUpstreamRefs(out string) (branches, tags map[string]string) {
	branches, tags = make(map[string]string), make(map[string]string)
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasSuffix(fields[1], "^{}") {
			continue
		}
		if head, ok := strings.CutPrefix(fields[1], "refs/heads/"); ok {
			branches[head] = fields[0]
		} else if tag, ok := strings.CutPrefix(fields[1], "refs/tags/"); ok {
			tags[tag] = fields[0]
		}
	}
	return branches, tags
}

// FetchUpstreamArgs returns the arguments with which Git gets branches and tags from
// url, as GitRemote.FetchUpstream says.
func FetchUpstreamArgs(url string, branches, tags []string) []string {
	refspecs := make([]string, 0, len(branches)+len(tags))
	for _, b := range branches {
		refspecs = append(refspecs, fmt.Sprintf("refs/heads/%s:refs/remotes/upstream/heads/%s", b, b))
	}
	for _, t := range tags {
		refspecs = append(refspecs, fmt.Sprintf("refs/tags/%s:refs/remotes/upstream/tags/%s", t, t))
	}
	slices.Sort(refspecs)
	return append([]string{"fetch", "--no-tags", url}, refspecs...)
}

// PushUpstreamArgs returns the arguments with which Git makes a branch at a URL point at
// commit, if it still is at was; empty means that there is no such branch. The caller
// makes sure that it is a fast-forward: Git only looks at was.
func PushUpstreamArgs(commit, branch, was string) func(url string) []string {
	return func(url string) []string {
		return []string{
			"push", "--porcelain", "--no-verify", "--force-with-lease=refs/heads/" + branch + ":" + was, url, commit + ":refs/heads/" + branch,
		}
	}
}

// GitPushError is a push that failed.
type GitPushError struct {
	// Output is what Git said, without credentials.
	Output string
	Err    error

	// Rejected, NonFastForward and FetchFirst are the reasons that Git gave.
	Rejected, NonFastForward, FetchFirst bool
}

func (e *GitPushError) Error() string {
	return fmt.Sprintf("git push upstream: %v: %s", e.Err, e.Output)
}

func (e *GitPushError) Unwrap() error { return e.Err }

// GitHooks is the port for the hooks that Git runs when somebody pushes.
type GitHooks interface {
	// Install writes the hook scripts of a repository.
	Install(ctx context.Context, repo string) error
	// RunCustom runs the hook of this name that the administrator of the server
	// added for all repositories, if there is one.
	RunCustom(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) error
	// Pusher returns who pushes, inside of a hook.
	Pusher() Pusher
}

// Pusher is how a hook learns who pushes. Both are empty outside of a hook.
type Pusher struct {
	// PublicKey is an authorized key, if the push came over SSH.
	PublicKey string
	Username  string
}

// Ports are the adapters that the core works with. They are created and
// connected where the server starts.
type Ports struct {
	Repos     GitRepositories
	Remote    GitRemote
	Hooks     GitHooks
	Server    GitServer
	LFSTokens LFSTokens
	Tokens    UpstreamTokenReader
	Bundles   WebBundleFiles
	LFSRemote LFSRemote
	Network   NetworkSystem
	Resolver  HostResolver
	LFS       LFSStorages
	Webhooks  Webhooks
	Tasks     Tasks
	// Policies is nil in processes without callers of their own, such as commands.
	Policies Policies
}
