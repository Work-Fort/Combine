// Package grants keeps the lasting access to one repository on a forge that a
// person gives Combine (workfort/combine/v1/import_source.proto), and decides about
// every use of it. The token is in package credentials; nothing gets it any other
// way than through a use here.
package grants

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	codeInvalid      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeDenied       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	codeUnavailable  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	codeConsent      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	codeConfirmation = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	codeMergePolicy  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
	codeNameTaken    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN
	codeUnknown      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	codeConflict     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	codeInProgress   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS
)

// Config is what a Service works with.
type Config struct {
	Store       domain.Store
	Credentials *credentials.Service
	Gate        *delegation.Gate
	// Leads is nil if nobody can be a Lead.
	Leads domain.ProjectLeadDirectory
	// Forge returns the forge of a provider that takes its token from the context
	// (domain.WithForgeToken), and never has another one.
	Forge func(provider string) (domain.Forge, error)
	// Public returns the forge of a provider that never has a token. Without it nobody
	// can contribute to a public upstream.
	Public func(provider string) (domain.Forge, error)
	// Git runs git with a token, or without one for a public upstream.
	Git domain.ForgeGit
	// Network adds proxy and certificate settings to the environment of git.
	Network func(ctx context.Context) (func(env []string, rawURL string) ([]string, error), error)
	// Origins are the forges by provider, like https://github.com.
	Origins map[string]string
	// Issuer is the issuer that the tokens of people carry.
	Issuer string

	// Now is the clock, Every how often Run looks at all grants, and ForgeEvery how
	// often it asks the forge about each. All have defaults.
	Now        func() time.Time
	Every      time.Duration
	ForgeEvery time.Duration
}

// Service keeps grants. A nil *Service refuses all.
type Service struct {
	cfg Config

	mu sync.Mutex
	// asked is when the forge was last asked about a grant.
	asked map[string]time.Time
	// creating has a lock for each grant that creates a repository now.
	creating map[string]*sync.Mutex
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Every == 0 {
		cfg.Every = time.Minute
	}
	if cfg.ForgeEvery == 0 {
		cfg.ForgeEvery = 15 * time.Minute
	}
	return &Service{cfg: cfg, asked: map[string]time.Time{}, creating: map[string]*sync.Mutex{}}
}

type contextKey struct{}

// WithContext returns a copy of ctx with s attached.
func WithContext(ctx context.Context, s *Service) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the Service in ctx, or nil, which refuses everything.
func FromContext(ctx context.Context) *Service {
	s, _ := ctx.Value(contextKey{}).(*Service)
	return s
}

func refuse(code commonv1.ProvisioningErrorCode, message string) *delegation.Error {
	return &delegation.Error{Code: code, Message: message}
}

func invalid(message string) *delegation.Error { return refuse(codeInvalid, message) }

func consent(message string) *delegation.Error { return refuse(codeConsent, message) }

// notUsable is the one answer for a grant that isn't there, is somebody else's or
// has ended.
func notUsable() *delegation.Error {
	return consent("There is no access to the repository on the forge that can be used for this.")
}

func notHere() *delegation.Error {
	return refuse(codeUnavailable, "This server can't store access to another forge.")
}

// failed logs err, which the caller doesn't get to see.
func failed(ctx context.Context, what string, err error) *delegation.Error {
	log.FromContext(ctx).Error("grants: cannot "+what, "err", err)
	return refuse(codeUnavailable, "Combine can't do this now. Try again.")
}

// refusal returns the refusal in err, or logs err.
func refusal(ctx context.Context, what string, err error) *delegation.Error {
	var refused *delegation.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		return refused
	case errors.Is(err, credentials.ErrUnusable):
		return notUsable()
	case errors.Is(err, credentials.ErrOff):
		log.FromContext(ctx).Warn("grants: cannot "+what, "err", err)
		return notHere()
	}
	return failed(ctx, what, err)
}

// Target is a repository on a configured forge.
type Target struct {
	Provider string
	Ref      domain.ForgeRepoRef
}

// Name returns OWNER/REPO.
func (t Target) Name() string { return name(t.Ref) }

func name(r domain.ForgeRepoRef) string { return r.Owner + "/" + r.Name }

func (s *Service) origin(provider string) *url.URL {
	u, err := url.Parse(s.cfg.Origins[provider])
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}

// provider returns the forge with exactly this origin.
func (s *Service) provider(raw *url.URL) string {
	for p := range s.cfg.Origins {
		if o := s.origin(p); o != nil && strings.EqualFold(o.Scheme, raw.Scheme) && strings.EqualFold(o.Hostname(), raw.Hostname()) && port(o) == port(raw) {
			return p
		}
	}
	return ""
}

func port(u *url.URL) string {
	if u.Port() == "" && u.Scheme == "https" {
		return "443"
	}
	return u.Port()
}

func cleanURL(raw string) (*url.URL, bool) {
	if len(raw) > 2048 || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, false
	}
	u, err := url.Parse(raw)
	return u, err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func (s *Service) target(provider, fullName string) (Target, bool) {
	o := s.origin(provider)
	owner, repo, _ := strings.Cut(fullName, "/")
	if o == nil || !domain.ValidForgeRepository(fullName) {
		return Target{}, false
	}
	return Target{Provider: provider, Ref: domain.ForgeRepoRef{Host: strings.ToLower(o.Host), Owner: owner, Name: repo}}, true
}

// ParseURL returns the repository that an HTTPS address without credentials names,
// if its forge is configured.
func (s *Service) ParseURL(raw string) (Target, bool) {
	u, ok := cleanURL(raw)
	if s == nil || !ok {
		return Target{}, false
	}
	return s.target(s.provider(u), strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"))
}

// URL returns the address of a repository on the forge of provider, or nothing if that
// isn't configured.
func (s *Service) URL(provider, fullName string) string {
	if s == nil || s.origin(provider) == nil {
		return ""
	}
	return s.origin(provider).String() + "/" + fullName + ".git"
}

// Show returns the grant as the API shows it.
func Show(g *domain.ForgeGrant) *combinev1.ForgeGrant {
	out := &combinev1.ForgeGrant{
		GrantId: g.ID, OwnerIssuer: g.Owner.Issuer, OwnerSubject: g.Owner.Subject, AccountId: g.AccountID, AccountLogin: g.AccountLogin,
		TeamId: g.TeamID, ProjectId: g.ProjectID,
		Target: &combinev1.ForgeGrantTarget{
			Provider: g.Provider, ForgeRepoId: g.ForgeRepoID, Name: g.Name, Visibility: visibilities[g.Visibility], DefaultBranch: g.DefaultBranch,
			UpstreamRepoId: g.UpstreamRepoID, UpstreamName: g.UpstreamName, UpstreamVisibility: visibilities[g.UpstreamVisibility],
			// A grant ends when the forge no longer says so.
			ForkVerified: g.Fork() && g.EndedReason != reasonNotFork,
		},
		UserEligibility: combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_OWNER_ONLY,
		State:           states[g.State], CreatedAt: timestamppb.New(g.CreatedAt), EndedReason: g.EndedReason, Revision: g.Revision,
	}
	if g.RepoID != 0 {
		out.RepoId = strconv.FormatInt(g.RepoID, 10)
	}
	for _, a := range g.Actions {
		out.AllowedActions = append(out.AllowedActions, protoActions[a])
	}
	if g.Eligibility == domain.GrantProjectLeads {
		out.UserEligibility = combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS
	}
	if g.State == domain.GrantPending {
		out.PendingUntil = timestamppb.New(g.PendingUntil)
	}
	if !g.EndedAt.IsZero() {
		out.EndedAt = timestamppb.New(g.EndedAt)
	}
	return out
}

var (
	visibilities = map[domain.ForgeVisibility]combinev1.RepoVisibility{
		domain.ForgePublic:   combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC,
		domain.ForgeInternal: combinev1.RepoVisibility_REPO_VISIBILITY_INTERNAL,
		domain.ForgePrivate:  combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE,
	}
	states = map[domain.ForgeGrantState]combinev1.ForgeGrantState{
		domain.GrantPending:     combinev1.ForgeGrantState_FORGE_GRANT_STATE_PENDING,
		domain.GrantActive:      combinev1.ForgeGrantState_FORGE_GRANT_STATE_ACTIVE,
		domain.GrantRevoked:     combinev1.ForgeGrantState_FORGE_GRANT_STATE_REVOKED,
		domain.GrantInvalidated: combinev1.ForgeGrantState_FORGE_GRANT_STATE_INVALIDATED,
	}
	protoActions = map[domain.ForgeGrantAction]combinev1.ForgeGrantAction{
		domain.GrantSync:             combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_SYNC,
		domain.GrantPushBranch:       combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_PUSH_BRANCH,
		domain.GrantOpenPullRequest:  combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_OPEN_PULL_REQUEST,
		domain.GrantMerge:            combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_MERGE,
		domain.GrantCreateRepository: combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_CREATE_REPOSITORY,
	}
)

func person(g *domain.ForgeGrant) domain.Principal {
	return domain.Principal{Kind: domain.PrincipalUser, ID: g.Owner.Subject}
}

func operation(g *domain.ForgeGrant) string { return "grant:" + g.ID }

// change changes a grant that has not ended, in one transaction.
func (s *Service) change(ctx context.Context, id string, do func(tx domain.Store, g *domain.ForgeGrant) error) (*domain.ForgeGrant, error) {
	var out *domain.ForgeGrant
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		g, err := tx.LockForgeGrant(ctx, id)
		if err != nil {
			return err
		}
		out = g
		if !g.Live() {
			return notUsable()
		}
		if err := do(tx, g); err != nil {
			return err
		}
		return tx.SaveForgeGrant(ctx, g)
	})
	return out, err
}

// end ends a grant and deletes its token. From the moment that this is saved nothing
// can use the grant any more, and what runs is stopped. It must not be called from
// inside a use. keep runs in the same transaction, also if the grant had ended.
func (s *Service) end(ctx context.Context, id string, to domain.ForgeGrantState, reason string, keep func(domain.Store, *domain.ForgeGrant) error) (*domain.ForgeGrant, error) {
	return s.endIf(ctx, id, to, reason, func(*domain.ForgeGrant) bool { return true }, keep)
}

// endIf is end for a grant that still is as when says, checked in the transaction.
func (s *Service) endIf(ctx context.Context, id string, to domain.ForgeGrantState, reason string, when func(*domain.ForgeGrant) bool, keep func(domain.Store, *domain.ForgeGrant) error) (*domain.ForgeGrant, error) {
	ctx = context.WithoutCancel(ctx)
	var out *domain.ForgeGrant
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		g, err := tx.LockForgeGrant(ctx, id)
		if err != nil {
			return err
		}
		if g.Live() && when(g) {
			g.State, g.EndedAt, g.EndedReason, g.Operation = to, s.cfg.Now(), reason, ""
			g.Revision++
			if err := tx.SaveForgeGrant(ctx, g); err != nil {
				return err
			}
			log.FromContext(ctx).Info("access to a repository on a forge ended", "grant", id, "state", to, "reason", reason)
		}
		out = g
		if keep != nil {
			return keep(tx, g)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.dispose(ctx, out)
	return out, nil
}

// dispose deletes the token of an ended grant. If that isn't certain, Run goes on
// with it; the grant is of no use in the meantime.
func (s *Service) dispose(ctx context.Context, g *domain.ForgeGrant) {
	if g.Live() || g.Disposed {
		return
	}
	err := s.cfg.Credentials.End(ctx, g.Credential, g.EndedReason)
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
			now, err := tx.LockForgeGrant(ctx, g.ID)
			if err != nil {
				return err
			}
			now.Disposed = true
			return tx.SaveForgeGrant(ctx, now)
		})
	}
	if err != nil {
		log.FromContext(ctx).Warn("deleting the token of an ended grant is not confirmed yet; it is tried again", "grant", g.ID, "err", err)
		return
	}
	g.Disposed = true
}

// Narrow takes actions away from a grant for good. Without any left, it ends.
func (s *Service) Narrow(ctx context.Context, id string, actions []domain.ForgeGrantAction, reason string) (*domain.ForgeGrant, *delegation.Error) {
	if s == nil {
		return nil, notHere()
	}
	left := false
	var lost []string
	g, err := s.change(ctx, id, func(_ domain.Store, g *domain.ForgeGrant) error {
		kept := slices.DeleteFunc(slices.Clone(g.Actions), func(a domain.ForgeGrantAction) bool { return slices.Contains(actions, a) })
		if left = len(kept) > 0; left && len(kept) < len(g.Actions) {
			g.Actions = kept
			g.Revision++
		}
		return nil
	})
	if err != nil {
		return nil, refusal(ctx, "take an action away", err)
	}
	if !left {
		g, err = s.end(ctx, id, domain.GrantRevoked, reason, nil)
		return g, refusal(ctx, "end a grant", err)
	}
	for _, a := range actions {
		lost = append(lost, string(a))
	}
	// The grant itself already refuses these. This stops what runs.
	if err := s.cfg.Credentials.Narrow(context.WithoutCancel(ctx), g.Credential, lost, nil, reason); err != nil {
		return nil, refusal(ctx, "take an action away", err)
	}
	return g, nil
}
