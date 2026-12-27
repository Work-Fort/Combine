package provisioning

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	statusAccepted = 202
	maxSourceURL   = 2048
	maxDescription = 4096
	// probeTimeout bounds how long a call waits for the source.
	probeTimeout = 20 * time.Second
	// stopTimeout bounds how long a cancel waits for the worker of this server.
	stopTimeout = 10 * time.Second

	codeNotPublic    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_SOURCE_NOT_PUBLIC
	codeLimit        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED
	codeConsent      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	codeUnavailable  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	codeConfirmation = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	codeAudience     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED
	codeDenied       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	codeNameTaken    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN

	msgNotPublic = "The source can't be read without signing in, or this server may not read it."
)

// Imports is what imports in the background work with.
type Imports struct {
	Files  domain.ImportFiles
	Source domain.PublicSource
	Access domain.SourceAccess
	// Limits returns the limits that hold now.
	Limits func(context.Context) (domain.ImportLimits, error)
	// Forge asks a known forge about a public repository, for previews.
	Forge func(ctx context.Context, rawURL string) (*domain.ForgeRepoInfo, error)
	// Private is for sources that a person can read. Without it they are refused.
	Private *PrivateSources

	// Now is the clock, Lease how long a worker keeps an import without a sign of
	// life, and Every how often RunImports looks for work. All have defaults.
	Now   func() time.Time
	Lease time.Duration
	Every time.Duration
}

func (i Imports) withDefaults() *Imports {
	if i.Now == nil {
		i.Now = time.Now
	}
	if i.Lease == 0 {
		i.Lease = 30 * time.Second
	}
	if i.Every == 0 {
		i.Every = 15 * time.Second
	}
	return &i
}

// ShowRepo turns a repository into what the API shows.
type ShowRepo func(*domain.Repo) *combinev1.Repo

func (s *Service) canImport() bool { return s != nil && s.cfg.Imports != nil }

func notHere() *delegation.Error { return unavailable("This server can't do this.") }

// sourceURL returns the address to read. It refuses what can't be a public source,
// without looking anything up.
func sourceURL(raw string) (string, *delegation.Error) { return httpsAddress("public_url", raw) }

func httpsAddress(field, raw string) (string, *delegation.Error) {
	bad := func(message string) (string, *delegation.Error) { return "", invalid(field + " " + message) }
	if raw == "" || len(raw) > maxSourceURL || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return bad("must be the HTTPS URL of a repository.")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.Opaque != "":
		return bad("must be the HTTPS URL of a repository.")
	case u.User != nil:
		return bad("must not have credentials.")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return bad("must not have parameters.")
	}
	return strings.TrimRight(raw, "/"), nil
}

// checkImport refuses what this version can't import, or never may. It returns the
// address of a public source.
func checkImport(req *combinev1.StartImportRequest) (string, *delegation.Error) {
	scope := req.GetRequestedAudience()
	if refused := supportedAudience(scope, scope == commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM); refused != nil {
		return "", refused
	}
	if err := domain.ValidateRepoName(req.GetName()); err != nil || domain.CleanRepoName(req.GetName()) != req.GetName() {
		return "", invalid("This can't be the name of a repository.")
	}
	if len(req.GetDescription()) > maxDescription {
		return "", invalid("description is too long.")
	}
	if !domain.MergeCeiling(req.GetMergePolicy()).Known() {
		return "", invalid("merge_policy must say who may merge into the main branch.")
	}
	switch req.GetSource().(type) {
	case *combinev1.StartImportRequest_PublicUrl, *combinev1.StartImportRequest_ImportRef:
	default:
		return "", invalid("A source is required.")
	}
	if c := req.GetContribution(); c != nil {
		switch {
		case domain.MergeCeiling(req.GetMergePolicy()) != domain.MergeCeilingUpstream:
			return "", refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED,
				"With contribution only the upstream maintainers merge, so merge_policy must say that.")
		case req.GetForgeGrantId() == "":
			return "", refuse(codeConsent, "contribution needs the access of a person to the fork and its upstream.")
		case !validBranch(c.GetUpstreamBaseRef()):
			return "", invalid("contribution.upstream_base_ref is not the name of a branch.")
		}
	}
	if _, private := req.GetSource().(*combinev1.StartImportRequest_ImportRef); private {
		return "", nil
	}
	return sourceURL(req.GetPublicUrl())
}

// validBranch refuses what can't be the name of a branch. Whether it is there, the forge
// says.
func validBranch(name string) bool {
	return name != "" && len(name) <= 255 && !strings.ContainsAny(name, " ~^:?*[\\\x7f") && !strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) &&
		!strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "/") && !strings.HasSuffix(name, "/") && !strings.HasPrefix(name, "refs/") &&
		!strings.Contains(name, "..") && !strings.Contains(name, "//") && !strings.Contains(name, "@{")
}

// StartImport starts an import and answers at once. RunImports does the work.
func (s *Service) StartImport(ctx context.Context, caller domain.Caller, req *combinev1.StartImportRequest, show ShowRepo) (*combinev1.StartImportResponse, *delegation.Error) {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	req = proto.CloneOf(req)
	req.Name = domain.CleanRepoName(req.GetName())
	if req.GetName() == "" || req.GetProjectId() == "" {
		return nil, invalid("name and project_id are required.")
	}
	if !s.canImport() {
		return nil, notHere()
	}
	ask := delegation.Request{Operation: delegation.StartImport, Claim: claim, ProjectID: req.GetProjectId(), Target: req.GetName()}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, ask); refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, claim, delegation.StartImport, req)
	if refused != nil {
		return nil, refused
	}
	for range maxTries {
		op, refused := s.find(ctx, c)
		if refused != nil {
			return nil, refused
		}
		if op == nil {
			if op, refused = s.startImport(ctx, c, ask, req); refused != nil {
				// An equal call that was faster can be the reason.
				other, conflict := s.find(ctx, c)
				if conflict != nil {
					return nil, conflict
				}
				if op = other; op == nil {
					return nil, refused
				}
			}
		}
		if op != nil {
			shown, refused := s.showImport(ctx, op.ID, show)
			return &combinev1.StartImportResponse{Operation: shown}, refused
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

// forSource requires that the grant is for the source: with contribution, for that as the
// upstream and for the fork.
func (s *Service) forSource(ctx context.Context, p grants.Pending, source string, contribution *combinev1.RepoContribution, i *domain.RepoImport) (*domain.ForgeGrant, *delegation.Error) {
	if contribution != nil {
		i.UpstreamBaseRef = contribution.GetUpstreamBaseRef()
		return s.cfg.Grants.ForContribution(ctx, p, source, contribution)
	}
	g, refused := s.cfg.Grants.ForSource(ctx, p, source)
	if refused == nil && g.Fork() {
		return nil, refuse(codeConsent, "This access is only for contributing through a fork, which needs contribution.")
	}
	return g, refused
}

// startImport checks everything, reads the refs of the source and stores the import.
// It returns nil if an equal call was faster.
func (s *Service) startImport(ctx context.Context, c *call, ask delegation.Request, req *combinev1.StartImportRequest) (*domain.ProvisioningOperation, *delegation.Error) {
	source, refused := checkImport(req)
	if refused != nil {
		return nil, refused
	}
	if _, refused := s.cfg.Gate.ConfirmAudience(ctx, c.caller, ask, req.GetRequestedAudience(), req.GetExpectedAudienceDigest()); refused != nil {
		return nil, refused
	}
	now := s.cfg.Imports.Now()
	op := c.operation("", req.GetName(), req.GetProjectId())
	i := &domain.RepoImport{
		ID: op.ID, ProvisioningKey: c.key, PlanID: c.claim.PlanID, RunID: c.claim.RunID, StepID: c.claim.StepID,
		Caller: domain.ImportCaller{
			Username: c.caller.Username, Scopes: c.caller.Scopes, AuthMethod: c.caller.AuthMethod, Type: c.caller.Type, Principal: c.caller.Principal,
		},
		Name: req.GetName(), Description: req.GetDescription(), ProjectID: req.GetProjectId(), Ceiling: domain.MergeCeiling(req.GetMergePolicy()),
		Audience: int32(req.GetRequestedAudience()), AudienceDigest: req.GetExpectedAudienceDigest(), Run: c.runID(),
		State: domain.ImportRunning, Phase: domain.ImportFetching, CreatedAt: now, UpdatedAt: now,
	}
	// Not in the transaction below: the settings have their own connection.
	limits, err := s.cfg.Imports.Limits(ctx)
	if err != nil {
		return nil, failed(ctx, "read the limits for imports", err)
	}
	// Before the source is asked. The transaction checks it again.
	if err := s.mayStart(ctx, s.cfg.Store, i, limits.Running); err != nil {
		return nil, s.refusal(ctx, "start an import", err)
	}
	if taken, refused := s.cfg.Gate.RepoNameTaken(ctx, i.Name); refused != nil || taken {
		if refused == nil {
			refused = nameTaken()
		}
		return nil, refused
	}
	grant := pendingGrant(c.claim, req.GetForgeGrantId(), i.ProjectID, i.ID, true)
	if grant.Grant != "" {
		if refused := s.cfg.Grants.Usable(ctx, grant); refused != nil {
			return nil, refused
		}
	}
	if source == "" {
		return s.startPrivate(ctx, c, op, i, req, grant, limits.Running)
	}
	found, refused := s.probe(ctx, source)
	if refused != nil {
		return nil, refused
	}
	i.SourceURL, i.DefaultBranch = found.URL, found.DefaultBranch
	if ref, ok := domain.ForgeRepoFromURL(found.URL); ok {
		i.Provider = ref.Provider()
	}
	if grant.Grant != "" {
		g, refused := s.forSource(ctx, grant, found.URL, req.GetContribution(), i)
		if refused == nil {
			refused = s.cfg.Grants.Claim(ctx, g)
		}
		if refused != nil {
			return nil, refused
		}
		i.GrantID, i.Provider = g.ID, g.Provider
	}

	// One at a time, so that two calls don't both take the last place.
	s.work.starting.Lock()
	defer s.work.starting.Unlock()
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		if created, err := tx.ReserveProvisioning(ctx, op); err != nil {
			return err
		} else if !created {
			return errAgain
		}
		if err := s.mayStart(ctx, tx, i, limits.Running); err != nil {
			return err
		}
		if created, err := tx.CreateImport(ctx, i); err != nil {
			return err
		} else if !created {
			return inProgress("") // another server was faster
		}
		if i.GrantID != "" {
			if err := s.cfg.Grants.Reserve(ctx, tx, grant); err != nil {
				return err
			}
		}
		return finish(ctx, tx, op, statusAccepted, op.ID, 0, &combinev1.StartImportResponse{})
	})
	if errors.Is(err, errAgain) {
		return nil, nil
	}
	if err != nil {
		return nil, s.refusal(ctx, "start an import", err)
	}
	log.FromContext(ctx).Info("import started", "operation", i.ID, "repo", i.Name, "source", i.SourceURL)
	s.wakeImports()
	return op, nil
}

func (s *Service) refusal(ctx context.Context, what string, err error) *delegation.Error {
	if refused := asRefusal(err); refused != nil {
		return refused
	}
	return failed(ctx, what, err)
}

func inProgress(id string) *delegation.Error {
	refused := refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS,
		"This step has another import, which published a repository or isn't over and cleaned up yet.")
	refused.OperationID = id
	return refused
}

// mayStart refuses if the step has an import that a new one can't replace, or if too
// many are running.
func (s *Service) mayStart(ctx context.Context, store domain.Store, i *domain.RepoImport, atOnce int) error {
	other, err := store.FindStepImport(ctx, i)
	if err == nil {
		return inProgress(other.ID)
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	running, err := store.CountRunningImports(ctx)
	if err != nil {
		return err
	}
	if running >= atOnce {
		return refuse(codeLimit, "Too many imports are running on this server.")
	}
	return nil
}

// probe reads the refs of a source, within a time limit.
func (s *Service) probe(ctx context.Context, source string) (*domain.SourceRepo, *delegation.Error) {
	probing, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	found, err := s.cfg.Imports.Source.Probe(probing, s.cfg.Imports.Access, source)
	switch {
	case err == nil:
		return found, nil
	case errors.Is(err, domain.ErrSourceUnsupported):
		return nil, unavailable("This server can't store the format of this repository.")
	case ctx.Err() != nil:
		return nil, unavailable("The call was cut off.")
	}
	log.FromContext(ctx).Info("a source can't be imported", "source", source, "err", err)
	return nil, refuse(codeNotPublic, msgNotPublic)
}

// PreviewSource says what an import would read, or why it can't.
func (s *Service) PreviewSource(ctx context.Context, rawURL string) (*combinev1.ImportSourceInfo, *commonv1.BlockedReason) {
	blocked := func(code, message string) (*combinev1.ImportSourceInfo, *commonv1.BlockedReason) {
		return nil, &commonv1.BlockedReason{Code: code, Message: message, Field: "public_url"}
	}
	if !s.canImport() {
		return blocked("source_unsupported", "This server can't import repositories.")
	}
	source, refused := sourceURL(rawURL)
	if refused != nil {
		return blocked("source_invalid", refused.Message)
	}
	found, refused := s.probe(ctx, source)
	if refused != nil {
		code := "source_not_public"
		if refused.Code != codeNotPublic {
			code = "source_unsupported"
		}
		return blocked(code, refused.Message)
	}
	info := &combinev1.ImportSourceInfo{Visibility: combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC, DefaultBranch: found.DefaultBranch}
	if u, err := url.Parse(found.URL); err == nil {
		info.SourceName = strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	}
	if ref, ok := domain.ForgeRepoFromURL(found.URL); ok {
		info.Provider = ref.Provider()
	}
	if info.GetProvider() == "" || s.cfg.Imports.Forge == nil {
		return info, nil
	}
	// The import needs none of this, so it doesn't stand in the way.
	asking, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	repo, err := s.cfg.Imports.Forge(asking, found.URL)
	if err != nil {
		log.FromContext(ctx).Info("the forge doesn't say more about a public repository", "source", found.URL, "err", err)
		return info, nil
	}
	info.SourceRepoId, info.SourceName = repo.ID, repo.Ref.Owner+"/"+repo.Ref.Name
	return info, nil
}

// showImport returns the import as it is now.
func (s *Service) showImport(ctx context.Context, id string, show ShowRepo) (*combinev1.ImportOperation, *delegation.Error) {
	i, err := s.cfg.Store.LockImport(ctx, id)
	if err != nil {
		return nil, failed(ctx, "read an import", err)
	}
	out := &combinev1.ImportOperation{
		OperationId: i.ID, State: importStates[i.State], Phase: i.Phase, ReceivedBytes: i.ReceivedBytes, Revision: i.Revision,
		CreatedAt: timestamppb.New(i.CreatedAt), UpdatedAt: timestamppb.New(i.UpdatedAt),
	}
	if i.ErrorCode != 0 {
		out.Error = &commonv1.ProvisioningError{Code: commonv1.ProvisioningErrorCode(i.ErrorCode), Message: i.ErrorMessage}
	}
	if i.State == domain.ImportWaiting {
		out.StagedUntil = timestamppb.New(i.StagedUntil)
	}
	if !i.DisposedAt.IsZero() {
		out.StagedDisposedAt = timestamppb.New(i.DisposedAt)
	}
	if i.State == domain.ImportPublished {
		repo, err := s.cfg.Store.GetRepoByID(ctx, i.RepoID)
		if errors.Is(err, domain.ErrRepoNotFound) {
			// Somebody deleted it since.
			repo, err = &domain.Repo{ID: i.RepoID, Name: i.Name, Private: isTeam(i.Audience)}, nil
		}
		if err != nil {
			return nil, failed(ctx, "read an imported repository", err)
		}
		out.Repo = show(repo)
		if i.GrantID != "" {
			g, err := s.cfg.Store.LockForgeGrant(ctx, i.GrantID)
			if err != nil {
				return nil, failed(ctx, "read a grant", err)
			}
			out.ForgeGrant = grants.Show(g)
		}
	}
	return out, nil
}

var importStates = map[domain.ImportState]combinev1.ImportState{
	domain.ImportRunning:   combinev1.ImportState_IMPORT_STATE_RUNNING,
	domain.ImportWaiting:   combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION,
	domain.ImportPublished: combinev1.ImportState_IMPORT_STATE_PUBLISHED,
	domain.ImportFailed:    combinev1.ImportState_IMPORT_STATE_FAILED,
	domain.ImportCancelled: combinev1.ImportState_IMPORT_STATE_CANCELLED,
	domain.ImportExpired:   combinev1.ImportState_IMPORT_STATE_EXPIRED,
}

func isTeam(scope int32) bool {
	return commonv1.AudienceScope(scope) == commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM
}

// knownImport authorizes a call about an import and returns it. An import of somebody
// else is refused like one that doesn't exist.
func (s *Service) knownImport(ctx context.Context, caller domain.Caller, c *commonv1.DelegatedExecutionContext, operation delegation.Operation, id string) (*domain.RepoImport, delegation.Request, *delegation.Error) {
	ask := delegation.Request{Operation: operation}
	claim, refused := delegation.Execution(c)
	if refused != nil {
		return nil, ask, refused
	}
	ask.Claim = claim
	if id == "" || len(id) > maxKey {
		return nil, ask, invalid("operation_id is required.")
	}
	if !s.canImport() {
		return nil, ask, notHere()
	}
	i, err := s.cfg.Store.LockImport(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, ask, failed(ctx, "read an import", err)
	}
	mine := err == nil && i.CallerID == caller.Subject && i.ActorIssuer == claim.Issuer && i.ActorSubject == claim.Actor.ID && i.TeamID == claim.TeamID
	if mine {
		ask.ProjectID, ask.Target = i.ProjectID, i.Name
	}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, ask); refused != nil {
		return nil, ask, refused
	}
	if !mine {
		return nil, ask, delegation.Denied("no such import of this service, person and team")
	}
	if i.RunID != claim.RunID || i.StepID != claim.StepID {
		return nil, ask, invalid("The import belongs to another run or step.")
	}
	return i, ask, nil
}

// GetImport returns an import as it is now.
func (s *Service) GetImport(ctx context.Context, caller domain.Caller, req *combinev1.GetImportRequest, show ShowRepo) (*combinev1.GetImportResponse, *delegation.Error) {
	i, _, refused := s.knownImport(ctx, caller, req.GetContext(), delegation.ReadImport, req.GetOperationId())
	if refused != nil {
		return nil, refused
	}
	if refused := s.expire(ctx, i); refused != nil {
		return nil, refused
	}
	shown, refused := s.showImport(ctx, i.ID, show)
	return &combinev1.GetImportResponse{Operation: shown}, refused
}

// expire ends the import if nobody confirmed it in time.
func (s *Service) expire(ctx context.Context, i *domain.RepoImport) *delegation.Error {
	if !s.overdue(i) {
		return nil
	}
	if _, err := s.end(ctx, i.ID, domain.ImportExpired, nil, nil); err != nil {
		return failed(ctx, "end an import", err)
	}
	s.dispose(ctx, i.ID)
	return nil
}

func (s *Service) overdue(i *domain.RepoImport) bool {
	return i.State == domain.ImportWaiting && !s.cfg.Imports.Now().Before(i.StagedUntil)
}

// keep returns what stores the key of c together with a change to an import. A
// repeated call shows the import as it is then, so there is no result to keep.
func (c *call) keep(i *domain.RepoImport) func(context.Context, domain.Store) error {
	return func(ctx context.Context, tx domain.Store) error {
		op := c.operation(i.ID, i.Name, i.ProjectID)
		created, err := tx.ReserveProvisioning(ctx, op)
		if err != nil {
			return err
		}
		if !created { // an equal call at the same time, or another one with this key
			now, err := tx.LockProvisioning(ctx, c.key)
			if err != nil {
				return err
			}
			if refused := c.same(now); refused != nil {
				return refused
			}
			return nil
		}
		return finish(ctx, tx, op, statusOK, i.ID, 0, &combinev1.GetImportResponse{})
	}
}

// CancelImport stops an import. It never touches a repository that is there already.
func (s *Service) CancelImport(ctx context.Context, caller domain.Caller, req *combinev1.CancelImportRequest, show ShowRepo) (*combinev1.CancelImportResponse, *delegation.Error) {
	i, ask, refused := s.knownImport(ctx, caller, req.GetContext(), delegation.CancelImport, req.GetOperationId())
	if refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, ask.Claim, delegation.CancelImport, req)
	if refused != nil {
		return nil, refused
	}
	op, refused := s.find(ctx, c)
	if refused != nil {
		return nil, refused
	}
	if op == nil {
		if _, err := s.end(ctx, i.ID, domain.ImportCancelled, nil, c.keep(i)); err != nil {
			return nil, s.refusal(ctx, "cancel an import", err)
		}
	}
	s.stopImport(ctx, i.ID)
	s.dispose(ctx, i.ID)
	shown, refused := s.showImport(ctx, i.ID, show)
	if refused != nil {
		return nil, refused
	}
	if repo := shown.GetRepo(); repo != nil {
		shown.Retained = []*commonv1.RetainedResource{{
			Service: "combine", Kind: "repository", Id: repo.GetId(), Name: repo.GetName(),
			Reason: commonv1.RetentionReason_RETENTION_REASON_NEVER_REMOVED, CreateRevision: shown.GetRevision(),
		}}
	}
	return &combinev1.CancelImportResponse{Operation: shown}, nil
}

// WithdrawImport ends an import because its source was taken back. It returns
// whether that ended it: a published import stays.
func (s *Service) WithdrawImport(ctx context.Context, id string) (bool, error) {
	if !s.canImport() {
		return false, domain.ErrNotFound
	}
	ended, err := s.end(ctx, id, domain.ImportCancelled, nil, nil)
	if err != nil {
		return false, err
	}
	s.stopImport(ctx, id)
	s.dispose(ctx, id)
	return ended, nil
}

// ResumeImport publishes the content of an import that waits, to the audience that
// the person confirmed now.
func (s *Service) ResumeImport(ctx context.Context, caller domain.Caller, req *combinev1.ResumeImportRequest, show ShowRepo) (*combinev1.ResumeImportResponse, *delegation.Error) {
	i, ask, refused := s.knownImport(ctx, caller, req.GetContext(), delegation.ResumeImport, req.GetOperationId())
	if refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, ask.Claim, delegation.ResumeImport, req)
	if refused != nil {
		return nil, refused
	}
	op, refused := s.find(ctx, c)
	if refused != nil {
		return nil, refused
	}
	if op == nil {
		if refused := s.resume(ctx, c, ask, i, req); refused != nil {
			return nil, refused
		}
	}
	s.dispose(ctx, i.ID)
	shown, refused := s.showImport(ctx, i.ID, show)
	return &combinev1.ResumeImportResponse{Operation: shown}, refused
}

func (s *Service) resume(ctx context.Context, c *call, ask delegation.Request, i *domain.RepoImport, req *combinev1.ResumeImportRequest) *delegation.Error {
	scope := req.GetRequestedAudience()
	if refused := supportedAudience(scope, scope == commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM); refused != nil {
		return refused
	}
	if i.State == domain.ImportWaiting && !s.overdue(i) {
		if _, refused := s.cfg.Gate.ConfirmAudience(ctx, c.caller, ask, scope, req.GetExpectedAudienceDigest()); refused != nil {
			return refused
		}
	}
	return s.publishOrEnd(ctx, i.ID, publication{
		caller: c.caller, ask: ask, scope: scope, digest: req.GetExpectedAudienceDigest(),
		ready: func(i *domain.RepoImport) bool { return i.State == domain.ImportWaiting },
		keep:  c.keep(i),
	})
}
