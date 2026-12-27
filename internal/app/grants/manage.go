package grants

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	maxKey    = 128
	maxToken  = 4096
	maxReason = 1024
	maxID     = 512
	pageSize  = 100

	createOperation = "forge-grant:create"
	revokeOperation = "forge-grant:revoke"
)

// signedIn returns the owner that a person who is signed in themselves is. No
// service, agent or key can be one.
func (s *Service) signedIn(caller domain.Caller) (domain.CredentialOwner, *delegation.Error) {
	if !caller.IsHuman() || caller.Subject == "" {
		return domain.CredentialOwner{}, delegation.Denied("only a person who is signed in can give access")
	}
	if s == nil || s.cfg.Issuer == "" || s.cfg.Issuer == delegation.AgentIssuer {
		return domain.CredentialOwner{}, notHere()
	}
	return domain.CredentialOwner{Issuer: s.cfg.Issuer, Subject: caller.Subject}, nil
}

func checkText(field, text string, limit int) *delegation.Error {
	switch {
	case strings.TrimSpace(text) == "":
		return invalid(field + " is required.")
	case utf8.RuneCountInString(text) > limit:
		return invalid(field + " is too long.")
	}
	return nil
}

// replay is a request with its key.
type replay struct {
	key  domain.ProvisioningKey
	hash string
}

func newReplay(caller domain.Caller, owner domain.CredentialOwner, teamID, operation, key, hash string) replay {
	return replay{key: domain.ProvisioningKey{
		CallerID: caller.Subject, ActorIssuer: owner.Issuer, ActorSubject: owner.Subject, TeamID: teamID, Operation: operation, Key: key,
	}, hash: hash}
}

func (r replay) read(op *domain.ProvisioningOperation, into proto.Message) error {
	if op.RequestHash != r.hash {
		return refuse(codeConflict, "This idempotency key was used for another request.")
	}
	if !op.Done {
		return errors.New("an operation on a grant was saved without its result")
	}
	return wire.Unmarshal([]byte(op.Result), into)
}

// find reads the answer that an earlier equal request got into resp.
func (r replay) find(ctx context.Context, store domain.Store, into proto.Message) (bool, *delegation.Error) {
	op, err := store.LockProvisioning(ctx, r.key)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err == nil {
		err = r.read(op, into)
	}
	return true, refusal(ctx, "look up an idempotency key", err)
}

var errEqual = errors.New("an equal call was faster")

// save stores the answer in the transaction that has the effect.
func (r replay) save(ctx context.Context, tx domain.Store, g *domain.ForgeGrant, status int, answer proto.Message, now func() *domain.ProvisioningOperation) error {
	op := now()
	op.ProvisioningKey, op.RequestHash, op.ResourceID, op.ProjectID = r.key, r.hash, g.ID, g.ProjectID
	created, err := tx.ReserveProvisioning(ctx, op)
	if err != nil {
		return err
	}
	if !created {
		return errEqual
	}
	raw, err := wire.Marshal(answer)
	if err != nil {
		return err
	}
	op.Status, op.Revision, op.Result, op.DoneAt = status, g.Revision, string(raw), op.CreatedAt
	return tx.FinishProvisioning(ctx, op)
}

func (s *Service) newOperation() *domain.ProvisioningOperation {
	return &domain.ProvisioningOperation{ID: uuid.NewString(), CreatedAt: s.cfg.Now()}
}

// Create stores the access that the caller gives, once the forge confirmed the
// account and the repository with their token.
func (s *Service) Create(ctx context.Context, caller domain.Caller, req *combinev1.CreateForgeGrantRequest) (*combinev1.CreateForgeGrantResponse, *delegation.Error) {
	owner, refused := s.signedIn(caller)
	if refused != nil {
		return nil, refused
	}
	for _, r := range []*delegation.Error{checkText("idempotency_key", req.GetIdempotencyKey(), maxKey), checkText("team_id", req.GetTeamId(), maxID)} {
		if r != nil {
			return nil, r
		}
	}
	g := &domain.ForgeGrant{ID: uuid.NewString(), Owner: owner, TeamID: req.GetTeamId(), ProjectID: req.GetProjectId(), State: domain.GrantPending, Revision: 1}
	if refused := s.cfg.Gate.Member(ctx, person(g), g.TeamID, g.ProjectID); refused != nil {
		return nil, refused
	}
	hash, err := delegation.RequestHash(req, "idempotency_key", "token")
	if err != nil {
		return nil, invalid("The body is not a valid request for this call.")
	}
	r := newReplay(caller, owner, g.TeamID, createOperation, req.GetIdempotencyKey(), hash)
	var resp combinev1.CreateForgeGrantResponse
	if found, refused := r.find(ctx, s.cfg.Store, &resp); found || refused != nil {
		return &resp, refused
	}

	target, upstream, refused := s.requested(req, g)
	if refused != nil {
		return nil, refused
	}
	if refused := s.bindAtOnce(ctx, req, g); refused != nil {
		return nil, refused
	}
	token := domain.NewForgeToken("", req.GetToken())
	if refused := s.verify(ctx, g, target, upstream, token); refused != nil {
		return nil, refused
	}

	if g.RepoID != 0 {
		if err := matches(ctx, s.cfg.Store, g, false); err != nil {
			return nil, refusal(ctx, "read a contribution", err)
		}
	}

	g.CreatedAt = s.cfg.Now().Truncate(time.Millisecond) // as it is stored
	g.PendingUntil = g.CreatedAt.Add(domain.GrantPendingTime)
	n := credentials.New{
		Owner: owner, Provider: g.Provider, Purpose: domain.CredentialGrant, Token: token.Reveal(), Repositories: []string{g.Scope}, Until: g.PendingUntil,
	}
	if g.Fork() {
		n.Repositories = append(n.Repositories, g.UpstreamName)
	}
	for _, a := range g.Actions {
		n.Actions = append(n.Actions, string(a))
	}
	if g.RepoID != 0 {
		g.State, n.Operation = domain.GrantActive, operation(g)
	}
	answer := &combinev1.CreateForgeGrantResponse{}
	_, err = s.cfg.Credentials.Create(ctx, n, func(tx domain.Store, c *domain.ForgeCredential) error {
		g.Credential = c.ID
		if g.RepoID != 0 {
			if err := stillThere(ctx, tx, g); err != nil {
				return err
			}
			if err := matches(ctx, tx, g, true); err != nil {
				return err
			}
		}
		answer.Grant = Show(g)
		if err := r.save(ctx, tx, g, 201, answer, s.newOperation); err != nil {
			return err
		}
		return tx.CreateForgeGrant(ctx, g)
	})
	if errors.Is(err, errEqual) {
		_, refused := r.find(ctx, s.cfg.Store, &resp)
		return &resp, refused
	}
	if err != nil {
		return nil, refusal(ctx, "store a grant", err)
	}
	return answer, nil
}

func stillThere(ctx context.Context, tx domain.Store, g *domain.ForgeGrant) error {
	repo, err := tx.GetRepoByID(ctx, g.RepoID)
	if errors.Is(err, domain.ErrRepoNotFound) || errors.Is(err, domain.ErrNotFound) || err == nil && repo.ProjectID != g.ProjectID {
		return delegation.Denied("the repository isn't in this project")
	}
	return err
}

// bindAtOnce is for a repository that exists in Combine already.
func (s *Service) bindAtOnce(ctx context.Context, req *combinev1.CreateForgeGrantRequest, g *domain.ForgeGrant) *delegation.Error {
	if req.GetRepoId() == "" {
		return nil
	}
	id, err := strconv.ParseInt(req.GetRepoId(), 10, 64)
	switch {
	case err != nil || id <= 0 || strconv.FormatInt(id, 10) != req.GetRepoId():
		return invalid("repo_id is not a valid ID.")
	case g.ProjectID == "":
		return invalid("repo_id needs project_id.")
	case g.New:
		// There is no call that would create it for a repository that is here.
		return invalid("new_repository is only for a repository that Combine creates too.")
	}
	g.RepoID = id
	return refusal(ctx, "read a repository", stillThere(ctx, s.cfg.Store, g))
}

// requested reads what the person asks for into g, without asking the forge. The second
// target is the upstream if the first one is a fork.
func (s *Service) requested(req *combinev1.CreateForgeGrantRequest, g *domain.ForgeGrant) (Target, *Target, *delegation.Error) {
	target, upstream, refused := s.requestedTarget(req, g)
	if refused != nil {
		return Target{}, nil, refused
	}
	g.Provider, g.Scope, g.Name = target.Provider, target.Name(), target.Name()
	return target, upstream, nil
}

func (s *Service) requestedTarget(req *combinev1.CreateForgeGrantRequest, g *domain.ForgeGrant) (Target, *Target, *delegation.Error) {
	var none Target
	if t := req.GetToken(); t == "" || len(t) > maxToken || strings.ContainsFunc(t, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return none, nil, invalid("token is missing or not valid.")
	}
	switch req.GetUserEligibility() {
	case combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_OWNER_ONLY:
		g.Eligibility = domain.GrantOwnerOnly
	case combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS:
		g.Eligibility = domain.GrantProjectLeads
	default:
		return none, nil, invalid("user_eligibility must say who may use the access.")
	}
	for _, p := range req.GetAllowedActions() {
		a := domain.ForgeGrantAction("")
		for known, v := range protoActions {
			if v == p {
				a = known
			}
		}
		if a == "" || g.Allows(a) {
			return none, nil, invalid("allowed_actions has an unknown action, or one twice.")
		}
		g.Actions = append(g.Actions, a)
	}
	if len(g.Actions) == 0 {
		return none, nil, invalid("allowed_actions is required.")
	}

	var target Target
	var upstream *Target
	ok := false
	switch t := req.GetTarget().(type) {
	case *combinev1.CreateForgeGrantRequest_RepositoryUrl:
		if target, ok = s.ParseURL(t.RepositoryUrl); !ok {
			return none, nil, invalid("repository_url must be the HTTPS address, without credentials, of a repository on a forge that is configured here.")
		}
	case *combinev1.CreateForgeGrantRequest_NewRepository:
		g.New = true
		u, clean := cleanURL(t.NewRepository.GetForgeUrl())
		if !clean || strings.Trim(u.Path, "/") != "" {
			return none, nil, invalid("new_repository.forge_url must be the HTTPS origin of a forge that is configured here.")
		}
		if target, ok = s.target(s.provider(u), t.NewRepository.GetNamespace()+"/"+t.NewRepository.GetName()); !ok {
			return none, nil, invalid("new_repository must name a repository on a forge that is configured here.")
		}
		for v, p := range visibilities {
			if p == t.NewRepository.GetVisibility() {
				g.Visibility = v
			}
		}
		if g.Visibility == "" {
			return none, nil, invalid("new_repository.visibility is required.")
		}
	case *combinev1.CreateForgeGrantRequest_Fork:
		up, known := s.ParseURL(t.Fork.GetUpstreamUrl())
		if target, ok = s.ParseURL(t.Fork.GetForkUrl()); !ok || !known || up.Provider != target.Provider {
			return none, nil, invalid("fork needs the HTTPS addresses, without credentials, of two repositories on the same forge, which is configured here.")
		}
		if g.Allows(domain.GrantMerge) {
			return none, nil, invalid("Merging is not for a fork: the upstream maintainers decide.")
		}
		upstream = &up
	default:
		return none, nil, invalid("A target is required.")
	}
	if g.New != g.Allows(domain.GrantCreateRepository) {
		return none, nil, invalid("Creating a repository is allowed only and always with new_repository.")
	}
	return target, upstream, nil
}

// verify asks the forge, with the token only, for the account and the repository.
func (s *Service) verify(ctx context.Context, g *domain.ForgeGrant, target Target, upstream *Target, token domain.ForgeToken) *delegation.Error {
	forge, err := s.cfg.Forge(target.Provider)
	if err != nil {
		return failed(ctx, "use a forge", err)
	}
	ctx = domain.WithForgeToken(ctx, token)
	account, err := forge.GetAccount(ctx, target.Ref)
	if err != nil {
		return given(ctx, err)
	}
	if account.ID == "" || account.Login == "" {
		return consent("The forge doesn't say whose token this is.")
	}
	g.AccountID, g.AccountLogin = account.ID, account.Login
	if g.New {
		return nil // whether the name is free is checked right before it is created
	}
	repo, err := forge.GetRepo(ctx, target.Ref)
	if err != nil {
		return given(ctx, err)
	}
	full := name(repo.Ref)
	if repo.ID == "" || visibilities[repo.Visibility] == 0 || !domain.ValidForgeRepository(full) {
		return refuse(codeUnavailable, "The forge doesn't say enough about the repository.")
	}
	if writes(g) && !repo.CanPush {
		return consent("The account of this token may not push to the repository.")
	}
	g.ForgeRepoID, g.Name, g.Scope, g.Visibility, g.DefaultBranch = repo.ID, full, full, repo.Visibility, repo.DefaultBranch
	if upstream != nil {
		return s.verifyFork(ctx, g, *upstream, forge, repo)
	}
	return nil
}

// given is forgeError for a token that isn't stored yet.
func given(ctx context.Context, err error) *delegation.Error {
	var gone *goneError
	if err = forgeError(ctx, err); errors.As(err, &gone) {
		return consent("The forge doesn't accept the token, or the token can't reach the repository.")
	}
	return refusal(ctx, "ask a forge", err)
}

// List returns the grants of the caller, newest first.
func (s *Service) List(ctx context.Context, caller domain.Caller, after string) (*combinev1.ListForgeGrantsResponse, *delegation.Error) {
	owner, refused := s.signedIn(caller)
	if refused != nil {
		return nil, refused
	}
	if len(after) > maxKey {
		return nil, invalid("page_token is not valid.")
	}
	list, err := s.cfg.Store.ListForgeGrants(ctx, owner, after, pageSize+1)
	if err != nil {
		return nil, failed(ctx, "list grants", err)
	}
	resp := &combinev1.ListForgeGrantsResponse{}
	if len(list) > pageSize {
		list = list[:pageSize]
		resp.NextPageToken = list[pageSize-1].ID
	}
	for _, g := range list {
		if g.Overdue(s.cfg.Now()) {
			if g, err = s.endIf(ctx, g.ID, domain.GrantInvalidated, reasonExpired, func(g *domain.ForgeGrant) bool { return g.Overdue(s.cfg.Now()) }, nil); err != nil {
				return nil, failed(ctx, "end a grant", err)
			}
		}
		resp.Grants = append(resp.Grants, Show(g))
	}
	return resp, nil
}

// Revoke ends a grant of the caller. It works for whoever is the owner, also after
// they left the team.
func (s *Service) Revoke(ctx context.Context, caller domain.Caller, id string, req *combinev1.RevokeForgeGrantRequest) (*combinev1.RevokeForgeGrantResponse, *delegation.Error) {
	owner, refused := s.signedIn(caller)
	if refused != nil {
		return nil, refused
	}
	if refused := checkText("idempotency_key", req.GetIdempotencyKey(), maxKey); refused != nil {
		return nil, refused
	}
	if utf8.RuneCountInString(req.GetReason()) > maxReason {
		return nil, invalid("reason is too long.")
	}
	g, err := s.cfg.Store.LockForgeGrant(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, failed(ctx, "read a grant", err)
	}
	if err != nil || g.Owner != owner {
		return nil, delegation.Denied("no such grant of this person")
	}
	hash, err := delegation.RequestHash(req, "idempotency_key")
	if err != nil {
		return nil, invalid("The body is not a valid request for this call.")
	}
	r := newReplay(caller, owner, g.TeamID, revokeOperation, req.GetIdempotencyKey(), id+":"+hash)
	var resp combinev1.RevokeForgeGrantResponse
	if found, refused := r.find(ctx, s.cfg.Store, &resp); found || refused != nil {
		return &resp, refused
	}
	reason := strings.TrimSpace(req.GetReason())
	if reason == "" {
		reason = "Its owner ended it."
	}
	answer := &combinev1.RevokeForgeGrantResponse{}
	_, err = s.end(ctx, id, domain.GrantRevoked, reason, func(tx domain.Store, g *domain.ForgeGrant) error {
		answer.Grant = Show(g)
		return r.save(ctx, tx, g, 200, answer, s.newOperation)
	})
	if errors.Is(err, errEqual) {
		_, refused := r.find(ctx, s.cfg.Store, &resp)
		return &resp, refused
	}
	if err != nil {
		return nil, refusal(ctx, "end a grant", err)
	}
	return answer, nil
}
