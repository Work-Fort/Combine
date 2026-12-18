package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/sshutils"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

var _ hooks.Hooks = (*Backend)(nil)

// PostReceive is called by the git post-receive hook.
//
// It implements Hooks.
func (d *Backend) PostReceive(ctx context.Context, _, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("post-receive hook called", "repo", repo, "args", args)
	d.reconcilePushedBranches(ctx, repo, args)
}

// reconcilePushedBranches marks open pull requests merged whose source
// branches became reachable from a pushed branch. Branch creations and
// deletions never merge anything.
func (d *Backend) reconcilePushedBranches(ctx context.Context, repo string, args []hooks.HookArg) {
	var r *domain.Repo
	var identity *domain.Identity
	for _, arg := range args {
		branch, ok := strings.CutPrefix(arg.RefName, "refs/heads/")
		if !ok || branch == "" || git.IsZeroHash(arg.OldSha) || git.IsZeroHash(arg.NewSha) || arg.OldSha == arg.NewSha {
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

// hookIdentity returns the identity that pushed, from the environment the
// git hooks run in.
func (d *Backend) hookIdentity(ctx context.Context) (*domain.Identity, error) {
	if pubkey := os.Getenv("COMBINE_PUBLIC_KEY"); pubkey != "" {
		pk, _, err := sshutils.ParseAuthorizedKey(pubkey)
		if err != nil {
			return nil, fmt.Errorf("parsing public key: %w", err)
		}
		identity, err := d.store.GetIdentityByPublicKey(ctx, pk)
		if err != nil {
			return nil, fmt.Errorf("finding identity from public key %q: %w", pubkey, err)
		}
		return identity, nil
	}
	if username := os.Getenv("COMBINE_USERNAME"); username != "" {
		identity, err := d.store.GetIdentityByUsername(ctx, username)
		if err != nil {
			return nil, fmt.Errorf("finding identity from username %q: %w", username, err)
		}
		return identity, nil
	}
	return nil, errors.New("no public key or username env var set")
}

// PreReceive is called by the git pre-receive hook.
//
// It implements Hooks.
func (d *Backend) PreReceive(_ context.Context, _, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("pre-receive hook called", "repo", repo, "args", args)
}

// Update is called by the git update hook.
//
// It implements Hooks.
func (d *Backend) Update(ctx context.Context, _, _ io.Writer, repo string, arg hooks.HookArg) {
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
	if git.IsZeroHash(arg.OldSha) || git.IsZeroHash(arg.NewSha) {
		wh, err := webhook.NewBranchTagEvent(ctx, identity, r, arg.RefName, arg.OldSha, arg.NewSha)
		if err != nil {
			d.logger.Error("error creating branch_tag webhook", "err", err)
		} else if err := webhook.SendEvent(ctx, wh); err != nil {
			d.logger.Error("error sending branch_tag webhook", "err", err)
		}
	}
	wh, err := webhook.NewPushEvent(ctx, identity, r, arg.RefName, arg.OldSha, arg.NewSha)
	if err != nil {
		d.logger.Error("error creating push webhook", "err", err)
	} else if err := webhook.SendEvent(ctx, wh); err != nil {
		d.logger.Error("error sending push webhook", "err", err)
	}
}

// PostUpdate is called by the git post-update hook.
//
// It implements Hooks.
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

	return d.writeLastModified(name, c)
}
