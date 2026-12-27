package backend

import (
	"context"
	"io/fs"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ServeGit runs a Git service on a repository for the caller in ctx, whose access
// the API or the SSH command must have checked. The hooks learn who is calling
// from their environment, and check pushes again.
func (d *Backend) ServeGit(ctx context.Context, service domain.GitService, repo string, call domain.GitCall) error {
	env := []string{"COMBINE_REPO_NAME=" + repo}
	if identity := domain.IdentityFromContext(ctx); identity != nil {
		env = append(env, "COMBINE_USERNAME="+identity.Username)
	}
	// Listing refs runs no hook.
	if !call.AdvertiseRefs {
		env = append(env, domain.HookCallerEnv(d.CeilingCaller(ctx))...)
		if r := domain.RepoFromContext(ctx); r != nil {
			env = append(env, domain.PushRepoIDEnv+"="+strconv.FormatInt(r.ID, 10))
		}
		if caller, ok := domain.CallerFromContext(ctx); ok {
			env = append(env,
				"COMBINE_AUTH_SUBJECT="+caller.Subject,
				"COMBINE_AUTH_NAME_TRUST="+string(caller.NameTrust),
				"COMBINE_AUTH_GROUPS="+strings.Join(caller.Groups, ","),
				"COMBINE_AUTH_SCOPES="+strings.Join(caller.Scopes, ","),
				"COMBINE_AUTH_HUMAN="+strconv.FormatBool(caller.IsHuman()),
				"COMBINE_AUTH_PRINCIPAL_KIND="+caller.Principal.Kind,
				"COMBINE_AUTH_PRINCIPAL_ID="+caller.Principal.ID,
			)
		}
	}
	call.Env = append(env, call.Env...)
	return d.cfg.Ports.Server.Serve(ctx, service, repo, call)
}

// EnsureDefaultBranch lets HEAD of a repository name a branch that exists.
func (d *Backend) EnsureDefaultBranch(ctx context.Context, repo string) error {
	return d.cfg.Ports.Server.EnsureDefaultBranch(ctx, repo)
}

// GitFiles returns the files of a repository, for clients without Git's protocol.
func (d *Backend) GitFiles(repo string) fs.FS { return d.cfg.Ports.Server.Files(repo) }

// UpdateGitFiles updates the lists among the GitFiles.
func (d *Backend) UpdateGitFiles(ctx context.Context, repo string) error {
	return d.cfg.Ports.Server.UpdateServerInfo(ctx, repo)
}
