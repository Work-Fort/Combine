package provisioning

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// actionFetch is all that the token of an import source may be used for.
	actionFetch = "fetch"
	maxToken    = 4096
	maxRef      = 128

	codeRefInvalid = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IMPORT_REF_INVALID

	msgSourceDenied = "There is no such repository, or this token can't read it."
)

// PrivateSources is what imports with a person's own access work with.
type PrivateSources struct {
	// Credentials keeps the tokens. It must use the same store as the Service.
	Credentials *credentials.Service
	// Forge returns a forge that uses this token and no other access.
	Forge func(provider string, token domain.ForgeToken) (domain.Forge, error)
	// Source fetches with what Credentials adds.
	Source domain.SignedInSource
	// Lifetime is how long an import may wait for its start, an hour at most and by
	// default.
	Lifetime time.Duration
}

func refInvalid() *delegation.Error {
	return refuse(codeRefInvalid, "The import reference can't be used.")
}

// private returns what private imports need, or why they are off.
func (s *Service) private() (*PrivateSources, *delegation.Error) {
	if !s.canImport() || s.cfg.Imports.Private == nil {
		return nil, unavailable("This server can't import private repositories.")
	}
	p := s.cfg.Imports.Private
	if err := p.Credentials.Ready(); err != nil {
		return nil, sourcesOff(err)
	}
	return p, nil
}

func sourcesOff(err error) *delegation.Error {
	return unavailable("This server can't import private repositories now: " + err.Error() + ".")
}

// credentialRefusal turns an error of the credentials into a refusal.
func credentialRefusal(ctx context.Context, what string, err error) *delegation.Error {
	switch {
	case asRefusal(err) != nil:
		return asRefusal(err)
	case errors.Is(err, credentials.ErrOff):
		return sourcesOff(err)
	case errors.Is(err, credentials.ErrUnusable):
		return refInvalid()
	}
	return failed(ctx, what, err)
}

// privateAddress returns the provider, its origin and the OWNER/REPO of a source on
// a configured forge.
func (p *PrivateSources) privateAddress(raw string) (provider, origin, name string, refused *delegation.Error) {
	address, refused := httpsAddress("source_url", raw)
	if refused != nil {
		return "", "", "", refused
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", "", "", invalid("source_url must be the HTTPS URL of a repository.")
	}
	provider, origin, ok := p.Credentials.ProviderAt("https://" + u.Host)
	if !ok {
		return "", "", "", invalid("source_url is not on a forge that is configured here.")
	}
	name = strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if u.RawPath != "" || !domain.ValidForgeRepository(name) {
		return "", "", "", invalid("source_url must be the HTTPS URL of a repository.")
	}
	return provider, origin, name, nil
}

func forgeRef(origin, name string) domain.ForgeRepoRef {
	owner, repo, _ := strings.Cut(name, "/")
	return domain.ForgeRepoRef{Host: strings.TrimPrefix(origin, "https://"), Owner: owner, Name: repo}
}

// lookUp asks the forge who the token belongs to and what the repository is.
func (p *PrivateSources) lookUp(ctx context.Context, provider string, ref domain.ForgeRepoRef, token domain.ForgeToken) (*domain.ForgeRepoInfo, *domain.ForgeAccount, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	forge, err := p.Forge(provider, token)
	if err != nil {
		return nil, nil, err
	}
	account, err := forge.GetAccount(ctx, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("ask for the account: %w", err)
	}
	info, err := forge.GetRepo(ctx, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("ask for the repository: %w", err)
	}
	return info, account, nil
}

// forgeDenied reports whether the forge refused the token or hides the repository.
func forgeDenied(err error) bool {
	var refused *domain.ForgeRefusedError
	return errors.Is(err, domain.ErrForgeAccessDenied) || errors.Is(err, domain.ErrForgeRepoNotFound) || errors.As(err, &refused)
}

func validToken(token string) bool {
	return token != "" && len(token) <= maxToken && !strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' })
}

// CreateImportSource checks what a person can read with their token, and keeps the
// token encrypted for one import. The person calls it themselves, signed in.
func (s *Service) CreateImportSource(ctx context.Context, person domain.Caller, req *combinev1.CreateImportSourceRequest) (*combinev1.CreateImportSourceResponse, *delegation.Error) {
	p, refused := s.private()
	if refused != nil {
		return nil, refused
	}
	if !validToken(req.GetToken()) || req.GetTeamId() == "" || len(req.GetTeamId()) > maxKey {
		return nil, invalid("source_url, token and team_id are required.")
	}
	// All of this before the token is used.
	provider, origin, name, refused := p.privateAddress(req.GetSourceUrl())
	if refused != nil {
		return nil, refused
	}
	ref := forgeRef(origin, name)
	owner, refused := s.cfg.Gate.PersonForTeam(ctx, person, req.GetTeamId(), ref.Name)
	if refused != nil {
		return nil, refused
	}
	if _, err := s.cfg.Imports.Access.Check(ctx, origin+"/"+name+".git"); err != nil {
		log.FromContext(ctx).Info("a private source can't be read from here", "provider", provider, "err", err)
		return nil, invalid("This server may not read from the forge of source_url.")
	}

	token := domain.NewForgeToken("", req.GetToken())
	info, account, err := p.lookUp(ctx, provider, ref, token)
	if err != nil {
		log.FromContext(ctx).Info("a private source can't be read", "provider", provider, "err", token.Redact(err.Error()))
		switch {
		case forgeDenied(err):
			return nil, refuse(codeDenied, msgSourceDenied)
		case errors.Is(err, domain.ErrUnsupported):
			return nil, unavailable("This server can't import private repositories from this forge.")
		}
		return nil, unavailable("The forge doesn't answer now. Try again.")
	}
	lifetime := p.Lifetime
	if lifetime <= 0 || lifetime > credentials.MaxImportReservation {
		lifetime = credentials.MaxImportReservation
	}
	now := time.Now()
	src := &domain.ImportSource{
		Ref: "imp_" + rand.Text(), Owner: owner, TeamID: req.GetTeamId(), Provider: provider,
		Repo: *info, Account: *account, CreatedAt: now, ExpiresAt: now.Add(lifetime),
	}
	// Git follows no redirects, so it needs the current name.
	src.URL = origin + "/" + src.Name() + ".git"
	if !domain.ValidForgeRepository(src.Name()) {
		return nil, unavailable("This server can't import a repository with this name.")
	}
	if _, err := p.Credentials.Create(ctx, credentials.New{
		Owner: owner, Provider: provider, Purpose: domain.CredentialImport, Token: req.GetToken(),
		Actions: []string{actionFetch}, Repositories: []string{src.Name()}, Until: src.ExpiresAt,
	}, func(tx domain.Store, c *domain.ForgeCredential) error {
		src.Credential, src.CredentialRevision = c.ID, c.Revision
		return tx.CreateImportSource(ctx, src)
	}); err != nil {
		return nil, credentialRefusal(ctx, "store an import source", err)
	}
	log.FromContext(ctx).Info("import source created", "provider", provider, "source", src.Name(), "team", src.TeamID, "person", owner.Subject)
	return &combinev1.CreateImportSourceResponse{ImportRef: src.Ref, ExpiresAt: timestamppb.New(src.ExpiresAt), Source: showSource(src)}, nil
}

var visibilities = map[domain.ForgeVisibility]combinev1.RepoVisibility{
	domain.ForgePublic:   combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC,
	domain.ForgeInternal: combinev1.RepoVisibility_REPO_VISIBILITY_INTERNAL,
	domain.ForgePrivate:  combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE,
}

func showSource(src *domain.ImportSource) *combinev1.ImportSourceInfo {
	return &combinev1.ImportSourceInfo{
		Provider: src.Provider, SourceRepoId: src.Repo.ID, SourceName: src.Name(), Visibility: visibilities[src.Repo.Visibility],
		AccountId: src.Account.ID, AccountLogin: src.Account.Login, CanPublish: src.Repo.CanPush, DefaultBranch: src.Repo.DefaultBranch,
	}
}

func claimOwner(c delegation.Claim) domain.CredentialOwner {
	return domain.CredentialOwner{Issuer: c.Issuer, Subject: c.Actor.ID}
}

// usableSource returns the source if this person can start an import with it now, for
// this team. Every other one gets the same refusal.
func (s *Service) usableSource(ctx context.Context, claim delegation.Claim, ref string) (*PrivateSources, *domain.ImportSource, *delegation.Error) {
	p, refused := s.private()
	if refused != nil {
		return nil, nil, refused
	}
	if ref == "" || len(ref) > maxRef {
		return nil, nil, refInvalid()
	}
	src, err := s.cfg.Store.GetImportSource(ctx, ref)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, nil, refInvalid()
	case err != nil:
		return nil, nil, failed(ctx, "read an import source", err)
	case src.Owner != claimOwner(claim) || src.TeamID != claim.TeamID || src.OperationID != "":
		return nil, nil, refInvalid()
	}
	if err := p.Credentials.Claimable(ctx, src.Credential, src.Owner); err != nil {
		return nil, nil, credentialRefusal(ctx, "check an import source", err)
	}
	return p, src, nil
}

// PreviewImportRef says what an import would read, or why it can't. It doesn't use
// the reference up, and asks nobody.
func (s *Service) PreviewImportRef(ctx context.Context, claim delegation.Claim, ref string) (*combinev1.ImportSourceInfo, *commonv1.BlockedReason) {
	_, src, refused := s.usableSource(ctx, claim, ref)
	if refused != nil {
		code := "import_ref_invalid"
		if refused.Code != codeRefInvalid {
			code = "source_unsupported"
		}
		return nil, &commonv1.BlockedReason{Code: code, Message: refused.Message, Field: "import_ref"}
	}
	return showSource(src), nil
}

// startPrivate stores the import i and claims its source in one transaction. It
// returns the operation of an equal call if that was faster. A grant must be for the
// same repository, and is reserved in that transaction too.
func (s *Service) startPrivate(ctx context.Context, c *call, op *domain.ProvisioningOperation, i *domain.RepoImport, req *combinev1.StartImportRequest, grant grants.Pending, atOnce int) (*domain.ProvisioningOperation, *delegation.Error) {
	p, src, refused := s.usableSource(ctx, c.claim, req.GetImportRef())
	if refused != nil {
		return nil, refused // also if an equal call just used it, which the caller looks up
	}
	// The same for a repeated call: a claim that was cut off can only be finished by
	// the operation that began it.
	k := c.key
	op.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("%q", []string{
		"combine import", k.CallerID, k.ActorIssuer, k.ActorSubject, k.TeamID, k.Operation, k.Key,
	}))).String()
	i.ID, i.ImportRef, i.Provider, i.SourceURL, i.DefaultBranch = op.ID, src.Ref, src.Provider, src.URL, src.Repo.DefaultBranch
	grant.Operation = op.ID
	if grant.Grant != "" {
		g, refused := s.forSource(ctx, grant, src.URL, req.GetContribution(), i)
		if refused != nil {
			return nil, refused
		}
		if g.Target(domain.GrantSync) != src.Repo.ID {
			return nil, refuse(codeConsent, "This access is for another repository than the source.")
		}
		if refused := s.cfg.Grants.Claim(ctx, g); refused != nil {
			return nil, refused
		}
		i.GrantID = g.ID
	}

	s.work.starting.Lock()
	defer s.work.starting.Unlock()
	// Once a claim has begun, a refusal would use the reference up. Only this server
	// uses the credentials, so nothing changes after these checks.
	if other, refused := s.find(ctx, c); other != nil || refused != nil {
		return other, refused
	}
	if err := s.mayStart(ctx, s.cfg.Store, i, atOnce); err != nil {
		return nil, s.refusal(ctx, "start an import", err)
	}
	if i.GrantID != "" {
		if refused := s.cfg.Grants.Usable(ctx, grant); refused != nil {
			return nil, refused
		}
	}
	_, err := p.Credentials.Claim(ctx, src.Credential, src.Owner, op.ID, func(tx domain.Store, claimed *domain.ForgeCredential) error {
		if created, err := tx.ReserveProvisioning(ctx, op); err != nil {
			return err
		} else if !created {
			return errAgain
		}
		if created, err := tx.CreateImport(ctx, i); err != nil {
			return err
		} else if !created {
			return inProgress("")
		}
		if err := tx.UseImportSource(ctx, src.Ref, i.ID, claimed.Revision); err != nil {
			return err
		}
		if i.GrantID != "" {
			if err := s.cfg.Grants.Reserve(ctx, tx, grant); err != nil {
				return err
			}
		}
		return finish(ctx, tx, op, statusAccepted, op.ID, 0, &combinev1.StartImportResponse{})
	})
	if err != nil {
		// It may have been stored nevertheless.
		look, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
		defer cancel()
		if other, conflict := s.find(look, c); other == nil || conflict != nil {
			return nil, credentialRefusal(ctx, "start an import", err)
		}
		log.FromContext(ctx).Warn("an import started, but its claim isn't confirmed yet", "operation", i.ID, "err", err)
	}
	log.FromContext(ctx).Info("import started", "operation", i.ID, "repo", i.Name, "provider", i.Provider, "source", src.Name())
	s.wakeImports()
	return op, nil
}

// errSourceChanged means that the name is no longer that of the source, or the token
// no longer that of the account.
var errSourceChanged = errors.New("the source or the account is not the one that was checked")

// fetchPrivate stages the content of a source with the person's token, which is
// deleted right after it.
func (s *Service) fetchPrivate(ctx context.Context, i *domain.RepoImport, staged domain.StagedRepo, maxBytes int64, progress func(int64)) error {
	p, refused := s.private()
	if refused != nil {
		return refused // tried again until the time for the import is over
	}
	src, err := s.cfg.Store.GetImportSource(ctx, i.ImportRef)
	if err != nil {
		return err
	}
	use := credentials.Request{
		Credential: src.Credential, Action: actionFetch, Repository: src.Name(), Revision: src.CredentialRevision, Operation: i.ID,
	}
	check := use
	check.More = true
	if err := p.Credentials.Use(ctx, check, func(ctx context.Context, _ string, token domain.ForgeToken) error {
		info, account, err := p.lookUp(ctx, src.Provider, src.Repo.Ref, token)
		if err == nil && (info.ID != src.Repo.ID || info.Ref != src.Repo.Ref || account.ID != src.Account.ID) {
			err = errSourceChanged
		}
		return err
	}); err != nil {
		return err
	}
	return p.Source.FetchWith(ctx, s.cfg.Imports.Access, src.URL, staged, maxBytes, progress, func(ctx context.Context, call domain.ForgeGitCall) error {
		_, err := p.Credentials.Git(ctx, use, call)
		return err
	})
}

// dropToken deletes the token of an import that is over, and stops what uses it. If
// that can't be confirmed, nothing can use it any more and the credentials go on.
func (s *Service) dropToken(ctx context.Context, i *domain.RepoImport) error {
	if i.ImportRef == "" || s.cfg.Imports.Private == nil {
		return nil
	}
	src, err := s.cfg.Store.GetImportSource(ctx, i.ImportRef)
	if err != nil {
		return err
	}
	return s.endCredential(ctx, src, "the import is over")
}

func (s *Service) endCredential(ctx context.Context, src *domain.ImportSource, reason string) error {
	err := s.cfg.Imports.Private.Credentials.End(ctx, src.Credential, reason)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}

// DeleteImportSource takes a source back: its token is deleted, and an import with it
// that isn't published ends. Only its person can do it.
func (s *Service) DeleteImportSource(ctx context.Context, person domain.Caller, ref string) (*combinev1.DeleteImportSourceResponse, *delegation.Error) {
	// Not only when it is on: a token must be deletable whatever else is wrong.
	if !s.canImport() || s.cfg.Imports.Private == nil {
		return nil, unavailable("This server can't import private repositories.")
	}
	if len(ref) > maxRef {
		return nil, refInvalid()
	}
	// A caller that hangs up still wants it gone.
	ctx = context.WithoutCancel(ctx)
	src, err := s.cfg.Store.GetImportSource(ctx, ref)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, refInvalid()
	case err != nil:
		return nil, failed(ctx, "read an import source", err)
	case src.Owner != s.cfg.Gate.PersonID(person):
		return nil, refInvalid()
	}

	// The import first, so that it ends as cancelled and not as failed.
	withdraw := func() error {
		if src.OperationID == "" {
			return nil
		}
		_, err := s.WithdrawImport(ctx, src.OperationID)
		return err
	}
	unused := src.OperationID == ""
	err = withdraw()
	err = errors.Join(err, s.endCredential(ctx, src, "its person took it back"))
	if unused {
		// It may have started until the token was gone. Now it can't any more.
		now, rerr := s.cfg.Store.GetImportSource(ctx, ref)
		if rerr == nil {
			src = now
			rerr = withdraw()
		}
		err = errors.Join(err, rerr)
	}
	if err != nil {
		log.FromContext(ctx).Error("taking an import source back is not confirmed yet", "err", err)
		return nil, unavailable("This is not confirmed yet. Repeat the call.")
	}
	resp := &combinev1.DeleteImportSourceResponse{}
	if src.OperationID == "" {
		return resp, nil
	}
	i, err := s.cfg.Store.LockImport(ctx, src.OperationID)
	if err != nil {
		return nil, failed(ctx, "read an import", err)
	}
	switch i.State {
	case domain.ImportCancelled:
		resp.CancelledOperationId = i.ID
	case domain.ImportPublished:
		resp.ContentPublished, resp.Repo = true, i.Name
		if repo, err := s.cfg.Store.GetRepoByID(ctx, i.RepoID); err == nil {
			resp.Repo = repo.Name
		}
	}
	return resp, nil
}
