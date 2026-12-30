package delegation

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Config is what a Gate works with.
type Config struct {
	Policies domain.Policies
	Store    domain.Store
	// Issuer is the issuer that the tokens of people carry, exactly. Without it
	// nobody can be acted for but agents.
	Issuer string
	// Refresh asks Hive for its teams at once. It may be nil.
	Refresh func(context.Context) error
	// Leads asks Hive who the Leads of projects are. Only they can be acted for among
	// agents. It is nil without a Hive: then no agent can.
	Leads domain.ProjectLeadDirectory
	// History asks Hive in which order it created its teams. Without it no setup grant
	// is issued, but those that were issued count.
	History domain.TeamHistory
}

// Gate decides about calls on behalf of others. A nil *Gate refuses all.
type Gate struct{ cfg Config }

// NewGate returns a Gate.
func NewGate(cfg Config) *Gate { return &Gate{cfg: cfg} }

// Operation is something that a service may do on behalf of someone else.
type Operation struct {
	// Permission is what the service needs, one of domain.CapDelegate*.
	Permission string
	// Context is the only context that the operation takes.
	Context ContextKind
	// May decides whether the actor may do it now, by their own rights.
	May func(*Grant) bool
	// TakesAway is for a call that only takes rights away. It is allowed whatever
	// happened to the person since they asked for it: the caller stored that.
	TakesAway bool
	// OwnOutcome is for a call that only reads what the actor started. The caller
	// checks that. An agent may still read it when it is no Lead any more: that is how
	// it learns why its work was refused.
	OwnOutcome bool
}

// The operations of the routes in combine/v1/repo_provisioning.proto.
var (
	// PreviewRepo needs no right to create, because the answer says whether the
	// person has it. But only members of the team, and those who may create
	// anywhere, may know about the team.
	PreviewRepo = Operation{Permission: domain.CapDelegateRepoPreview, Context: PreviewContext, May: func(g *Grant) bool {
		return g.Rules.HasMember(g.Claim.TeamID, g.Claim.Actor) || g.MayCreate()
	}}
	// DeleteRepo and DeleteWebhook undo what a run created for the same person: the
	// replay key makes sure of that. Whoever may create here may do it.
	CreateRepo    = Operation{Permission: domain.CapDelegateRepoCreate, Context: ExecutionContext, May: (*Grant).MayCreate}
	DeleteRepo    = Operation{Permission: domain.CapDelegateRepoConditionalDelete, Context: ExecutionContext, May: (*Grant).MayCreate}
	DeleteWebhook = Operation{Permission: domain.CapDelegateWebhookConditionalDelete, Context: ExecutionContext, May: (*Grant).MayCreate}

	// An import is only for the person that it was started for. The replay key and
	// the import itself make sure of that.
	StartImport  = Operation{Permission: domain.CapDelegateImportStart, Context: ExecutionContext, May: (*Grant).MayCreate}
	CancelImport = Operation{Permission: domain.CapDelegateImportCancel, Context: ExecutionContext, May: (*Grant).MayCreate}
	ResumeImport = Operation{Permission: domain.CapDelegateImportResume, Context: ExecutionContext, May: (*Grant).MayCreate}
	// ReadImport is for members of the team too, like a preview.
	ReadImport = Operation{Permission: domain.CapDelegateImportStatus, Context: ExecutionContext, May: PreviewRepo.May}
)

// CreateWebhook needs webhook:admin on the repository. The person that a run
// created the repository for doesn't have that by the usual rules, so sameRun lets
// them add the webhooks of that very run, if they may still create here.
func CreateWebhook(sameRun bool) Operation {
	return Operation{Permission: domain.CapDelegateWebhookCreate, Context: ExecutionContext, May: func(g *Grant) bool {
		if g.ProjectID == "" || g.Target == "" {
			return false
		}
		return g.Rules.Allows(g.Actor, "webhook:admin", g.Target, "") || sameRun && g.MayCreate()
	}}
}

// The operations of the routes in combine/v1/workflow_action.proto. Each needs the
// actor's usual right on the branch, as if they did it themselves.

// PublishBranch is for a branch on a forge, or for its default branch.
func PublishBranch(branch string, isDefault bool) Operation {
	return Operation{Permission: domain.CapDelegateWorkflowPublish, Context: WorkflowContext, May: func(g *Grant) bool {
		if isDefault {
			return g.has("repo:write", branch)
		}
		return g.has("pr:write", branch) || g.has("repo:admin", "")
	}}
}

// OpenPullRequest is for a pull request into base on a forge.
func OpenPullRequest(base string) Operation {
	return Operation{Permission: domain.CapDelegateWorkflowOpenPR, Context: WorkflowContext, May: func(g *Grant) bool { return g.has("pr:write", base) }}
}

// UpdatePullRequest is for the text of a pull request into base on a forge.
func UpdatePullRequest(base string) Operation {
	return Operation{Permission: domain.CapDelegateWorkflowUpdatePR, Context: WorkflowContext, May: func(g *Grant) bool { return g.has("pr:write", base) }}
}

// Merge is for a pull request into base, here or on a forge.
func Merge(base string) Operation {
	return Operation{Permission: domain.CapDelegateWorkflowMerge, Context: WorkflowContext, May: func(g *Grant) bool { return g.has("pr:merge", base) }}
}

var (
	// ReadWorkflowAction needs no right on the repository: only whoever started an
	// action may read it, see workflow.Service.Status.
	ReadWorkflowAction = Operation{Permission: domain.CapDelegateWorkflowStatus, Context: WorkflowContext, May: PreviewRepo.May, OwnOutcome: true}
	RevokePublication  = Operation{Permission: domain.CapDelegateWorkflowRevoke, Context: RevocationContext, TakesAway: true}
)

// has reports whether the actor has a right on a branch of the target, which is in a
// project.
func (g *Grant) has(capability, branch string) bool {
	return g.ProjectID != "" && g.Target != "" && g.Rules.Allows(g.Actor, capability, g.Target, branch)
}

// Request is one call.
type Request struct {
	Operation Operation
	Claim     Claim
	// ProjectID is the Hive project that the call names or that its target belongs
	// to. It is empty if there is none yet.
	ProjectID string
	// Target is what the call is about: for a new repository, its name.
	Target string
}

// Grant is an allowed call. It holds for this call only: a replay asks again.
type Grant struct {
	Request
	// Rules is what the decision was made by.
	Rules domain.Rules
	// Actor has the actor's own rights, never those of the service.
	Actor domain.Caller
}

// MayCreate reports whether the actor may create the repository Target in the
// team, for the project if there is one.
func (g *Grant) MayCreate() bool {
	return g.Rules.MayCreateIn(g.Actor, g.Target, g.Claim.TeamID, g.ProjectID)
}

// Authorize makes the six checks of the contract for one call of caller, a
// verified identity. Call it for every call, replays included, before anything
// else. It records the outcome with both identities.
func (g *Gate) Authorize(ctx context.Context, caller domain.Caller, req Request) (*Grant, *Error) {
	return g.authorize(ctx, caller, req, false)
}

// Again makes the same checks for work that Authorize allowed and that runs only now.
// It records only a refusal. An agent that is no Lead any more gets CONSENT_MISSING.
func (g *Gate) Again(ctx context.Context, caller domain.Caller, req Request) (*Grant, *Error) {
	return g.authorize(ctx, caller, req, true)
}

func (g *Gate) authorize(ctx context.Context, caller domain.Caller, req Request, again bool) (*Grant, *Error) {
	if g == nil || g.cfg.Policies == nil {
		return nil, denied("this server does not act for others")
	}
	if req.Claim.kind != req.Operation.Context {
		return nil, invalidContext("This call takes another context.")
	}
	// Rights from an earlier try don't count, nor those of a moment ago.
	rules := g.cfg.Policies.Latest(ctx)
	// Before anything about the team or the actor, so that a caller without the
	// right learns nothing. It isn't recorded either: anyone could fill the trail.
	// For setup operations, something for another team is enough to go on: only then
	// may the call cost a request to Hive.
	setup, err := g.setupPath(ctx, rules, caller, req.Operation.Permission)
	if err == nil && setup == nil && !mayDelegate(rules, caller, req) {
		err = denied("the service has no " + req.Operation.Permission + " for this team")
	}
	if err != nil {
		g.log(ctx, caller, req, err)
		return nil, err
	}

	grant, refused := g.authorizeActor(ctx, rules, caller, req, again, setup)
	if again && refused == nil {
		return grant, nil
	}
	if err := g.record(ctx, caller, req, refused); err != nil {
		log.FromContext(ctx).Error("cannot record a call on behalf of someone else, so it is refused", "err", err)
		return nil, unavailable("This can't be recorded now, so it wasn't done. Try again.", "no audit record")
	}
	if refused != nil {
		return nil, refused
	}
	return grant, nil
}

// PersonID names the caller as the contexts of calls for them do. It is empty if the
// caller isn't a person that this server can know.
func (g *Gate) PersonID(caller domain.Caller) domain.CredentialOwner {
	if g == nil || g.cfg.Issuer == "" || g.cfg.Issuer == AgentIssuer || !caller.IsHuman() ||
		caller.Principal.Kind != domain.PrincipalUser || caller.Principal.ID == "" {
		return domain.CredentialOwner{}
	}
	return domain.CredentialOwner{Issuer: g.cfg.Issuer, Subject: caller.Principal.ID}
}

// PersonForTeam decides about a call that a person makes directly, to prepare the
// repository name of a team. It needs a member of the team, or somebody who may
// create it there. The call that creates it is checked by Authorize.
func (g *Gate) PersonForTeam(ctx context.Context, caller domain.Caller, teamID, name string) (domain.CredentialOwner, *Error) {
	owner := g.PersonID(caller)
	if owner == (domain.CredentialOwner{}) || g.cfg.Policies == nil {
		return owner, denied("only a person can do this, signed in directly")
	}
	rules := g.cfg.Policies.Latest(ctx)
	if !rules.HasTeam(teamID) {
		var err error
		if rules, err = g.refresh(ctx); err != nil {
			log.FromContext(ctx).Warn("cannot refresh the teams from Hive", "err", err)
		}
		if !rules.HasTeam(teamID) {
			return owner, unavailable("Combine doesn't know this team yet. Try again.", "team missing in the directory")
		}
	}
	if !rules.HasMember(teamID, caller.Principal) && !rules.MayCreateIn(caller, name, teamID, "") {
		return owner, denied("the person has nothing to do with this team")
	}
	return owner, nil
}

func mayDelegate(rules domain.Rules, caller domain.Caller, req Request) bool {
	return rules.MayDelegate(caller, req.Operation.Permission, req.Claim.TeamID)
}

// authorizeActor makes the checks after the one of the caller.
// setup is nil unless the operation is one of setup grants. Then the permission of the
// caller for this very team is only checked at the end.
func (g *Gate) authorizeActor(ctx context.Context, rules domain.Rules, caller domain.Caller, req Request, again bool, setup *setupPath) (*Grant, *Error) {
	who := req.Claim.Actor
	switch {
	case who.Kind == domain.PrincipalAgent && req.Claim.Issuer != AgentIssuer:
		return nil, denied("an agent has the issuer " + AgentIssuer)
	case who.Kind == domain.PrincipalUser && (g.cfg.Issuer == "" || g.cfg.Issuer == AgentIssuer || req.Claim.Issuer != g.cfg.Issuer):
		return nil, denied("the issuer is not the one of this server's people")
	}

	if (setup == nil || mayDelegate(rules, caller, req)) && (req.Operation.TakesAway || req.Operation.OwnOutcome && who.Kind == domain.PrincipalAgent) {
		return &Grant{Request: req, Rules: rules}, nil
	}
	if who.Kind == domain.PrincipalAgent {
		// Before what the copy of the teams here says, because this is newer.
		if refused := g.lead(ctx, req.Claim, req.ProjectID, again); refused != nil {
			return nil, refused
		}
	}

	var snap *domain.TeamSnapshot
	if !known(rules, req) {
		var err error
		if rules, snap, err = g.reread(ctx, setup); err != nil {
			log.FromContext(ctx).Warn("cannot refresh the teams from Hive", "err", err)
			snap = nil
		}
		if setup == nil && !mayDelegate(rules, caller, req) {
			return nil, denied("the service lost " + req.Operation.Permission)
		}
		if !known(rules, req) {
			return nil, missingTeam()
		}
	}
	grant, refused := g.checkActor(ctx, rules, req)
	if refused != nil || mayDelegate(rules, caller, req) {
		return grant, refused
	}
	if setup == nil {
		return nil, denied("the service lost " + req.Operation.Permission)
	}
	return g.setupGrant(ctx, caller, grant, setup, snap)
}

// known reports whether Combine has the team of a call, and its project if there is one.
func known(rules domain.Rules, req Request) bool {
	return rules.HasTeam(req.Claim.TeamID) && (req.ProjectID == "" || rules.HasProject(req.ProjectID))
}

// checkActor requires that the project belongs to the team and that the actor may do it
// themselves. It says nothing about the service.
func (g *Gate) checkActor(ctx context.Context, rules domain.Rules, req Request) (*Grant, *Error) {
	if req.ProjectID != "" && rules.Owner(req.ProjectID).TeamID != req.Claim.TeamID {
		return nil, denied("the project belongs to another team")
	}
	actor, refused := g.actor(ctx, rules, req)
	if refused != nil {
		return nil, refused
	}
	grant := &Grant{Request: req, Rules: rules, Actor: actor}
	if req.Operation.May == nil || !req.Operation.May(grant) {
		return nil, denied("the actor has no right to do this")
	}
	return grant, nil
}

// actor returns the actor with their own rights, once Hive's data confirms the
// kind that the context claims.
func (g *Gate) actor(ctx context.Context, rules domain.Rules, req Request) (domain.Caller, *Error) {
	who := req.Claim.Actor
	isPerson, isAgent := rules.Kinds(who.ID)
	stored, err := g.cfg.Store.GetIdentityByID(ctx, who.ID)
	if err != nil && !errors.Is(err, domain.ErrIdentityNotFound) {
		log.FromContext(ctx).Error("cannot look up whom a service acts for", "err", err)
		return domain.Caller{}, unavailable("Combine can't look this person or agent up now. Try again.", "store error")
	}
	if isPerson && (isAgent || stored != nil && stored.Type == domain.IdentityTypeAgent) {
		return domain.Caller{}, denied("the ID belongs to a person and to an agent")
	}

	if who.Kind == domain.PrincipalAgent {
		if !isAgent {
			return domain.Caller{}, denied("Hive has no such agent")
		}
		return domain.Caller{Subject: who.ID, Username: who.ID, NameTrust: domain.NameVouched, Principal: who}, nil
	}

	if !isPerson {
		return domain.Caller{}, denied("Hive has no such person")
	}
	// As if they were signed in, but without the groups of their token.
	id, err := rules.Person(ctx, who.ID)
	if err != nil {
		return domain.Caller{}, denied("the person can't be resolved: " + err.Error())
	}
	return id, nil
}

// StillLead asks Hive again, right before a write, whether the agent of an allowed call
// is a Lead of the project. People need no such check.
func (g *Gate) StillLead(ctx context.Context, c Claim, projectID string) *Error {
	if c.Actor.Kind != domain.PrincipalAgent {
		return nil
	}
	if g == nil {
		return denied("this server does not act for others")
	}
	return g.lead(ctx, c, projectID, true)
}

// lead requires that the agent is a Lead of exactly this project of the team, by what
// Hive says at this moment. The project that it works on now doesn't matter, and
// working on this one gives it nothing. running is for work that was allowed before.
func (g *Gate) lead(ctx context.Context, c Claim, projectID string, running bool) *Error {
	err := domain.CheckTeamProjectLead(ctx, g.cfg.Leads, c.Actor, c.TeamID, projectID)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrProjectLeadsUnavailable):
		return unavailable("Combine can't check who is a Lead of the project now. Try again.", "Hive can't say who is a Lead")
	case running:
		return &Error{
			Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING,
			Message: "The agent is not a Lead of the project any more.", reason: "the agent is no Lead of the project any more",
		}
	}
	return denied("the agent is not a Lead of the project")
}

// refresh asks Hive once and returns what is known then, also after an error.
func (g *Gate) refresh(ctx context.Context) (domain.Rules, error) {
	var err error
	if g.cfg.Refresh != nil {
		err = g.cfg.Refresh(ctx)
	}
	return g.cfg.Policies.Latest(ctx), err
}

func (g *Gate) log(ctx context.Context, caller domain.Caller, req Request, refused *Error) {
	fields := []any{
		"operation", req.Operation.Permission, "caller", caller.Subject, "actor_issuer", req.Claim.Issuer, "actor", req.Claim.Actor.ID,
		"actor_kind", req.Claim.Actor.Kind, "team", req.Claim.TeamID, "project", req.ProjectID, "target", req.Target,
	}
	logger := log.FromContext(ctx)
	if refused != nil {
		logger.Warn("refused a call on behalf of someone else", append(slices.Clip(fields), "reason", refused.Error())...)
		return
	}
	logger.Info("allowed a call on behalf of someone else", fields...)
}

func (g *Gate) record(ctx context.Context, caller domain.Caller, req Request, refused *Error) error {
	g.log(ctx, caller, req, refused)
	c := req.Claim
	a := &domain.DelegationAudit{
		ID: uuid.NewString(), CallerID: caller.Subject, CallerAuthMethod: caller.AuthMethod,
		ActorIssuer: c.Issuer, ActorSubject: c.Actor.ID, ActorKind: c.Actor.Kind,
		Operation: req.Operation.Permission, TeamID: c.TeamID, ProjectID: clip(req.ProjectID), Target: clip(req.Target),
		PlanID: c.PlanID, RunID: c.RunID, StepID: c.StepID,
		InstanceID: c.InstanceID, WorkItemID: c.WorkItemID, ActionID: c.ActionID, PolicyRevision: c.PolicyRevision,
		Result: domain.DelegationAllowed, CreatedAt: time.Now(),
	}
	if refused != nil {
		a.Result, a.Detail = domain.DelegationRefused, refused.Error()
	}
	return g.cfg.Store.CreateDelegationAudit(ctx, a)
}

// clip bounds a text for the audit trail that is not part of the context.
func clip(s string) string {
	if len(s) > maxField {
		s = strings.ToValidUTF8(s[:maxField], "")
	}
	return s
}

type contextKey struct{}

// WithContext returns a copy of ctx with g attached.
func WithContext(ctx context.Context, g *Gate) context.Context {
	return context.WithValue(ctx, contextKey{}, g)
}

// FromContext returns the Gate in ctx, or nil, which refuses everything.
func FromContext(ctx context.Context) *Gate {
	g, _ := ctx.Value(contextKey{}).(*Gate)
	return g
}
