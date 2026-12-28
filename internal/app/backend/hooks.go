package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// PostReceive is called by the git post-receive hook.
func (d *Backend) PostReceive(ctx context.Context, _, _ io.Writer, repo string, args []domain.HookArg) {
	d.logger.Debug("post-receive hook called", "repo", repo, "args", args)
	d.reconcilePushedBranches(ctx, repo, args)
}

// reconcilePushedBranches marks open pull requests merged whose source
// branches became reachable from a pushed branch. Branch creations and
// deletions never merge anything.
func (d *Backend) reconcilePushedBranches(ctx context.Context, repo string, args []domain.HookArg) {
	var r *domain.Repo
	var identity *domain.Identity
	for _, arg := range args {
		branch, ok := strings.CutPrefix(arg.RefName, "refs/heads/")
		if !ok || branch == "" || domain.IsZeroHash(arg.OldSha) || domain.IsZeroHash(arg.NewSha) || arg.OldSha == arg.NewSha {
			continue
		}
		if r == nil {
			var err error
			if r, err = d.Repository(ctx, repo); err != nil {
				d.logger.Error("pull request reconciliation: repository not found", "repo", repo, "err", err)
				return
			}
			identity, _ = d.hookIdentity(ctx)
		}
		d.ReconcileMergedPullRequestsByAncestry(ctx, r, branch, arg.OldSha, arg.NewSha, identity)
	}
}

// hookIdentity returns the identity that pushed, as the hooks
// know it.
func (d *Backend) hookIdentity(ctx context.Context) (*domain.Identity, error) {
	pusher := d.cfg.Ports.Hooks.Pusher()
	if pubkey := pusher.PublicKey; pubkey != "" {
		pk, _, err := sshkey.Parse(pubkey)
		if err != nil {
			return nil, fmt.Errorf("parsing public key: %w", err)
		}
		identity, err := d.store.GetIdentityByPublicKey(ctx, pk)
		if err != nil {
			return nil, fmt.Errorf("finding identity from public key %q: %w", pubkey, err)
		}
		return identity, nil
	}
	if username := pusher.Username; username != "" {
		identity, err := d.store.GetIdentityByUsername(ctx, username)
		if err != nil {
			return nil, fmt.Errorf("finding identity from username %q: %w", username, err)
		}
		return identity, nil
	}
	return nil, errors.New("no public key or username env var set")
}

// PreReceive is called by the git pre-receive hook.
func (d *Backend) PreReceive(_ context.Context, _, _ io.Writer, repo string, args []domain.HookArg) {
	d.logger.Debug("pre-receive hook called", "repo", repo, "args", args)
}

// Update is called by the git update hook.
func (d *Backend) Update(ctx context.Context, _, _ io.Writer, repo string, arg domain.HookArg) {
	d.logger.Debug("update hook called", "repo", repo, "arg", arg)

	identity, err := d.hookIdentity(ctx)
	if err != nil {
		d.logger.Error("error finding identity", "err", err)
		return
	}

	// Get repo
	r, err := d.Repository(ctx, repo)
	if err != nil {
		d.logger.Error("error finding repository", "repo", repo, "err", err)
		return
	}

	// TODO: run this async
	if domain.IsZeroHash(arg.OldSha) || domain.IsZeroHash(arg.NewSha) {
		wh, err := d.cfg.Ports.Webhooks.Prepare(ctx, r, identity, domain.RefChanged{Ref: arg.RefName, Before: arg.OldSha, After: arg.NewSha})
		if err != nil {
			d.logger.Error("error creating branch_tag webhook", "err", err)
		} else if err := d.cfg.Ports.Webhooks.Send(ctx, wh); err != nil {
			d.logger.Error("error sending branch_tag webhook", "err", err)
		}
	}
	wh, err := d.cfg.Ports.Webhooks.Prepare(ctx, r, identity, domain.RefPushed{Ref: arg.RefName, Before: arg.OldSha, After: arg.NewSha})
	if err != nil {
		d.logger.Error("error creating push webhook", "err", err)
	} else if err := d.cfg.Ports.Webhooks.Send(ctx, wh); err != nil {
		d.logger.Error("error sending push webhook", "err", err)
	}
}

// PostUpdate is called by the git post-update hook.
func (d *Backend) PostUpdate(ctx context.Context, _, _ io.Writer, repo string, args ...string) {
	d.logger.Debug("post-update hook called", "repo", repo, "args", args)

	var wg sync.WaitGroup

	// Populate last-modified file.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := d.populateLastModified(ctx, repo); err != nil {
			d.logger.Error("error populating last-modified", "repo", repo, "err", err)
			return
		}
	}()

	wg.Wait()
}

func (d *Backend) populateLastModified(ctx context.Context, name string) error {
	_, err := d.Repository(ctx, name)
	if err != nil {
		return err
	}

	r, err := d.OpenRepo(name)
	if err != nil {
		return err
	}

	c, err := r.LatestCommitTime()
	if err != nil {
		return err
	}

	return d.cfg.Ports.Repos.SetLastModified(name, c)
}

// InstallHooks installs the hooks of Combine in every repository.
func (d *Backend) InstallHooks(ctx context.Context) error {
	repos, err := d.Repositories(ctx)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if err := d.cfg.Ports.Hooks.Install(ctx, repo.Name); err != nil {
			return err
		}
	}
	return nil
}

// RunCustomHook runs the hook that the administrator of the server added, if any.
func (d *Backend) RunCustomHook(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return d.cfg.Ports.Hooks.RunCustom(ctx, name, args, stdin, stdout, stderr)
}
