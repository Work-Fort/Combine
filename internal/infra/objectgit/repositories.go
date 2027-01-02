package objectgit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// callTimeout bounds calls that get no context from their caller.
const callTimeout = time.Minute

// firstBranch is the one that HEAD of a new repository names.
const firstBranch = "refs/heads/main"

// Repositories is the domain.GitRepositories that keeps Git objects in object storage, and
// everything else in the store. It uses no files and starts no programs.
//
// A repository is found by its record in the store, which must exist before Create. The ID
// of the record is part of the key of every pack, so renaming moves nothing, and a new
// repository never sees the objects of a deleted one with the same name.
type Repositories struct {
	engine *Engine
	store  domain.Store
	now    func() time.Time
}

var (
	_ domain.GitRepositoriesInStore = (*Repositories)(nil)
	_ domain.GitRepository          = (*Repository)(nil)
)

// NewRepositories returns the repositories whose state is in store.
func NewRepositories(engine *Engine, store domain.Store) *Repositories {
	return &Repositories{engine: engine, store: store, now: time.Now}
}

// In implements domain.GitRepositoriesInStore.
func (s *Repositories) In(tx domain.Store) domain.GitRepositories {
	return &Repositories{engine: s.engine, store: tx, now: s.now}
}

func background() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), callTimeout)
}

// noRepo is the error for a repository that doesn't exist. Files would say the same.
func noRepo(name string) error {
	return fmt.Errorf("%w: %s: %w", domain.ErrRepoNotFound, name, fs.ErrNotExist)
}

func noSuchRecord(err error) bool {
	return errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrRepoNotFound)
}

// record returns the record of a repository, or nil.
func (s *Repositories) record(ctx context.Context, name string) (*domain.Repo, error) {
	r, err := s.store.GetRepoByName(ctx, domain.CleanRepoName(name))
	if noSuchRecord(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find repository: %w", err)
	}
	return r, nil
}

// open is Open with a context.
func (s *Repositories) open(ctx context.Context, name string) (*Repository, *domain.GitRepoState, error) {
	rec, err := s.record(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if rec == nil {
		return nil, nil, noRepo(name)
	}
	state, err := s.store.GetGitRepoState(ctx, rec.ID)
	if errors.Is(err, domain.ErrNotFound) || err == nil && !state.DeletedAt.IsZero() {
		return nil, nil, noRepo(name)
	}
	if err != nil {
		return nil, nil, err
	}
	return &Repository{s: s, id: rec.ID, generation: state.Generation}, state, nil
}

// Exists implements domain.GitRepositories.
func (s *Repositories) Exists(name string) (bool, error) {
	ctx, cancel := background()
	defer cancel()
	_, _, err := s.open(ctx, name)
	if errors.Is(err, domain.ErrRepoNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Create implements domain.GitRepositories. The store has to have a record of the
// repository. refFormat is only checked: refs are rows here.
func (s *Repositories) Create(ctx context.Context, name, refFormat string) (domain.GitRepository, error) {
	if refFormat != "" {
		if err := domain.ValidateRefFormat(refFormat); err != nil {
			return nil, err
		}
	}
	rec, err := s.record(ctx, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, noRepo(name)
	}
	if err := s.store.CreateGitRepoState(ctx, rec.ID, firstBranch); err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
		return nil, err
	}
	state, err := s.store.GetGitRepoState(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	if !state.DeletedAt.IsZero() {
		return nil, fmt.Errorf("create %s: %w", name, domain.ErrGitRepoDeleted)
	}
	return &Repository{s: s, id: rec.ID, generation: state.Generation}, nil
}

// Open implements domain.GitRepositories.
func (s *Repositories) Open(name string) (domain.GitRepository, error) {
	ctx, cancel := background()
	defer cancel()
	r, _, err := s.open(ctx, name)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Rename implements domain.GitRepositories. Only the record has the name. Nothing is left
// to do if the caller changed it already.
func (s *Repositories) Rename(oldName, newName string) error {
	ctx, cancel := background()
	defer cancel()
	return s.store.Transaction(ctx, func(tx domain.Store) error {
		in := &Repositories{engine: s.engine, store: tx, now: s.now}
		from, err := in.record(ctx, oldName)
		if err != nil {
			return err
		}
		to, err := in.record(ctx, newName)
		switch {
		case err != nil:
			return err
		case from == nil && to == nil:
			return noRepo(oldName)
		case from == nil:
			_, _, err := in.open(ctx, newName)
			return err
		case to != nil && to.ID != from.ID:
			return domain.ErrRepoExist
		}
		from.Name = domain.CleanRepoName(newName)
		return tx.UpdateRepo(ctx, from)
	})
}

// Remove implements domain.GitRepositories. From then on nothing can be written, and the
// packs are queued for deletion. The record is the caller's, and has to be there still.
func (s *Repositories) Remove(name string) error {
	ctx, cancel := background()
	defer cancel()
	rec, err := s.record(ctx, name)
	if err != nil || rec == nil {
		return err
	}
	if err := s.store.DeleteGitRepoState(ctx, rec.ID); !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	return nil
}

// SetDescription implements domain.GitRepositories. The record has the description, and no
// tool of Git looks for another one here.
func (s *Repositories) SetDescription(name, _ string) error {
	ctx, cancel := background()
	defer cancel()
	_, _, err := s.open(ctx, name)
	return err
}

// LastModified implements domain.GitRepositories.
func (s *Repositories) LastModified(name string) (time.Time, error) {
	ctx, cancel := background()
	defer cancel()
	_, state, err := s.open(ctx, name)
	if err != nil {
		return time.Time{}, err
	}
	if state.LastModified.IsZero() {
		return time.Time{}, fmt.Errorf("time of the last change of %s: %w", name, fs.ErrNotExist)
	}
	return state.LastModified, nil
}

// SetLastModified implements domain.GitRepositories.
func (s *Repositories) SetLastModified(name string, t time.Time) error {
	ctx, cancel := background()
	defer cancel()
	r, _, err := s.open(ctx, name)
	if err != nil {
		return err
	}
	return s.store.SetGitLastModified(ctx, r.id, r.generation, t)
}

// Size implements domain.GitRepositories. The store knows it, so no object is looked at.
func (s *Repositories) Size(ctx context.Context, name string) (int64, error) {
	r, _, err := s.open(ctx, name)
	if err != nil {
		return 0, err
	}
	packs, err := s.store.ListGitPacks(ctx, r.id, r.generation)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, p := range packs {
		// Without the long offsets that only a pack of more than 2 GiB has.
		size += p.Size + idxNames + p.ObjectCount*28 + 2*checksumSize
	}
	return size, nil
}

// Repository is a repository in object storage, for one generation of it.
type Repository struct {
	s              *Repositories
	id, generation int64
}

// objects returns the objects that the repository has now. The refs have to be read before.
func (r *Repository) objects(ctx context.Context) (*objects, error) {
	packs, err := r.s.store.ListGitPacks(ctx, r.id, r.generation)
	if err != nil {
		return nil, err
	}
	v, err := r.s.engine.View(r.id, r.generation, packs)
	if err != nil {
		return nil, err
	}
	return v.objects(ctx)
}

// at returns the objects together with those that some revisions name, which may be of any
// type.
func (r *Repository) at(ctx context.Context, revs ...string) (*objects, []OID, error) {
	parsed := make([]*revision, len(revs))
	for i, rev := range revs {
		var err error
		if parsed[i], err = r.parseRevision(ctx, rev); err != nil {
			return nil, nil, err
		}
	}
	o, err := r.objects(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]OID, len(revs))
	for i, p := range parsed {
		if ids[i], err = o.object(p); err != nil {
			o.close()
			return nil, nil, err
		}
	}
	return o, ids, nil
}

// atCommits is at for revisions that have to be of commits.
func (r *Repository) atCommits(ctx context.Context, revs ...string) (*objects, []OID, error) {
	o, ids, err := r.at(ctx, revs...)
	if err != nil {
		return nil, nil, err
	}
	for i, id := range ids {
		n, err := o.commit(id)
		if err != nil {
			o.close()
			return nil, nil, err
		}
		ids[i] = n.id
	}
	return o, ids, nil
}

// state returns the state, unless the repository was deleted.
func (r *Repository) state(ctx context.Context) (*domain.GitRepoState, error) {
	s, err := r.s.store.GetGitRepoState(ctx, r.id)
	if err == nil && !s.DeletedAt.IsZero() {
		err = domain.ErrGitRepoDeleted
	}
	return s, err
}

func (r *Repository) refID(ctx context.Context, name string) (string, error) {
	ref, err := r.s.store.GetGitRef(ctx, r.id, name)
	if err != nil {
		return "", err
	}
	return ref.OID, nil
}

// DefaultBranch implements domain.GitRepository.
func (r *Repository) DefaultBranch() string {
	ctx, cancel := background()
	defer cancel()
	s, err := r.state(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(s.HeadTarget, "refs/heads/")
}

// SetDefaultBranch implements domain.GitRepository.
func (r *Repository) SetDefaultBranch(branch string) error {
	ctx, cancel := background()
	defer cancel()
	return r.s.store.SetGitHead(ctx, r.id, r.generation, "refs/heads/"+branch)
}

// RefID implements domain.GitRepository.
func (r *Repository) RefID(ref string) (string, error) {
	ctx, cancel := background()
	defer cancel()
	if ref == "HEAD" {
		return r.findRef(ctx, ref)
	}
	return r.refID(ctx, ref)
}

// below reports whether Git lists a ref for a prefix, which ends where a name between
// slashes does.
func below(ref, prefix string) bool {
	rest, ok := strings.CutPrefix(ref, prefix)
	return ok && (rest == "" || prefix == "" || rest[0] == '/' || strings.HasSuffix(prefix, "/"))
}

func (r *Repository) refs(ctx context.Context, prefix string) ([]domain.GitRef, error) {
	all, err := r.s.store.ListGitRefs(ctx, r.id)
	if err != nil {
		return nil, err
	}
	found := all[:0]
	for _, ref := range all {
		if below(ref.Name, prefix) {
			found = append(found, ref)
		}
	}
	return found, nil
}

// RefIDs implements domain.GitRepository.
func (r *Repository) RefIDs(ctx context.Context, prefix string) (map[string]string, error) {
	refs, err := r.refs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(refs))
	for _, ref := range refs {
		out[ref.Name] = ref.OID
	}
	return out, nil
}

// ListRefs implements domain.GitRepository.
func (r *Repository) ListRefs(ctx context.Context, prefix string) ([]domain.RefInfo, error) {
	refs, err := r.refs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var o *objects
	out := make([]domain.RefInfo, 0, len(refs))
	for _, ref := range refs {
		info := domain.RefInfo{Name: strings.TrimPrefix(ref.Name, prefix), SHA: ref.OID}
		// A branch is always a commit, so no object is needed for it.
		if id, ok := ParseOID(ref.OID); ok && !strings.HasPrefix(ref.Name, "refs/heads/") {
			if o == nil {
				if o, err = r.objects(ctx); err != nil {
					return nil, err
				}
				defer o.close()
			}
			if id, _, err = o.peel(id); err != nil {
				return nil, fmt.Errorf("ref %s: %w", ref.Name, err)
			}
			info.SHA = id.String()
		}
		out = append(out, info)
	}
	return out, nil
}

// BranchTips implements domain.GitRepository.
func (r *Repository) BranchTips(ctx context.Context, branches []string) (map[string]string, error) {
	tips := make(map[string]string, len(branches))
	if len(branches) == 0 {
		return tips, nil
	}
	all, err := r.RefIDs(ctx, "refs/heads/")
	if err != nil {
		return nil, err
	}
	for _, b := range branches {
		if id, ok := all["refs/heads/"+b]; ok {
			tips[b] = id
		}
	}
	return tips, nil
}

// UpdateRefCAS implements domain.GitRepository.
func (r *Repository) UpdateRefCAS(ctx context.Context, ref, newID, oldID string) error {
	newID, oldID = strings.ToLower(newID), strings.ToLower(oldID)
	if oldID == "" {
		oldID = domain.ZeroOID
	}
	if id, ok := ParseOID(newID); ok && newID != domain.ZeroOID {
		if err := r.checkTarget(ctx, ref, id); err != nil {
			return fmt.Errorf("update %s: %w", ref, err)
		}
	}
	return r.swap(ctx, domain.GitRefUpdate{Name: ref, Old: oldID, New: newID})
}

// checkTarget refuses an object that the repository doesn't have, and a branch that isn't a
// commit.
func (r *Repository) checkTarget(ctx context.Context, ref string, id OID) error {
	o, err := r.objects(ctx)
	if err != nil {
		return err
	}
	defer o.close()
	t, _, err := o.stat(id)
	if err == nil && t != Commit && strings.HasPrefix(ref, "refs/heads/") {
		err = &wrongType{id, t, Commit}
	}
	return err
}

func (r *Repository) swap(ctx context.Context, updates ...domain.GitRefUpdate) error {
	return r.s.store.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: r.id, Generation: r.generation, Updates: updates})
}

// DeleteRefCAS implements domain.GitRepository.
func (r *Repository) DeleteRefCAS(ctx context.Context, ref, oldID string) error {
	if oldID == "" || domain.IsZeroHash(oldID) {
		return fmt.Errorf("%w: delete of %s needs the expected old hash", domain.ErrRefConflict, ref)
	}
	return r.swap(ctx, domain.GitRefUpdate{Name: ref, Old: strings.ToLower(oldID), New: domain.ZeroOID})
}

// MigrateRefs implements domain.GitRepository. Refs are rows, whatever the format.
func (r *Repository) MigrateRefs(_ context.Context, refFormat string) (bool, error) {
	return false, domain.ValidateRefFormat(refFormat)
}

// ApplyThroughputConfig implements domain.GitRepository. There are no options of Git here.
func (r *Repository) ApplyThroughputConfig(context.Context) error { return nil }

// Maintain implements domain.GitRepository. Packs are complete and indexed once they are
// published, so there is nothing to do for one repository.
func (r *Repository) Maintain(context.Context) error { return nil }

// LFSURL implements domain.GitRepository.
func (r *Repository) LFSURL() (string, error) {
	ctx, cancel := background()
	defer cancel()
	s, err := r.state(ctx)
	if err != nil {
		return "", err
	}
	return s.LFSURL, nil
}

// SetLFSURL implements domain.GitRepository.
func (r *Repository) SetLFSURL(ctx context.Context, url string) error {
	return r.s.store.SetGitLFSURL(ctx, r.id, r.generation, url)
}
