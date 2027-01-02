package backend

import (
	"context"
	"errors"
	"path"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// CreateRepository creates a new repository.
func (d *Backend) CreateRepository(ctx context.Context, name string, identity *domain.Identity, opts domain.RepoOptions) (*domain.Repo, error) {
	name = sanitize.Repo(name)
	if err := domain.ValidateRepo(name); err != nil {
		return nil, err
	}

	var identityID *string
	if identity != nil {
		id := identity.ID
		identityID = &id
	}

	refFormat, err := d.gitRefFormat(ctx)
	if err != nil {
		return nil, err
	}

	if err := d.store.Transaction(ctx, func(tx domain.Store) error {
		repo := &domain.Repo{
			Name:        name,
			ProjectName: opts.ProjectName,
			ProjectID:   opts.ProjectID,
			Description: opts.Description,
			Private:     opts.Private,
			Hidden:      opts.Hidden,
			Mirror:      opts.Mirror,
			IdentityID:  identityID,
		}
		if err := tx.CreateRepo(ctx, repo); err != nil {
			return err
		}

		repos, _ := domain.GitRepositoriesIn(tx, d.cfg.Ports.Repos)
		_, err := repos.Create(ctx, name, refFormat)
		if err != nil {
			d.logger.Debug("failed to create repository", "err", err)
			return err
		}

		if err := repos.SetDescription(name, opts.Description); err != nil {
			d.logger.Error("failed to write description", "repo", name, "err", err)
			return err
		}

		return d.cfg.Ports.Hooks.Install(ctx, name)
	}); err != nil {
		d.logger.Debug("failed to create repository in database", "err", err)
		if errors.Is(err, domain.ErrAlreadyExists) || errors.Is(err, domain.ErrRepoExist) {
			return nil, domain.ErrRepoExist
		}

		return nil, err
	}

	return d.Repository(ctx, name)
}

// ImportRepository imports a repository from remote.
// XXX: This a expensive operation and should be run in a goroutine.
func (d *Backend) ImportRepository(_ context.Context, name string, identity *domain.Identity, remote string, opts domain.RepoOptions) (*domain.Repo, error) {
	name = sanitize.Repo(name)
	if err := domain.ValidateRepo(name); err != nil {
		return nil, err
	}

	tid := "import:" + name
	if d.cfg.Ports.Tasks.Exists(tid) {
		return nil, domain.ErrTaskStarted
	}

	if exists, _ := d.cfg.Ports.Repos.Exists(name); exists {
		return nil, domain.ErrRepoExist
	}

	done := make(chan error, 1)
	repoc := make(chan *domain.Repo, 1)
	d.logger.Info("importing repository", "name", name, "remote", remote)
	d.cfg.Ports.Tasks.Add(tid, func(ctx context.Context) (err error) {
		ctx = domain.WithIdentityContext(ctx, identity)

		net, err := d.network.Snapshot(ctx)
		if err != nil {
			return err
		}
		if err := d.cfg.Ports.Remote.Clone(ctx, net, remote, name, opts.Mirror); err != nil {
			d.logger.Error("failed to clone repository", "err", err, "mirror", opts.Mirror, "remote", remote, "name", name)
			// Cleanup the mess!
			if rerr := d.cfg.Ports.Repos.Remove(name); rerr != nil {
				err = errors.Join(err, rerr)
			}

			return err
		}

		var cloned domain.GitRepository
		refFormat, err := d.gitRefFormat(ctx)
		if err == nil {
			cloned, err = d.OpenRepo(name)
		}
		if err == nil {
			_, err = cloned.MigrateRefs(ctx, refFormat)
		}
		if err != nil {
			d.logger.Error("failed to migrate imported repository refs", "err", err, "format", refFormat, "name", name)
			if rerr := d.cfg.Ports.Repos.Remove(name); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return err
		}
		if err := cloned.ApplyThroughputConfig(ctx); err != nil {
			d.logger.Error("failed to configure imported repository", "err", err, "name", name)
			if rerr := d.cfg.Ports.Repos.Remove(name); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return err
		}

		r, err := d.CreateRepository(ctx, name, identity, opts)
		if err != nil {
			d.logger.Error("failed to create repository", "err", err, "name", name)
			return err
		}

		defer func() {
			if err != nil {
				if rerr := d.DeleteRepository(ctx, name); rerr != nil {
					d.logger.Error("failed to delete repository", "err", rerr, "name", name)
				}
			}
		}()

		repoc <- r

		endpoint := remote
		if opts.LFSEndpoint != "" {
			endpoint = opts.LFSEndpoint
		}

		if err := cloned.SetLFSURL(ctx, endpoint); err != nil {
			d.logger.Error("failed to set repository config", "err", err, "name", name)
			return err
		}

		if err := d.FetchLFSObjects(ctx, net, name, endpoint); errors.Is(err, domain.ErrLFSEndpointUnsupported) {
			d.logger.Warn("failed to create lfs client: unsupported endpoint", "endpoint", endpoint)
		} else if err != nil {
			d.logger.Error("failed to store missing lfs objects", "err", err, "name", name)
			return err
		}

		return nil
	})

	go func() {
		d.logger.Info("running import", "name", name)
		d.cfg.Ports.Tasks.Run(tid, done)
	}()

	return <-repoc, <-done
}

// DeleteRepository deletes a repository.
func (d *Backend) DeleteRepository(ctx context.Context, name string) error {
	name = sanitize.Repo(name)

	identity := domain.IdentityFromContext(ctx)
	r, err := d.Repository(ctx, name)
	if err != nil {
		return err
	}

	// We create the webhook event before deleting the repository so we can
	// send the event after deleting the repository.
	wh, err := d.cfg.Ports.Webhooks.Prepare(ctx, r, identity, domain.RepoDeleted{})
	if err != nil {
		return err
	}

	err = d.store.Transaction(ctx, func(tx domain.Store) error {
		repos, undone := domain.GitRepositoriesIn(tx, d.cfg.Ports.Repos)
		repo, dberr := tx.GetRepoByName(ctx, name)
		onDisk, _ := repos.Exists(name)
		if dberr != nil && !onDisk {
			return domain.ErrRepoNotFound
		}

		// If the repo is not in the database but the directory exists, remove it
		if dberr != nil {
			return repos.Remove(name)
		}

		strg := d.cfg.Ports.LFS.Repo(repo.ID)
		objs, err := tx.ListLFSObjectsByName(ctx, name)
		if err != nil {
			return err
		}

		for _, obj := range objs {
			p := domain.LFSPointer{
				Oid:  obj.Oid,
				Size: obj.Size,
			}

			d.logger.Debug("deleting lfs object", "repo", name, "oid", obj.Oid)
			if err := strg.Delete(path.Join("objects", p.RelativePath())); err != nil {
				d.logger.Error("failed to delete lfs object", "repo", name, "err", err, "oid", obj.Oid)
			}
		}

		// State in the store is found by the name, so it goes first. Files don't come
		// back if the transaction fails, so they go last.
		if undone {
			if err := repos.Remove(name); err != nil {
				return err
			}
			return tx.DeleteRepoByName(ctx, name)
		}
		if err := tx.DeleteRepoByName(ctx, name); err != nil {
			return err
		}
		return repos.Remove(name)
	})
	d.cache.Delete(name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrRepoNotFound
		}

		return err
	}

	return d.cfg.Ports.Webhooks.Send(ctx, wh)
}

// DeleteIdentityRepositories deletes all repositories owned by an identity.
func (d *Backend) DeleteIdentityRepositories(ctx context.Context, identityID string) error {
	repos, err := d.store.ListReposByIdentityID(ctx, identityID)
	if err != nil {
		return err
	}

	for _, repo := range repos {
		if err := d.DeleteRepository(ctx, repo.Name); err != nil {
			return err
		}
	}

	return nil
}

// RenameRepository renames a repository.
func (d *Backend) RenameRepository(ctx context.Context, oldName, newName string) error {
	oldName = sanitize.Repo(oldName)
	if err := domain.ValidateRepo(oldName); err != nil {
		return err
	}

	newName = sanitize.Repo(newName)
	if err := domain.ValidateRepo(newName); err != nil {
		return err
	}

	if oldName == newName {
		return nil
	}

	if exists, _ := d.cfg.Ports.Repos.Exists(oldName); !exists {
		return domain.ErrRepoNotFound
	}

	if exists, _ := d.cfg.Ports.Repos.Exists(newName); exists {
		return domain.ErrRepoExist
	}

	err := d.store.Transaction(ctx, func(tx domain.Store) error {
		// Get old repo, update name
		repo, err := tx.GetRepoByName(ctx, oldName)
		if err != nil {
			return err
		}
		repo.Name = newName
		if err := tx.UpdateRepo(ctx, repo); err != nil {
			return err
		}

		repos, _ := domain.GitRepositoriesIn(tx, d.cfg.Ports.Repos)
		return repos.Rename(oldName, newName)
	})
	d.cache.Delete(oldName)
	if err != nil {
		return err
	}

	identity := domain.IdentityFromContext(ctx)
	repo, err := d.Repository(ctx, newName)
	if err != nil {
		return err
	}

	wh, err := d.cfg.Ports.Webhooks.Prepare(ctx, repo, identity, domain.RepoRenamed{})
	if err != nil {
		return err
	}

	return d.cfg.Ports.Webhooks.Send(ctx, wh)
}

// Repositories returns a list of all repositories.
func (d *Backend) Repositories(ctx context.Context) ([]*domain.Repo, error) {
	version := d.cache.Version()
	ms, err := d.store.ListRepos(ctx)
	if err != nil {
		return nil, err
	}

	for _, m := range ms {
		d.cache.Set(version, m.Name, m)
	}

	return ms, nil
}

// Repository returns a repository by name.
func (d *Backend) Repository(ctx context.Context, name string) (*domain.Repo, error) {
	name = sanitize.Repo(name)

	if r, ok := d.cache.Get(name); ok && r != nil {
		return r, nil
	}

	if exists, err := d.cfg.Ports.Repos.Exists(name); !exists {
		if err != nil {
			d.logger.Errorf("failed to stat repository path: %v", err)
		}
		return nil, domain.ErrRepoNotFound
	}

	version := d.cache.Version()
	m, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrRepoNotFound
		}
		return nil, err
	}

	// Compute UpdatedAt from filesystem/git data
	m.UpdatedAt = d.computeUpdatedAt(name, m.UpdatedAt)

	// Add to cache
	d.cache.Set(version, name, m)

	return m, nil
}

// OpenRepo opens the git repository for the given repo name.
func (d *Backend) OpenRepo(name string) (domain.GitRepository, error) {
	return d.cfg.Ports.Repos.Open(sanitize.Repo(name))
}

// Description returns the description of a repository.
func (d *Backend) Description(ctx context.Context, name string) (string, error) {
	name = sanitize.Repo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		return "", err
	}
	return repo.Description, nil
}

// IsMirror returns true if the repository is a mirror.
func (d *Backend) IsMirror(ctx context.Context, name string) (bool, error) {
	name = sanitize.Repo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		return false, err
	}
	return repo.Mirror, nil
}

// IsPrivate returns true if the repository is private.
func (d *Backend) IsPrivate(ctx context.Context, name string) (bool, error) {
	name = sanitize.Repo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		return false, err
	}
	return repo.Private, nil
}

// IsHidden returns true if the repository is hidden.
func (d *Backend) IsHidden(ctx context.Context, name string) (bool, error) {
	name = sanitize.Repo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		return false, err
	}
	return repo.Hidden, nil
}

// ProjectName returns the project name of a repository.
func (d *Backend) ProjectName(ctx context.Context, name string) (string, error) {
	name = sanitize.Repo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		return "", err
	}
	return repo.ProjectName, nil
}

// SetHidden sets the hidden flag of a repository.
func (d *Backend) SetHidden(ctx context.Context, name string, hidden bool) error {
	name = sanitize.Repo(name)
	defer d.cache.Delete(name)

	return d.store.Transaction(ctx, func(tx domain.Store) error {
		repo, err := tx.GetRepoByName(ctx, name)
		if err != nil {
			return err
		}
		repo.Hidden = hidden
		return tx.UpdateRepo(ctx, repo)
	})
}

// SetDescription sets the description of a repository.
func (d *Backend) SetDescription(ctx context.Context, name, desc string) error {
	name = sanitize.Repo(name)
	desc = sanitize.Text(desc)
	defer d.cache.Delete(name)

	return d.store.Transaction(ctx, func(tx domain.Store) error {
		repos, _ := domain.GitRepositoriesIn(tx, d.cfg.Ports.Repos)
		if err := repos.SetDescription(name, desc); err != nil {
			d.logger.Error("failed to write description", "repo", name, "err", err)
			return err
		}

		repo, err := tx.GetRepoByName(ctx, name)
		if err != nil {
			return err
		}
		repo.Description = desc
		return tx.UpdateRepo(ctx, repo)
	})
}

// SetPrivate sets the private flag of a repository.
func (d *Backend) SetPrivate(ctx context.Context, name string, private bool) error {
	name = sanitize.Repo(name)

	if err := d.store.Transaction(ctx, func(tx domain.Store) error {
		repo, err := tx.GetRepoByName(ctx, name)
		if err != nil {
			return err
		}
		repo.Private = private
		return tx.UpdateRepo(ctx, repo)
	}); err != nil {
		return err
	}
	d.cache.Delete(name)

	identity := domain.IdentityFromContext(ctx)
	repo, err := d.Repository(ctx, name)
	if err != nil {
		return err
	}

	if repo.Private != !private {
		wh, err := d.cfg.Ports.Webhooks.Prepare(ctx, repo, identity, domain.RepoVisibilityChanged{})
		if err != nil {
			return err
		}

		if err := d.cfg.Ports.Webhooks.Send(ctx, wh); err != nil {
			return err
		}
	}

	return nil
}

// SetProjectName sets the project name of a repository.
func (d *Backend) SetProjectName(ctx context.Context, repoName, name string) error {
	repoName = sanitize.Repo(repoName)
	name = sanitize.Text(name)
	defer d.cache.Delete(repoName)

	return d.store.Transaction(ctx, func(tx domain.Store) error {
		repo, err := tx.GetRepoByName(ctx, repoName)
		if err != nil {
			return err
		}
		repo.ProjectName = name
		return tx.UpdateRepo(ctx, repo)
	})
}

// SetProject links repo to a Hive project, or to none if projectID is empty. This
// changes who has access: package repoproject checks the rights. If the merge
// ceiling limits who may merge, only a person may do it.
func (d *Backend) SetProject(ctx context.Context, repo *domain.Repo, projectID string) error {
	defer d.cache.Delete(repo.Name)
	return d.store.Transaction(ctx, func(tx domain.Store) error {
		// The caller's copy may come from the cache, without the latest ceiling.
		current, err := tx.GetRepoByID(ctx, repo.ID)
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrRepoNotFound
		}
		if err != nil {
			return err
		}
		if current.ProjectID == projectID {
			return nil
		}
		if err := d.checkProjectChange(ctx, current); err != nil {
			return err
		}
		return tx.SetRepoProject(ctx, repo.ID, projectID)
	})
}

// Forget drops what is cached about the repository with this name. Call it after a
// change that didn't go through the Backend was saved.
func (d *Backend) Forget(name string) { d.cache.Delete(domain.CleanRepoName(name)) }

// computeUpdatedAt returns the best "updated at" time for a repository.
// It checks last-modified file, then latest commit, then falls back to the DB value.
func (d *Backend) computeUpdatedAt(name string, fallback time.Time) time.Time {
	if t, err := d.cfg.Ports.Repos.LastModified(name); err == nil {
		return t
	}

	rr, err := d.cfg.Ports.Repos.Open(name)
	if err == nil {
		t, err := rr.LatestCommitTime()
		if err == nil {
			return t
		}
	}

	return fallback
}

// ErrMergePolicyInvalid is returned when a merge method policy update would
// leave a repository with no permitted merge method.
var ErrMergePolicyInvalid = errors.New("at least one of allow_squash_merge, allow_merge_commit, or allow_rebase_merge must be enabled")

// MergePolicyUpdate holds optional per-repository merge method policy changes.
// Nil fields are left unchanged.
type MergePolicyUpdate struct {
	AllowSquashMerge *bool
	AllowMergeCommit *bool
	AllowRebaseMerge *bool
}

// IsZero reports whether the update changes nothing.
func (u MergePolicyUpdate) IsZero() bool {
	return u.AllowSquashMerge == nil && u.AllowMergeCommit == nil && u.AllowRebaseMerge == nil
}

// SetMergePolicy updates which pull request merge methods a repository allows.
func (d *Backend) SetMergePolicy(ctx context.Context, name string, upd MergePolicyUpdate) error {
	name = sanitize.Repo(name)
	defer d.cache.Delete(name)

	return d.store.Transaction(ctx, func(tx domain.Store) error {
		repo, err := tx.GetRepoByName(ctx, name)
		if err != nil {
			return err
		}
		if upd.AllowSquashMerge != nil {
			repo.AllowSquashMerge = *upd.AllowSquashMerge
		}
		if upd.AllowMergeCommit != nil {
			repo.AllowMergeCommit = *upd.AllowMergeCommit
		}
		if upd.AllowRebaseMerge != nil {
			repo.AllowRebaseMerge = *upd.AllowRebaseMerge
		}
		if !repo.AllowSquashMerge && !repo.AllowMergeCommit && !repo.AllowRebaseMerge {
			return ErrMergePolicyInvalid
		}
		return tx.UpdateRepo(ctx, repo)
	})
}
