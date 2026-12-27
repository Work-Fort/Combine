package provisioning

import (
	"context"
	"errors"
	"strconv"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

// CreateRepo creates a repository in Combine, with the person of the context as
// its creator. answer turns it into what the API shows.
func (s *Service) CreateRepo(ctx context.Context, caller auth.Identity, req *combinev1.ProvisionRepoRequest, answer func(*domain.Repo) *combinev1.Repo) (*combinev1.ProvisionRepoResponse, *delegation.Error) {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	req = proto.CloneOf(req)
	name := utils.SanitizeRepo(req.GetRepo().GetName())
	if name == "" || req.GetProjectId() == "" {
		return nil, invalid("repo.name and project_id are required.")
	}
	req.Repo.Name = name
	if s == nil {
		return nil, unavailable("This server can't do this.")
	}

	ask := delegation.Request{Operation: delegation.CreateRepo, Claim: claim, ProjectID: req.GetProjectId(), Target: name}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, ask); refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, claim, delegation.CreateRepo, req)
	if refused != nil {
		return nil, refused
	}
	for range maxTries {
		op, refused := s.find(ctx, c)
		if refused != nil {
			return nil, refused
		}
		if op == nil || !op.Done {
			if refused := checkRepo(req); refused != nil {
				return nil, refused
			}
			if _, refused := s.cfg.Gate.ConfirmAudience(ctx, caller, ask, req.GetRequestedAudience(), req.GetExpectedAudienceDigest()); refused != nil {
				return nil, refused
			}
			if op, refused = s.reserve(ctx, c, c.operation("", name, req.GetProjectId())); refused != nil {
				return nil, refused
			}
		}
		if !op.Done {
			if op, refused = s.createRepo(ctx, c, op, req, answer); refused != nil {
				return nil, refused
			}
		}
		if op != nil {
			var resp combinev1.ProvisionRepoResponse
			return &resp, replay(ctx, op, &resp)
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

// checkRepo refuses what this version can't create, or never may.
func checkRepo(req *combinev1.ProvisionRepoRequest) *delegation.Error {
	repo := req.GetRepo()
	if repo.GetAllowTrunkPush() || repo.GetAllowTrunkForcePush() {
		return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED, "Pushes to the main branch of the upstream would go around the merge policy.")
	}
	if err := utils.ValidateRepo(repo.GetName()); err != nil || utils.SanitizeRepo(repo.GetName()) != repo.GetName() {
		return invalid("This can't be the name of a repository.")
	}
	if refused := supportedAudience(req.GetRequestedAudience(), repo.GetPrivate()); refused != nil {
		return refused
	}
	if !domain.MergeCeiling(req.GetMergePolicy()).Known() {
		return invalid("merge_policy must say who may merge into the main branch.")
	}
	if repo.GetUpstream() != "" || req.GetForgeGrantId() != "" {
		return unavailable("This server can't create a repository on another forge for a person yet.")
	}
	if len(repo.GetPublicBranches()) > 0 || len(repo.GetPublicTags()) > 0 || repo.GetSyncMode() != "" || repo.GetUpstreamEvents() || repo.GetReleaseWorkflow() != "" {
		return invalid("The settings for an upstream need repo.upstream.")
	}
	return nil
}

// createRepo does the work for the reserved operation op, or goes on with it. It
// returns the finished operation, or nil if the call has to start again.
func (s *Service) createRepo(ctx context.Context, c *call, op *domain.ProvisioningOperation, req *combinev1.ProvisionRepoRequest, answer func(*domain.Repo) *combinev1.Repo) (*domain.ProvisioningOperation, *delegation.Error) {
	name := op.RepoName
	undo := func(tx domain.Store) error { return s.withdraw(ctx, tx, op) }
	creator, err := s.creator(ctx, c.claim.Actor.ID)
	if err != nil {
		return nil, failed(ctx, "look up the creator", err)
	}
	var staged domain.StagedRepo
	format, err := s.cfg.RefFormat(ctx)
	if err == nil {
		staged, err = s.cfg.Files.Stage(ctx, op.ID, req.GetRepo().GetDescription(), format)
	}
	if err != nil {
		if _, refused := s.settle(ctx, c, op, undo); refused != nil {
			return nil, refused
		}
		return nil, failed(ctx, "prepare a repository", err)
	}
	defer func() { s.clean(ctx, s.cfg.Files.Discard(staged)) }()

	var done *domain.ProvisioningOperation
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		now, err := lock(ctx, tx, c, op)
		if err != nil {
			return err
		}
		if now.Done {
			done = now
			return nil
		}
		repo := &domain.Repo{
			Name: name, Description: req.GetRepo().GetDescription(), ProjectName: req.GetRepo().GetProjectName(),
			ProjectID: req.GetProjectId(), Private: req.GetRepo().GetPrivate(), IdentityID: creator,
		}
		if err := tx.CreateRepo(ctx, repo); err != nil {
			return err
		}
		if err := tx.SetMergeCeiling(ctx, domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: domain.MergeCeiling(req.GetMergePolicy()), At: time.Now()}); err != nil {
			return err
		}
		if err := tx.SetRepoOrigin(ctx, repo.ID, domain.RepoOrigin{Issuer: c.claim.Issuer, Subject: c.claim.Actor.ID, Run: c.runID()}); err != nil {
			return err
		}
		use, err := tx.LockRepoUse(ctx, repo.ID)
		if err != nil {
			return err
		}
		if repo, err = tx.GetRepoByID(ctx, repo.ID); err != nil {
			return err
		}

		// Whatever is at the name has no record. It is only replaced if an earlier
		// try of this operation made it, and never adopted.
		maker, exists, err := s.cfg.Files.MadeBy(name)
		if err != nil {
			return err
		}
		if exists {
			if maker != op.ID {
				return domain.ErrRepoExist
			}
			if err := s.cfg.Files.Withdraw(op.ID, name); err != nil {
				return err
			}
		}
		resp := &combinev1.ProvisionRepoResponse{Repo: answer(repo), Revision: use.Revision}
		if err := finish(ctx, tx, now, statusCreated, strconv.FormatInt(repo.ID, 10), use.Revision, resp); err != nil {
			return err
		}
		// Last, so that hardly anything can fail after it.
		if err := s.cfg.Files.Publish(staged, name); err != nil {
			return err
		}
		done = now
		return nil
	})
	if err == nil {
		s.cfg.Forget(name)
		return done, nil
	}
	saved, refused := s.settle(ctx, c, op, undo)
	switch {
	case refused != nil:
		return nil, refused
	case saved != nil:
		s.cfg.Forget(name)
		return saved, nil
	case errors.Is(err, errAgain):
		return nil, nil
	case errors.Is(err, domain.ErrRepoExist), errors.Is(err, domain.ErrAlreadyExists):
		return nil, nameTaken()
	}
	if refused := asRefusal(err); refused != nil {
		return nil, refused
	}
	return nil, failed(ctx, "create a repository", err)
}

// creator returns the stored identity of a person, or nil if they never signed in
// here. RepoOrigin has them in any case.
func (s *Service) creator(ctx context.Context, subject string) (*string, error) {
	id, err := s.cfg.Store.GetIdentityByID(ctx, subject)
	if errors.Is(err, domain.ErrIdentityNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id.ID, nil
}

// place is the repository that a call is about, as far as it is known: it may be
// gone already.
type place struct {
	name, projectID string
	use             *domain.RepoUse
}

// placeOf looks the repository up, for the check of the actor.
func (s *Service) placeOf(ctx context.Context, repoID int64) (place, *delegation.Error) {
	use, err := s.cfg.Store.LockRepoUse(ctx, repoID)
	if err == nil {
		return place{name: use.Name, projectID: use.ProjectID, use: use}, nil
	}
	if errors.Is(err, domain.ErrRepoNotFound) {
		return s.placeFrom(ctx, delegation.CreateRepo, repoID)
	}
	return place{}, failed(ctx, "look up a repository", err)
}

// placeFrom is placeOf for a resource that is gone, from its creation.
func (s *Service) placeFrom(ctx context.Context, operation delegation.Operation, resourceID int64) (place, *delegation.Error) {
	op, err := s.cfg.Store.FindProvisioning(ctx, operation.Permission, strconv.FormatInt(resourceID, 10))
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return place{}, nil
	case err != nil:
		return place{}, failed(ctx, "look up how something was created", err)
	}
	return place{name: op.RepoName, projectID: op.ProjectID}, nil
}

func parseID(field, raw string) (int64, *delegation.Error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, invalid(field + " is not a valid ID.")
	}
	return id, nil
}

// checkExpected requires what every cleanup needs.
func checkExpected(key string, revision int64) *delegation.Error {
	if refused := checkKey("expected_idempotency_key", key); refused != nil {
		return refused
	}
	if revision <= 0 {
		return invalid("expected_revision is required.")
	}
	return nil
}

// createdBy refuses unless the call with the expected key created the resource.
func createdBy(ctx context.Context, tx domain.Store, c *call, creation delegation.Operation, key, resourceID string) error {
	op, err := tx.LockProvisioning(ctx, keyOf(c.caller, c.claim, creation, key))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if err != nil || !op.Done || op.ResourceID != resourceID {
		return changed("It was not created with this key.")
	}
	return nil
}

// DeleteRepo removes a repository that the same run created, if nobody used or
// changed it.
func (s *Service) DeleteRepo(ctx context.Context, caller auth.Identity, req *combinev1.ConditionalDeleteRepoRequest) (*combinev1.ConditionalDeleteRepoResponse, *delegation.Error) {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	id, refused := parseID("repo_id", req.GetRepoId())
	if refused != nil {
		return nil, refused
	}
	if s == nil {
		return nil, unavailable("This server can't do this.")
	}
	at, refused := s.placeOf(ctx, id)
	if refused != nil {
		return nil, refused
	}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, delegation.Request{Operation: delegation.DeleteRepo, Claim: claim, ProjectID: at.projectID, Target: at.name}); refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, claim, delegation.DeleteRepo, req)
	if refused != nil {
		return nil, refused
	}
	for range maxTries {
		op, refused := s.find(ctx, c)
		if refused != nil {
			return nil, refused
		}
		if op == nil {
			if refused := checkExpected(req.GetExpectedIdempotencyKey(), req.GetExpectedRevision()); refused != nil {
				return nil, refused
			}
			if op, refused = s.reserve(ctx, c, c.operation(req.GetRepoId(), at.name, at.projectID)); refused != nil {
				return nil, refused
			}
		}
		if !op.Done {
			if op, refused = s.deleteRepo(ctx, c, op, id, req); refused != nil {
				return nil, refused
			}
		}
		if op != nil {
			var resp combinev1.ConditionalDeleteRepoResponse
			return &resp, replay(ctx, op, &resp)
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

func (s *Service) deleteRepo(ctx context.Context, c *call, op *domain.ProvisioningOperation, id int64, req *combinev1.ConditionalDeleteRepoRequest) (*domain.ProvisioningOperation, *delegation.Error) {
	var done *domain.ProvisioningOperation
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		now, err := lock(ctx, tx, c, op)
		if err != nil {
			return err
		}
		if now.Done {
			done = now
			return nil
		}
		// An earlier try may have been cut off before it was saved.
		if err := s.cfg.Files.Restore(op.ID, op.RepoName); err != nil {
			return err
		}
		if err := createdBy(ctx, tx, c, delegation.CreateRepo, req.GetExpectedIdempotencyKey(), req.GetRepoId()); err != nil {
			return err
		}
		resp := &combinev1.ConditionalDeleteRepoResponse{RepoId: req.GetRepoId()}
		// From here on nothing can start to use it: that needs this row.
		use, err := tx.LockRepoUse(ctx, id)
		switch {
		case errors.Is(err, domain.ErrRepoNotFound):
			resp.AlreadyRemoved = true
		case err != nil:
			return err
		default:
			if err := s.checkUnused(ctx, tx, use, req.GetExpectedRevision()); err != nil {
				return err
			}
			if err := tx.DeleteRepoByName(ctx, use.Name); err != nil {
				return err
			}
		}
		if err := finish(ctx, tx, now, statusOK, req.GetRepoId(), req.GetExpectedRevision(), resp); err != nil {
			return err
		}
		if use != nil {
			// Last, and undone if the transaction isn't saved.
			if err := s.cfg.Files.Retire(op.ID, use.Name); err != nil {
				return err
			}
		}
		done = now
		return nil
	})
	if err != nil {
		saved, refused := s.settle(ctx, c, op, func(domain.Store) error { return s.cfg.Files.Restore(op.ID, op.RepoName) })
		switch {
		case refused != nil:
			return nil, refused
		case saved != nil:
			done = saved
		case errors.Is(err, errAgain):
			return nil, nil
		case asRefusal(err) != nil:
			return nil, asRefusal(err)
		default:
			return nil, failed(ctx, "remove a repository", err)
		}
	}
	s.cfg.Forget(op.RepoName)
	s.clean(ctx, s.cfg.Files.Clean(op.ID))
	return done, nil
}

func (s *Service) checkUnused(ctx context.Context, tx domain.Store, use *domain.RepoUse, revision int64) error {
	if use.Revision != revision {
		return changed("The repository was changed since it was created.")
	}
	hooks, err := tx.ListWebhooksByRepoID(ctx, use.RepoID)
	if err != nil {
		return err
	}
	refs, err := s.cfg.Files.HasRefs(ctx, use.Name)
	if err != nil {
		return err
	}
	if use.Used || refs || len(hooks) > 0 {
		return inUse("The repository is or was used.")
	}
	return nil
}
