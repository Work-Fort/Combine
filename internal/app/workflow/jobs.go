package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// providerHere is the provider of a pull request of Combine itself.
	providerHere = "combine"
	maxKey       = 200
)

var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// common is what all requests have.
type common struct {
	claim  delegation.Claim
	target *commonv1.WorkflowActionTarget
	key    string
	repoID int64
	// grant is the ID of the grant, and use what it is needed for. use is nil for what
	// happens here.
	grant string
	use   *grants.Use
}

func (c *common) base() *common { return c }

func (c *common) after(context.Context, *attempt) error { return nil }

// job is a valid request.
type job interface {
	base() *common
	operation() delegation.Operation
	// check makes the checks that don't need the forge, for the caller in ctx.
	check(ctx context.Context, s *Service, repo *domain.Repo) error
	// do makes the last checks and the write. access is nil without a grant.
	do(ctx context.Context, t *attempt, access *grants.Access) (proto.Message, error)
	// find looks for the write, and returns nil if it isn't there.
	find(ctx context.Context, t *attempt, access *grants.Access) (proto.Message, error)
	// after does what must wait until the grant isn't used any more.
	after(ctx context.Context, t *attempt) error
}

// newRequest returns an empty request of the kind that an operation stores.
func newRequest(operation string) (proto.Message, error) {
	switch operation {
	case domain.CapDelegateWorkflowPublish:
		return &combinev1.PublishForkBranchRequest{}, nil
	case domain.CapDelegateWorkflowOpenPR:
		return &combinev1.CreateUpstreamPullRequestRequest{}, nil
	case domain.CapDelegateWorkflowUpdatePR:
		return &combinev1.UpdateUpstreamPullRequestRequest{}, nil
	case domain.CapDelegateWorkflowMerge:
		return &combinev1.WorkflowMergeRequest{}, nil
	}
	return nil, fmt.Errorf("unknown workflow operation %q", operation)
}

type request interface {
	proto.Message
	GetContext() *commonv1.WorkflowActionContext
	GetIdempotencyKey() string
	GetRepoId() string
	GetExpectedGrantRevision() int64
}

func parse(req proto.Message) (job, *delegation.Error) {
	r, ok := req.(request)
	if !ok {
		return nil, invalid("The body is not a valid request for this call.")
	}
	claim, refused := delegation.Workflow(r.GetContext())
	if refused != nil {
		return nil, refused
	}
	c := common{claim: claim, target: claim.Target, key: r.GetIdempotencyKey()}
	if strings.TrimSpace(c.key) == "" || utf8.RuneCountInString(c.key) > maxKey {
		return nil, invalid("idempotency_key is required, with at most 200 characters.")
	}
	if c.repoID, ok = repoID(r.GetRepoId()); !ok {
		return nil, invalid("repo_id is not the ID of a repository.")
	}
	if !fullSHA.MatchString(c.target.GetExpectedHeadSha()) {
		return nil, invalid("context.target.expected_head_sha must be a full commit SHA in lowercase.")
	}
	if backend.ValidateBranchName(c.target.GetBaseRef()) != nil || !validBranch(c.target.GetBaseRef()) {
		return nil, invalid("context.target.base_ref is not the name of a branch.")
	}
	needs := func(id string, action domain.ForgeGrantAction) *delegation.Error {
		if strings.TrimSpace(id) == "" {
			return consent("No access to the forge was given.")
		}
		c.grant = id
		c.use = &grants.Use{
			Grant: id, Revision: r.GetExpectedGrantRevision(), Action: action, Issuer: claim.Issuer, Actor: claim.Actor,
			ForgeRepoID: c.target.GetRepoId(), RepoID: c.repoID,
		}
		return nil
	}

	switch r := req.(type) {
	case *combinev1.PublishForkBranchRequest:
		if !validBranch(r.GetSourceBranch()) {
			return nil, invalid("source_branch is not the name of a branch.")
		}
		if c.target.GetPrNumber() != 0 {
			return nil, invalid("context.target.pr_number is not for this call.")
		}
		if r.ExpectedRemoteSha != nil && !fullSHA.MatchString(r.GetExpectedRemoteSha()) {
			return nil, invalid("expected_remote_sha must be a full commit SHA in lowercase.")
		}
		if r.GetCreateDefaultBranch() && r.ExpectedRemoteSha != nil {
			return nil, invalid("expected_remote_sha can't be used with create_default_branch.")
		}
		refused = needs(r.GetPublishGrantId(), domain.GrantPushBranch)
		return &publish{common: c, req: r}, refused
	case *combinev1.CreateUpstreamPullRequestRequest:
		if refused := checkContent(r.GetContent()); refused != nil {
			return nil, refused
		}
		if !validBranch(r.GetHeadBranch()) || r.GetHeadRepoId() == "" {
			return nil, invalid("head_repo_id and head_branch are required.")
		}
		if c.target.GetPrNumber() != 0 {
			return nil, invalid("A new pull request has no context.target.pr_number.")
		}
		refused = needs(r.GetPublishGrantId(), domain.GrantOpenPullRequest)
		return &openPR{common: c, req: r}, refused
	case *combinev1.UpdateUpstreamPullRequestRequest:
		if refused := checkContent(r.GetContent()); refused != nil {
			return nil, refused
		}
		if !validNumber(c.target.GetPrNumber()) {
			return nil, invalid("context.target.pr_number is required.")
		}
		refused = needs(r.GetPublishGrantId(), domain.GrantOpenPullRequest)
		return &updatePR{common: c, req: r}, refused
	case *combinev1.WorkflowMergeRequest:
		if !validNumber(c.target.GetPrNumber()) {
			return nil, invalid("context.target.pr_number is required.")
		}
		switch domain.MergeMethod(r.GetMergeMethod()) {
		case "", domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase:
		default:
			return nil, invalid("merge_method must be merge, squash or rebase.")
		}
		if c.target.GetProvider() == providerHere {
			if c.target.GetRepoId() != r.GetRepoId() {
				return nil, invalid("context.target.repo_id and repo_id name different repositories.")
			}
			if r.GetForgeGrantId() != "" || r.GetExpectedGrantRevision() != 0 {
				return nil, invalid("A pull request of Combine itself takes no forge_grant_id.")
			}
		} else {
			// That it is missing is only said after the merge policy was checked.
			_ = needs(r.GetForgeGrantId(), domain.GrantMerge)
		}
		return &merge{common: c, req: r}, nil
	}
	return nil, invalid("The body is not a valid request for this call.")
}

func repoID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0 && strconv.FormatInt(id, 10) == s
}

func validNumber(n int64) bool { return n > 0 && n <= 1<<31-1 }

// validBranch refuses what Git could take for something else than the name of a branch.
func validBranch(name string) bool {
	return backend.ValidateBranchName(name) == nil && strings.TrimSpace(name) == name && !strings.HasPrefix(name, "-") &&
		!strings.ContainsAny(name, "~^:\\\x7f") && !strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, ".lock") && !strings.Contains(name, "@{") && !strings.Contains(name, "//")
}

func checkContent(c *combinev1.UpstreamPullRequestContent) *delegation.Error {
	if strings.TrimSpace(c.GetTitle()) == "" || strings.ContainsAny(c.GetTitle(), "\r\n") {
		return invalid("content.title is required, in one line.")
	}
	sum := sha256.Sum256([]byte(c.GetTitle() + "\n" + c.GetBody()))
	if c.GetContentSha256() != hex.EncodeToString(sum[:]) {
		return invalid("content_sha256 is not that of the title and the body.")
	}
	return nil
}

// grantOf returns the grant, if it is for the provider that the target names. Everything
// else about it is checked by package grants.
func (c *common) grantOf(ctx context.Context, s *Service) (*domain.ForgeGrant, error) {
	g, err := s.cfg.Store.LockForgeGrant(ctx, c.grant)
	if errors.Is(err, domain.ErrNotFound) || err == nil && g.Provider != c.target.GetProvider() {
		return nil, consent("There is no access that can be used for this.")
	}
	return g, err
}

// forgeDefault returns the default branch on the forge as far as the grant knows.
func (c *common) forgeDefault(ctx context.Context, s *Service) string {
	if c.grant == "" {
		return ""
	}
	if g, err := s.cfg.Store.LockForgeGrant(ctx, c.grant); err == nil {
		return g.DefaultBranch
	}
	return ""
}

func prsOf(a *grants.Access) (domain.ForgePRs, error) {
	prs, ok := a.Forge.(domain.ForgePRs)
	if !ok {
		return nil, domain.Unsupported(a.Forge.Kind(), "upstream pull requests")
	}
	return prs, nil
}

// headRepo returns the fork that the branches are in, or nothing if there is none.
func headRepo(a *grants.Access) domain.ForgeRepoRef {
	if a.Upstream == nil {
		return domain.ForgeRepoRef{}
	}
	return a.Repo.Ref
}

// contribution returns the contribution of the repository, or nil without one.
func (c *common) contribution(ctx context.Context, s *Service) (*domain.RepoContribution, error) {
	out, err := s.cfg.Store.GetContribution(ctx, c.repoID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return out, err
}

func (c *common) ref(pr *domain.ForgePR) *combinev1.UpstreamPullRequestRef {
	return &combinev1.UpstreamPullRequestRef{
		Provider: c.target.GetProvider(), UpstreamRepoId: c.target.GetRepoId(), PrNumber: int64(pr.Number), Url: pr.URL,
		HeadSha: pr.HeadSHA, BaseRef: pr.TargetBranch,
	}
}

// publish pushes one commit to a branch.
type publish struct {
	common
	req *combinev1.PublishForkBranchRequest
}

func (p *publish) operation() delegation.Operation {
	return delegation.PublishBranch(p.target.GetBaseRef(), p.req.GetCreateDefaultBranch())
}

func (p *publish) check(ctx context.Context, s *Service, repo *domain.Repo) error {
	first := p.req.GetCreateDefaultBranch()
	c, err := p.contribution(ctx, s)
	if err != nil {
		return err
	}
	if c != nil && (first || p.target.GetRepoId() == c.UpstreamRepoID) {
		return &domain.MergeCeilingError{Reason: "The repository contributes through a fork: only branches of the fork are written, and never its main branch."}
	}
	if err := s.cfg.Backend.CheckPublishTarget(ctx, repo.Name, p.target.GetBaseRef(), p.forgeDefault(ctx, s), first); err != nil {
		return err
	}
	g, err := p.grantOf(ctx, s)
	if err != nil {
		return err
	}
	if first && (!g.New || !g.Allows(domain.GrantCreateRepository)) {
		return consent("The access is not for the first push into a repository that Combine created.")
	}
	return s.cfg.Backend.CheckSource(ctx, repo.Name, p.req.GetSourceBranch(), p.target.GetExpectedHeadSha())
}

func (p *publish) result() proto.Message {
	return &combinev1.PublishForkBranchResponse{
		Provider: p.target.GetProvider(), ForgeRepoId: p.target.GetRepoId(), Branch: p.target.GetBaseRef(), CommitSha: p.target.GetExpectedHeadSha(),
	}
}

func (p *publish) do(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	if !p.req.GetCreateDefaultBranch() && p.target.GetBaseRef() == a.Repo.DefaultBranch {
		// A repository without a branch has the name of one already.
		if err := t.s.cfg.Backend.CheckPublishTarget(ctx, t.repo.Name, p.target.GetBaseRef(), a.Repo.DefaultBranch, false); err != nil {
			return nil, err
		}
	}
	err := t.s.cfg.Backend.PublishByGrant(ctx, a, backend.GrantPush{
		Repo: t.repo.Name, Branch: p.target.GetBaseRef(), Commit: p.target.GetExpectedHeadSha(),
		Expected: p.req.GetExpectedRemoteSha(), First: p.req.GetCreateDefaultBranch(),
	}, t.write(ctx))
	return p.result(), err
}

func (p *publish) find(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	at, err := t.s.cfg.Backend.PublishedAt(ctx, a, t.repo.Name, p.target.GetBaseRef())
	if err != nil || at != p.target.GetExpectedHeadSha() {
		return nil, err
	}
	return p.result(), nil
}

// openPR opens a pull request.
type openPR struct {
	common
	req *combinev1.CreateUpstreamPullRequestRequest
	// opened is the pull request, for after.
	opened *domain.ForgePR
}

func (p *openPR) operation() delegation.Operation {
	return delegation.OpenPullRequest(p.target.GetBaseRef())
}

// done returns the answer about pr.
func (p *openPR) done(pr *domain.ForgePR) proto.Message {
	p.opened = pr
	return p.ref(pr)
}

// after makes the pull request one that Combine follows upstream.
func (p *openPR) after(ctx context.Context, t *attempt) error {
	if p.opened == nil {
		return nil
	}
	c, err := p.contribution(ctx, t.s)
	if c == nil || err != nil {
		return err
	}
	return t.s.cfg.Store.TrackContributionPR(ctx, &domain.ContributionPR{
		RepoID: c.RepoID, Number: int64(p.opened.Number), HeadBranch: p.req.GetHeadBranch(), HeadSHA: p.target.GetExpectedHeadSha(),
		BaseRef: p.target.GetBaseRef(), Open: true,
	})
}

func (p *openPR) check(ctx context.Context, s *Service, _ *domain.Repo) error {
	g, err := p.grantOf(ctx, s)
	if err != nil {
		return err
	}
	if p.req.GetHeadRepoId() != g.ForgeRepoID {
		return consent("The access is not for the repository of the head branch.")
	}
	if !g.Fork() && p.req.GetHeadBranch() == p.target.GetBaseRef() {
		return invalid("The head and the base are the same branch.")
	}
	return nil
}

func (p *openPR) do(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	prs, err := prsOf(a)
	if err != nil {
		return nil, err
	}
	if a.Upstream != nil {
		c, err := p.contribution(ctx, t.s)
		if err != nil {
			return nil, err
		}
		if base := p.target.GetBaseRef(); c == nil || base != c.UpstreamBaseRef && base != a.Upstream.DefaultBranch {
			return nil, consent("The access is not for pull requests into this branch of the upstream.")
		}
	}
	want := p.target.GetExpectedHeadSha()
	head, err := prs.BranchHead(ctx, a.Repo.Ref, p.req.GetHeadBranch())
	if err != nil && !errors.Is(err, domain.ErrForgeNotFound) {
		return nil, err
	}
	if head != want {
		return nil, &domain.HeadMovedError{Expected: want, Actual: head}
	}
	open, err := prs.ListPullRequests(ctx, a.Base().Ref, domain.ForgePRListOptions{Head: p.req.GetHeadBranch(), Base: p.target.GetBaseRef(), HeadRepo: headRepo(a)})
	if err != nil {
		return nil, err
	}
	if len(open) > 0 {
		return nil, refuse(codeNameTaken, fmt.Sprintf("Pull request #%d is open between these branches already.", open[0].Number))
	}
	w := t.write(ctx)
	if err := w.Sent(""); err != nil {
		return nil, err
	}
	pr, err := prs.CreatePullRequest(ctx, a.Base().Ref, domain.ForgePRCreateRequest{
		Title: p.req.GetContent().GetTitle(), Body: p.req.GetContent().GetBody(), Head: p.req.GetHeadBranch(), Base: p.target.GetBaseRef(), HeadRepo: headRepo(a),
	})
	switch {
	case err == nil:
		return p.done(pr), nil
	case backend.WriteRefused(err):
		w.Refused()
		return nil, err
	}
	// The answer is lost, not always the pull request.
	if out, ferr := p.find(ctx, t, a); ferr == nil && out != nil {
		return out, nil
	}
	return nil, err
}

// find returns the pull request between the branches that the account of the grant
// opened since the request was sent, also if it was closed or merged meanwhile.
func (p *openPR) find(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	prs, err := prsOf(a)
	if err != nil {
		return nil, err
	}
	account, err := a.Forge.GetAccount(ctx, a.Repo.Ref)
	if err != nil {
		return nil, err
	}
	list, err := prs.ListPullRequests(ctx, a.Base().Ref, domain.ForgePRListOptions{
		State: domain.ForgePRStateAll, Head: p.req.GetHeadBranch(), Base: p.target.GetBaseRef(), HeadRepo: headRepo(a),
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		// The clocks of the two may differ a little.
		if strings.EqualFold(list[i].Author, account.Login) && !list[i].CreatedAt.Before(t.a.SentAt.Add(-time.Minute)) {
			return p.done(&list[i]), nil
		}
	}
	return nil, nil
}

// updatePR changes the text of a pull request.
type updatePR struct {
	common
	req *combinev1.UpdateUpstreamPullRequestRequest
}

func (p *updatePR) operation() delegation.Operation {
	return delegation.UpdatePullRequest(p.target.GetBaseRef())
}

func (p *updatePR) check(ctx context.Context, s *Service, _ *domain.Repo) error {
	_, err := p.grantOf(ctx, s)
	return err
}

// read returns the pull request, and whether it has the text already.
func (p *updatePR) read(ctx context.Context, a *grants.Access) (domain.ForgePRs, *domain.ForgePR, bool, error) {
	prs, err := prsOf(a)
	if err != nil {
		return nil, nil, false, err
	}
	pr, err := prs.GetPullRequest(ctx, a.Base().Ref, int(p.target.GetPrNumber()))
	if err != nil {
		return nil, nil, false, err
	}
	same := func(a, b string) bool {
		return strings.ReplaceAll(a, "\r\n", "\n") == strings.ReplaceAll(b, "\r\n", "\n")
	}
	return prs, pr, pr.Title == p.req.GetContent().GetTitle() && same(pr.Body, p.req.GetContent().GetBody()), nil
}

func (p *updatePR) do(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	prs, pr, done, err := p.read(ctx, a)
	if err != nil {
		return nil, err
	}
	account, err := a.Forge.GetAccount(ctx, a.Repo.Ref)
	if err != nil {
		return nil, err
	}
	switch {
	case !strings.EqualFold(pr.Author, account.Login):
		return nil, consent("The access is only for pull requests that were opened with it.")
	case pr.TargetBranch != p.target.GetBaseRef():
		return nil, domain.ErrTargetChanged
	case pr.HeadSHA != p.target.GetExpectedHeadSha():
		return nil, &domain.HeadMovedError{Expected: p.target.GetExpectedHeadSha(), Actual: pr.HeadSHA}
	case done:
		return p.ref(pr), nil
	case pr.State != domain.ForgePRStateOpen:
		return nil, invalid("The pull request is not open.")
	}
	w := t.write(ctx)
	if err := w.Sent(""); err != nil {
		return nil, err
	}
	title, body := p.req.GetContent().GetTitle(), p.req.GetContent().GetBody()
	now, err := prs.UpdatePullRequest(ctx, a.Base().Ref, pr.Number, domain.ForgePRUpdate{Title: &title, Body: &body})
	switch {
	case err == nil:
		return p.ref(now), nil
	case backend.WriteRefused(err):
		w.Refused()
		return nil, err
	}
	if out, ferr := p.find(ctx, t, a); ferr == nil && out != nil {
		return out, nil
	}
	return nil, err
}

func (p *updatePR) find(ctx context.Context, _ *attempt, a *grants.Access) (proto.Message, error) {
	_, pr, done, err := p.read(ctx, a)
	if err != nil || !done {
		return nil, err
	}
	return p.ref(pr), nil
}

// merge merges a pull request, here or on a forge.
type merge struct {
	common
	req *combinev1.WorkflowMergeRequest
	// policy is what was applied, and merged the outcome, for after.
	policy   domain.MergeCeiling
	revision int64
	merged   *backend.WorkflowMerged
}

func (m *merge) operation() delegation.Operation { return delegation.Merge(m.target.GetBaseRef()) }

func (m *merge) here() bool { return m.target.GetProvider() == providerHere }

func (m *merge) check(ctx context.Context, s *Service, repo *domain.Repo) error {
	if repo.MergeCeiling == domain.MergeCeilingUpstream {
		return &domain.MergeCeilingError{Reason: "The upstream maintainers decide."}
	}
	if m.claim.PolicyRevision != repo.MergeCeilingRevision {
		return refuse(codeStale, "The merge policy of the repository was changed. Look at it again.")
	}
	m.policy, m.revision = repo.MergeCeiling, repo.MergeCeilingRevision
	if err := s.cfg.Backend.CheckWorkflowMerge(ctx, repo.Name, m.target.GetBaseRef(), !m.here(), m.forgeDefault(ctx, s)); err != nil {
		return err
	}
	if m.here() {
		return nil
	}
	if m.use == nil {
		return consent("No access to the forge was given. Combine doesn't use its own.")
	}
	_, err := m.grantOf(ctx, s)
	return err
}

func (m *merge) input() backend.WorkflowMerge {
	return backend.WorkflowMerge{
		Number: m.target.GetPrNumber(), Base: m.target.GetBaseRef(), HeadSHA: m.target.GetExpectedHeadSha(),
		Method: domain.MergeMethod(m.req.GetMergeMethod()), Title: m.req.GetCommitTitle(), Message: m.req.GetCommitMessage(),
		DeleteBranch: m.req.GetDeleteBranch(),
	}
}

func (m *merge) result(out *backend.WorkflowMerged) proto.Message {
	m.merged = out
	return &combinev1.WorkflowMergeResponse{
		MergeSha: out.SHA, AlreadyMerged: out.Already, MergePolicy: commonv1.MergePolicy(m.policy), MergePolicyRevision: m.revision,
	}
}

func (m *merge) do(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	var out *backend.WorkflowMerged
	var err error
	if a == nil {
		out, err = t.s.cfg.Backend.MergeHere(ctx, t.repo, m.input(), t.a.BaseSHA, t.actor, t.write(ctx))
	} else {
		w := t.write(ctx)
		sent := w.Sent
		w.Sent = func(base string) error {
			// The policy may have changed since the checks began.
			now, err := t.s.cfg.Store.GetRepoByID(ctx, t.repo.ID)
			if err != nil {
				return err
			}
			if now.MergeCeilingRevision != m.revision {
				return refuse(codeStale, "The merge policy of the repository was changed. Look at it again.")
			}
			return sent(base)
		}
		out, err = t.s.cfg.Backend.MergeByGrant(ctx, a, t.repo, m.input(), w)
	}
	if err != nil {
		return nil, err
	}
	return m.result(out), nil
}

func (m *merge) find(ctx context.Context, t *attempt, a *grants.Access) (proto.Message, error) {
	out, _, err := t.s.cfg.Backend.MergedAt(ctx, a, m.target.GetPrNumber(), m.target.GetExpectedHeadSha())
	if err != nil || out == nil {
		return nil, err
	}
	out.Already, out.Method = false, domain.MergeMethod(m.req.GetMergeMethod())
	// It was sent with this revision.
	m.policy, m.revision = t.repo.MergeCeiling, m.claim.PolicyRevision
	return m.result(out), nil
}

func (m *merge) after(ctx context.Context, t *attempt) error {
	if m.merged != nil && !m.here() && t.repo.Name != "" {
		t.s.cfg.Backend.AfterForgeMerge(context.WithoutCancel(ctx), t.repo, m.merged, t.actor)
	}
	return nil
}
