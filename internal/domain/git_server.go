package domain

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"time"
)

// GitService is a command that a Git or LFS client asks the server to run.
type GitService string

const (
	GitUploadPack    GitService = "git-upload-pack"
	GitUploadArchive GitService = "git-upload-archive"
	GitReceivePack   GitService = "git-receive-pack"
	LFSTransfer      GitService = "git-lfs-transfer"
	LFSAuthenticate  GitService = "git-lfs-authenticate"
)

func (s GitService) String() string { return string(s) }

// Name returns the name of the service without "git-".
func (s GitService) Name() string { return strings.TrimPrefix(string(s), "git-") }

// ErrInvalidRepo means that there is no repository in the place that was asked for.
var ErrInvalidRepo = errors.New("invalid repo")

// ErrNoBranches means that a repository has no branches.
var ErrNoBranches = errors.New("no branches found")

// GitServer is the port to Git's own server commands.
type GitServer interface {
	// Serve runs a service of Git for a client. It returns ErrInvalidRepo if there
	// is no such repository. The caller must have checked access.
	Serve(ctx context.Context, service GitService, repo string, call GitCall) error
	// EnsureDefaultBranch lets HEAD name a branch that exists, preferably "main"
	// or "master". It returns ErrNoBranches if there is none.
	EnsureDefaultBranch(ctx context.Context, repo string) error
	// UpdateServerInfo writes the files that clients without Git's protocol read.
	UpdateServerInfo(ctx context.Context, repo string) error
	// Files returns the files of a repository, for such clients.
	Files(repo string) fs.FS
}

// GitCall is one use of a Git service.
type GitCall struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer // may be nil
	// Env is added to the environment of Git and its hooks.
	Env []string
	// StatelessRPC and AdvertiseRefs select the forms that HTTP needs.
	StatelessRPC, AdvertiseRefs bool
}

// LFSTokens is the port to the short-lived tokens that SSH callers get for LFS
// over HTTP.
type LFSTokens interface {
	Sign(claims LFSClaims) (string, error)
	// Check returns the claims of a token that is valid now for the repository.
	Check(token, repo string) (LFSClaims, error)
}

// LFSClaims says what an LFS token proves.
type LFSClaims struct {
	// Subject is the username and the identity ID, with "#" between them.
	Subject string
	// Repo is the name of the only repository that the token is for.
	Repo              string
	IssuedAt, Expires time.Time
	// Principal is the team principal of the credential used over SSH.
	Principal Principal
	// NameVouched is set if that credential vouched for the username.
	NameVouched bool
}
