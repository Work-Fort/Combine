package provisioning

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Pushes decides about the first push into a repository that a service created for
// a person, and records pushes as a use. By the usual rules nobody in a team could
// make the first push, because it decides which branch is the default one.
type Pushes struct {
	store  domain.Store
	files  domain.RepoFiles
	rights domain.StartRights
	// issuer is the one that the tokens of this server's people carry.
	issuer string
}

// NewPushes returns a Pushes.
func NewPushes(store domain.Store, files domain.RepoFiles, rights domain.StartRights, issuer string) *Pushes {
	return &Pushes{store: store, files: files, rights: rights, issuer: issuer}
}

type pushesKey struct{}

// PushesContextKey is for a context that values are set in, like that of SSH.
func PushesContextKey() any { return pushesKey{} }

// WithPushes returns a copy of ctx with p attached.
func WithPushes(ctx context.Context, p *Pushes) context.Context {
	return context.WithValue(ctx, pushesKey{}, p)
}

// PushesFromContext returns the Pushes in ctx, or nil, which allows nothing.
func PushesFromContext(ctx context.Context) *Pushes {
	p, _ := ctx.Value(pushesKey{}).(*Pushes)
	return p
}

// RefChange is one ref that a push changes. A hash of only zeros stands for none.
type RefChange struct{ Ref, Old, New string }

func noObject(sha string) bool { return strings.Trim(sha, "0") == "" }

// IsFirstPush reports whether a push creates one branch and does nothing else.
func IsFirstPush(changes []RefChange) bool {
	if len(changes) != 1 || !noObject(changes[0].Old) || noObject(changes[0].New) {
		return false
	}
	branch, ok := strings.CutPrefix(changes[0].Ref, "refs/heads/")
	return ok && branch != ""
}

// MayStart reports whether caller may make the first push into the repository,
// whatever other rules say about its branches: a service created it for this
// person, who may still create repositories for the project, and nobody used it.
// The credential must prove that the person is calling, so an SSH key, an API key or
// a certificate is not enough. It changes nothing. The merge policy is checked
// elsewhere too.
func (p *Pushes) MayStart(ctx context.Context, caller domain.Caller, repoID int64) bool {
	return caller.IsHuman() && p.isStarter(ctx, caller, repoID)
}

// MustSignIn reports whether caller could make the first push into the repository if
// they signed in, instead of using a key of theirs. It is only for telling them.
func (p *Pushes) MustSignIn(ctx context.Context, caller domain.Caller, repoID int64) bool {
	return !caller.IsHuman() && p.isStarter(ctx, caller, repoID)
}

// isStarter is MayStart, except for what the credential proves.
func (p *Pushes) isStarter(ctx context.Context, caller domain.Caller, repoID int64) bool {
	// Only the verified principal counts, never a name.
	who := caller.Principal
	if p == nil || p.issuer == "" || who.Kind != domain.PrincipalUser || who.ID == "" || who.ID != caller.Subject {
		return false
	}
	use, err := p.store.LockRepoUse(ctx, repoID)
	if err != nil {
		log.FromContext(ctx).Debug("cannot read the use of a repository", "repo", repoID, "err", err)
		return false
	}
	if use.Origin.Issuer != p.issuer || use.Origin.Subject != who.ID || use.Ceiling == domain.MergeCeilingUpstream || use.FirstPushDone || use.Used && use.FirstPushRef == "" {
		return false
	}
	return p.rights.MayStartRepo(ctx, caller, use.Name, use.ProjectID)
}

// Begin records a push as a use of the repository. Call it after everything that
// can refuse the push. It returns ErrRepoNotFound if the repository is gone or has
// another name by now: then a cleanup came first.
//
// first says that the push is only allowed as the first one. Then Begin sets the
// default branch and uses the right up in one transaction, or returns ErrFirstPush.
// If git fails after that, only the very same push can be repeated.
func (p *Pushes) Begin(ctx context.Context, repoID int64, name string, changes []RefChange, first bool) error {
	if p == nil {
		return errors.New("pushes can't be recorded here")
	}
	// Most pushes are to repositories that were used before. They write nothing.
	use, err := p.store.LockRepoUse(ctx, repoID)
	if err != nil {
		return err
	}
	if use.Name != name {
		return fmt.Errorf("%w: it was renamed", domain.ErrRepoNotFound)
	}
	if use.Used && !first && (use.FirstPushRef == "" || use.FirstPushDone) {
		return nil
	}
	return p.store.Transaction(ctx, func(tx domain.Store) error {
		use, err := tx.LockRepoUse(ctx, repoID)
		if err != nil {
			return err
		}
		if use.Name != name {
			return fmt.Errorf("%w: it was renamed", domain.ErrRepoNotFound)
		}
		if !first {
			// Whoever pushes otherwise ends the chance to repeat the first push.
			if err := tx.FinishFirstPush(ctx, repoID); err != nil {
				return err
			}
			return tx.MarkRepoUsed(ctx, repoID)
		}
		if !IsFirstPush(changes) {
			return domain.ErrFirstPush
		}
		ref, sha := changes[0].Ref, changes[0].New
		repeated := use.FirstPushRef == ref && use.FirstPushSHA == sha && !use.FirstPushDone
		if use.Used && !repeated {
			return domain.ErrFirstPush
		}
		if refs, err := p.files.HasRefs(ctx, name); err != nil {
			return err
		} else if refs {
			return domain.ErrFirstPush
		}
		if err := p.files.SetDefaultBranch(ctx, name, strings.TrimPrefix(ref, "refs/heads/")); err != nil {
			return err
		}
		return tx.ClaimFirstPush(ctx, repoID, ref, sha)
	})
}
