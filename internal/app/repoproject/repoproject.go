// Package repoproject links repositories to Hive projects. The team that owns a
// project may have access to its repositories, so a link changes who has access,
// and every link goes through the checks here.
package repoproject

import (
	"context"
	"errors"
	"fmt"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

var (
	// ErrForbidden means that the caller may not make this change. It also covers a
	// project that is unknown, has several teams, or is in a copy of the teams that
	// is too old. ProjectKnown tells these apart.
	ErrForbidden = errors.New("forbidden")
	// ErrNoProject means that a repository was to be created without a project.
	ErrNoProject = errors.New("a project ID is required")
)

// Service creates repositories for projects and changes the project of
// repositories. Without a policy nobody may do either.
type Service struct {
	policies *policy.Provider
	repos    *backend.Backend
}

// New returns a Service that reads the policy anew for every call.
func New(policies *policy.Provider, repos *backend.Backend) *Service {
	return &Service{policies: policies, repos: repos}
}

// ProjectKnown reports whether exactly one team owns the project now, by a copy
// of the teams that is not too old.
func (s *Service) ProjectKnown(ctx context.Context, projectID string) bool {
	return s.policies.Snapshot(ctx).Teams.HasProject(projectID)
}

// Create creates the repository name for the project opts.ProjectID, with owner as
// its creator. It needs repo:create in the team of the project, but not repo:admin.
// It never touches a repository that exists: the error is then
// domain.ErrRepoExist.
func (s *Service) Create(ctx context.Context, caller auth.Identity, owner *domain.Identity, name string, opts domain.RepoOptions) (*domain.Repo, error) {
	if opts.ProjectID == "" {
		return nil, ErrNoProject
	}
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if !s.policies.Snapshot(ctx).Policy.MayCreateFor(policy.CallerOf(caller), name, opts.ProjectID) {
		return nil, fmt.Errorf("%w: creating a repository for this project needs %s in the team that owns it", ErrForbidden, policy.CapRepoCreate)
	}
	return s.repos.CreateRepository(ctx, name, owner, opts)
}

// SetProject links the repository name to a project, or to none if projectID is
// empty. It needs repo:admin on the repository, and repo:create in the team of the
// new project.
func (s *Service) SetProject(ctx context.Context, caller auth.Identity, name, projectID string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	if !s.policies.Snapshot(ctx).Policy.MaySetProject(policy.CallerOf(caller), name, projectID) {
		return fmt.Errorf("%w: linking a repository to a project needs repo:admin on it, and %s in the team that owns the project", ErrForbidden, policy.CapRepoCreate)
	}
	repo, err := s.repos.Repository(ctx, name)
	if err != nil {
		return err
	}
	if repo.ProjectID == projectID {
		return nil
	}
	if err := s.repos.SetProject(ctx, repo, projectID); err != nil {
		return err
	}
	log.FromContext(ctx).Info("repository linked to a project", "repo", name, "project", projectID, "previous", repo.ProjectID, "by", caller.Subject)
	return nil
}

// cleanName returns the name that both the policy and the backend act on.
func cleanName(name string) (string, error) {
	clean := utils.SanitizeRepo(name)
	if err := utils.ValidateRepo(clean); err != nil {
		return "", err
	}
	if utils.SanitizeRepo(clean) != clean {
		return "", &domain.InvalidRepoNameError{Reason: "repo name is ambiguous"}
	}
	return clean, nil
}
