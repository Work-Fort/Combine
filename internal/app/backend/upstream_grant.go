package backend

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

// grantNeeded refuses to use the access of this server for a repository that a
// person connected with their own.
func grantNeeded() error { return fmt.Errorf("%w: %w", ErrUpstreamValidation, domain.ErrGrantNeeded) }

// SetGrants gives the backend the access that people gave. Call it before anything
// is synced.
func (d *Backend) SetGrants(g *grants.Service) { d.grants = g }

// ValidateUpstreamSync checks which branches and tags to sync, and when. An empty
// mode means the default.
func ValidateUpstreamSync(branches, tags []string, mode string) error {
	if mode != "" {
		if err := ValidateSyncMode(mode); err != nil {
			return err
		}
	}
	return validateAllowlists(branches, tags)
}

// PersonForge returns the forge of a provider that only ever uses the token in the
// context (domain.WithForgeToken), never one of this server.
func (d *Backend) PersonForge(provider string) (domain.Forge, error) {
	if d.cfg.Forge != nil {
		return d.cfg.Forge, nil
	}
	adapter := d.cfg.ForgeAdapters[provider]
	if adapter == nil {
		return nil, fmt.Errorf("%w: no forge adapter for %s", ErrUpstreamValidation, provider)
	}
	d.forgeState.mu.Lock()
	defer d.forgeState.mu.Unlock()
	if f := d.forgeState.people[provider]; f != nil {
		return f, nil
	}
	env := d.forgeEnv()
	env.Token = func(ctx context.Context, _ domain.ForgeRepoRef, _ string) (string, error) {
		return domain.ForgeTokenFrom(ctx)
	}
	f, err := adapter.NewForge(env)
	if err != nil {
		return nil, err
	}
	if d.forgeState.people == nil {
		d.forgeState.people = make(map[string]domain.Forge)
	}
	d.forgeState.people[provider] = f
	return f, nil
}

// GitNetwork returns what adds the proxy and certificate settings that hold now to
// the environment of git.
func (d *Backend) GitNetwork(ctx context.Context) (func(env []string, rawURL string) ([]string, error), error) {
	snapshot, err := d.network.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.GitEnv, nil
}

// syncByGrant syncs with the access that a person gave for this repository. All of it
// is one use of the grant, so it stops when the grant ends.
func (d *Backend) syncByGrant(ctx context.Context, r domain.GitRepository, repo *domain.Repo, opts SyncOptions) (*SyncResult, error) {
	var res *SyncResult
	err := d.readUpstream(ctx, repo, func(ctx context.Context, a *grants.Access) (err error) {
		res, err = d.syncRepoLocked(ctx, r, repo, opts, syncSource{
			refs: func(ctx context.Context) (heads, tags map[string]string, err error) {
				out, err := a.GitBase(ctx, domain.ForgeGitCall{Repo: repo.Name, Args: domain.UpstreamRefsArgs})
				if err != nil {
					return nil, nil, err
				}
				heads, tags = domain.ParseUpstreamRefs(out)
				return heads, tags, nil
			},
			fetch: func(ctx context.Context, branches, tags []string) error {
				if _, err := a.GitBase(ctx, domain.ForgeGitCall{Repo: repo.Name, Args: func(url string) []string {
					return domain.FetchUpstreamArgs(url, branches, tags)
				}}); err != nil {
					return err
				}
				// It may have been handed over meanwhile. Nothing shows the new
				// commits yet.
				return a.Check(ctx)
			},
		})
		return err
	})
	return res, err
}
