package backend

import (
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// repoPath returns where the test ports keep a repository.
func repoPath(be *Backend, name string) string {
	return be.cfg.Ports.Repos.(*git.Repositories).Path(name)
}

// repoDir returns where an open repository is.
func repoDir(r domain.GitRepository) string { return r.(*git.Repository).Path }
