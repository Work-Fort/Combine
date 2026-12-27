package fake

import (
	"context"
	"crypto/sha1" //nolint:gosec // fake commit IDs, not security
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgePRs = (*Forge)(nil)

// prState is the pull request state of a repository.
type prState struct {
	prs      map[int]*domain.ForgePR
	branches map[string]bool
	// heads are the commits of the branches, as far as a test set them.
	heads    map[string]string
	verdicts map[int][]domain.ForgePRReview
	// createHook, when set, runs after a pull request was opened. Its error is the
	// answer, as if that got lost.
	createHook func(pr *domain.ForgePR) error
	reviews    map[int][]domain.ForgePRReviewRequest
	comments   map[int][]string
	merges     map[int][]domain.ForgePRMergeRequest
	files      map[int][]domain.ForgePRFile
	nextID     int64
	// deny, when set, is the permission every pull request call lacks.
	deny string
	// mergeHook, when set, runs before a merge; an error fails it.
	mergeHook func(pr *domain.ForgePR) error
	deleteErr error
}

func (f *Forge) prState(ctx context.Context, ref domain.ForgeRepoRef) (*prState, error) {
	st, err := f.enter(ctx, ref, true, "")
	if err != nil {
		return nil, err
	}
	if st.pr == nil {
		st.pr = &prState{
			heads: map[string]string{}, verdicts: map[int][]domain.ForgePRReview{},
			prs: map[int]*domain.ForgePR{}, branches: map[string]bool{}, reviews: map[int][]domain.ForgePRReviewRequest{},
			comments: map[int][]string{}, merges: map[int][]domain.ForgePRMergeRequest{},
			files: map[int][]domain.ForgePRFile{},
		}
	}
	if st.pr.deny != "" {
		return nil, &domain.ForgePermissionError{Permission: st.pr.deny}
	}
	return st.pr, nil
}

// editPRs changes the pull request state of a repository, which must exist.
func (f *Forge) editPRs(ref domain.ForgeRepoRef, edit func(*prState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	if st == nil {
		panic("fake forge: unknown repository " + ref.String())
	}
	deny := ""
	if st.pr != nil {
		deny, st.pr.deny = st.pr.deny, ""
	}
	p, _ := f.prState(context.Background(), ref)
	p.deny = deny
	edit(p)
}

// allPRs returns the pull requests of every repository. Callers hold mu.
func (f *Forge) allPRs() []*domain.ForgePR {
	var out []*domain.ForgePR
	for _, st := range f.repos {
		if st.pr != nil {
			for _, pr := range st.pr.prs {
				out = append(out, pr)
			}
		}
	}
	return out
}

// PutPR sets a pull request. Its source branch exists on the forge when it
// is in the repository itself.
func (f *Forge) PutPR(ref domain.ForgeRepoRef, pr domain.ForgePR) {
	f.editPRs(ref, func(p *prState) {
		c := clone(pr)
		p.prs[pr.Number] = &c
		if pr.SourceBranch != "" && strings.EqualFold(pr.HeadRepo, ref.Owner+"/"+ref.Name) {
			p.branches[pr.SourceBranch] = true
			p.heads[pr.SourceBranch] = pr.HeadSHA
		}
	})
}

// PutPRFiles sets the changed files of a pull request.
func (f *Forge) PutPRFiles(ref domain.ForgeRepoRef, number int, files []domain.ForgePRFile) {
	f.editPRs(ref, func(p *prState) { p.files[number] = slices.Clone(files) })
}

// PR returns a pull request as the forge has it, or nil.
func (f *Forge) PR(ref domain.ForgeRepoRef, number int) *domain.ForgePR {
	var out *domain.ForgePR
	f.editPRs(ref, func(p *prState) {
		if pr := p.prs[number]; pr != nil {
			c := clone(*pr)
			out = &c
		}
	})
	return out
}

// PutBranch makes a branch exist on the forge.
func (f *Forge) PutBranch(ref domain.ForgeRepoRef, branch string) {
	f.editPRs(ref, func(p *prState) { p.branches[branch] = true })
}

// SetBranchHead makes a branch exist at a commit, and moves the open pull requests
// from it.
func (f *Forge) SetBranchHead(ref domain.ForgeRepoRef, branch, sha string) {
	f.editPRs(ref, func(p *prState) {
		p.branches[branch], p.heads[branch] = true, sha
		for _, pr := range f.allPRs() {
			if pr.SourceBranch == branch && pr.State == domain.ForgePRStateOpen && strings.EqualFold(pr.HeadRepo, ref.Owner+"/"+ref.Name) {
				pr.HeadSHA = sha
			}
		}
	})
}

// SetPRCreateHook runs hook, under the forge's lock, after each pull request that is
// opened. Its error is what the caller gets, although it was opened.
func (f *Forge) SetPRCreateHook(ref domain.ForgeRepoRef, hook func(pr *domain.ForgePR) error) {
	f.editPRs(ref, func(p *prState) { p.createHook = hook })
}

// PRCount returns how many pull requests there are.
func (f *Forge) PRCount(ref domain.ForgeRepoRef) (n int) {
	f.editPRs(ref, func(p *prState) { n = len(p.prs) })
	return n
}

// PutPRReview adds a review of somebody else.
func (f *Forge) PutPRReview(ref domain.ForgeRepoRef, number int, r domain.ForgePRReview) {
	f.editPRs(ref, func(p *prState) { p.verdicts[number] = append(p.verdicts[number], r) })
}

// HasBranch reports whether a branch exists on the forge.
func (f *Forge) HasBranch(ref domain.ForgeRepoRef, branch string) bool {
	var ok bool
	f.editPRs(ref, func(p *prState) { ok = p.branches[branch] })
	return ok
}

// DenyPRs makes every pull request call fail for lack of permission; ""
// allows them.
func (f *Forge) DenyPRs(ref domain.ForgeRepoRef, permission string) {
	f.editPRs(ref, func(p *prState) { p.deny = permission })
}

// SetPRMergeHook runs hook, under the forge's lock, before each merge; it may
// change the pull request, e.g. to merge it concurrently, and its error fails
// the merge. Nil removes it.
func (f *Forge) SetPRMergeHook(ref domain.ForgeRepoRef, hook func(pr *domain.ForgePR) error) {
	f.editPRs(ref, func(p *prState) { p.mergeHook = hook })
}

// SetDeleteBranchError makes DeleteBranch fail with err; nil lets it succeed.
func (f *Forge) SetDeleteBranchError(ref domain.ForgeRepoRef, err error) {
	f.editPRs(ref, func(p *prState) { p.deleteErr = err })
}

// PRReviews returns the reviews submitted on a pull request.
func (f *Forge) PRReviews(ref domain.ForgeRepoRef, number int) []domain.ForgePRReviewRequest {
	var out []domain.ForgePRReviewRequest
	f.editPRs(ref, func(p *prState) { out = slices.Clone(p.reviews[number]) })
	return out
}

// PRComments returns the comments posted on a pull request.
func (f *Forge) PRComments(ref domain.ForgeRepoRef, number int) []string {
	var out []string
	f.editPRs(ref, func(p *prState) { out = slices.Clone(p.comments[number]) })
	return out
}

// PRMerges returns the merge requests that merged a pull request.
func (f *Forge) PRMerges(ref domain.ForgeRepoRef, number int) []domain.ForgePRMergeRequest {
	var out []domain.ForgePRMergeRequest
	f.editPRs(ref, func(p *prState) { out = slices.Clone(p.merges[number]) })
	return out
}

func (p *prState) get(number int) (*domain.ForgePR, error) {
	pr := p.prs[number]
	if pr == nil {
		return nil, fmt.Errorf("%w: pull request #%d", domain.ErrForgeNotFound, number)
	}
	return pr, nil
}

// GetPullRequest implements domain.ForgePRs.
func (f *Forge) GetPullRequest(ctx context.Context, ref domain.ForgeRepoRef, number int) (*domain.ForgePR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	pr, err := p.get(number)
	if err != nil {
		return nil, err
	}
	c := clone(*pr)
	return &c, nil
}

// ListPullRequests implements domain.ForgePRs.
func (f *Forge) ListPullRequests(ctx context.Context, ref domain.ForgeRepoRef, opts domain.ForgePRListOptions) ([]domain.ForgePR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	from := opts.HeadRepo
	if from == (domain.ForgeRepoRef{}) {
		from = ref
	}
	state := opts.State
	if state == "" {
		state = domain.ForgePRStateOpen
	}
	out := []domain.ForgePR{}
	for _, pr := range p.prs {
		if opts.Base != "" && pr.TargetBranch != opts.Base ||
			opts.Head != "" && (pr.SourceBranch != opts.Head || !strings.EqualFold(pr.HeadRepo, from.Owner+"/"+from.Name)) {
			continue
		}
		if state == domain.ForgePRStateAll || pr.State == state {
			out = append(out, clone(*pr))
		}
	}
	slices.SortFunc(out, func(a, b domain.ForgePR) int { return b.Number - a.Number })
	return out, nil
}

// CreatePullRequest implements domain.ForgePRs. Like GitHub, it refuses a second open
// one between the same branches.
func (f *Forge) CreatePullRequest(ctx context.Context, ref domain.ForgeRepoRef, req domain.ForgePRCreateRequest) (*domain.ForgePR, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	from := req.HeadRepo
	if from == (domain.ForgeRepoRef{}) {
		from = ref
	}
	source, err := f.prState(ctx, from)
	if err != nil || !source.branches[req.Head] {
		return nil, fmt.Errorf("%w: no branch %s", domain.ErrInvalidForgePRRequest, req.Head)
	}
	self, number := from.Owner+"/"+from.Name, 0
	for n, pr := range p.prs {
		number = max(number, n)
		if pr.State == domain.ForgePRStateOpen && pr.HeadRepo == self && pr.SourceBranch == req.Head && pr.TargetBranch == req.Base {
			return nil, fmt.Errorf("%w: a pull request already exists for %s", domain.ErrInvalidForgePRRequest, req.Head)
		}
	}
	number++
	now := time.Now().UTC().Truncate(time.Second)
	pr := &domain.ForgePR{
		Number: number, Title: req.Title, Body: req.Body, State: domain.ForgePRStateOpen, Author: "octocat", AuthorAssociation: "MEMBER",
		SourceBranch: req.Head, TargetBranch: req.Base, HeadSHA: source.heads[req.Head], HeadRepo: self,
		URL: "https://" + ref.Host + "/" + ref.Owner + "/" + ref.Name + "/pull/" + strconv.Itoa(number), CreatedAt: now, UpdatedAt: now,
	}
	if a, _, err := f.account(ctx); err == nil && f.accounts != nil {
		pr.Author = a.Login
	}
	p.prs[number] = pr
	if p.createHook != nil {
		if err := p.createHook(pr); err != nil {
			return nil, err
		}
	}
	c := clone(*pr)
	return &c, nil
}

// BranchHead implements domain.ForgePRs.
func (f *Forge) BranchHead(ctx context.Context, ref domain.ForgeRepoRef, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return "", err
	}
	if !p.branches[branch] {
		return "", fmt.Errorf("%w: branch %s", domain.ErrForgeNotFound, branch)
	}
	return p.heads[branch], nil
}

// ListPullRequestReviews implements domain.ForgePRs.
func (f *Forge) ListPullRequestReviews(ctx context.Context, ref domain.ForgeRepoRef, number int) ([]domain.ForgePRReview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	if _, err := p.get(number); err != nil {
		return nil, err
	}
	return slices.Clone(p.verdicts[number]), nil
}

// ReviewPullRequest implements domain.ForgePRs.
func (f *Forge) ReviewPullRequest(ctx context.Context, ref domain.ForgeRepoRef, number int, req domain.ForgePRReviewRequest) (*domain.ForgePRReviewResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	pr, err := p.get(number)
	if err != nil {
		return nil, err
	}
	state := map[string]string{
		domain.ForgePRReviewApprove: "APPROVED", domain.ForgePRReviewComment: "COMMENTED", domain.ForgePRReviewRequestChanges: "CHANGES_REQUESTED",
	}[req.Event]
	if state == "" {
		return nil, fmt.Errorf("%w: unknown review event %q", domain.ErrInvalidForgePRRequest, req.Event)
	}
	if pr.State != domain.ForgePRStateOpen && req.Event != domain.ForgePRReviewComment {
		return nil, fmt.Errorf("%w: pull request #%d is closed", domain.ErrInvalidForgePRRequest, number)
	}
	p.reviews[number] = append(p.reviews[number], req)
	p.nextID++
	head := req.HeadSHA
	if head == "" {
		head = pr.HeadSHA
	}
	p.verdicts[number] = append(p.verdicts[number], domain.ForgePRReview{Author: "octocat", State: state, HeadSHA: head, Trusted: true})
	return &domain.ForgePRReviewResult{
		ID: p.nextID, State: state, Body: req.Body, HeadSHA: head, SubmittedAt: time.Now().UTC().Truncate(time.Second),
		URL: pr.URL + "#pullrequestreview-" + strconv.FormatInt(p.nextID, 10),
	}, nil
}

// MergePullRequest implements domain.ForgePRs.
func (f *Forge) MergePullRequest(ctx context.Context, ref domain.ForgeRepoRef, number int, req domain.ForgePRMergeRequest) (*domain.ForgePRMergeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	pr, err := p.get(number)
	if err != nil {
		return nil, err
	}
	if p.mergeHook != nil {
		if err := p.mergeHook(pr); err != nil {
			return nil, err
		}
	}
	switch {
	case pr.Merged:
		return nil, &domain.ForgePRAlreadyMergedError{MergeSHA: pr.MergeSHA}
	case pr.State != domain.ForgePRStateOpen || pr.Draft:
		return nil, fmt.Errorf("%w: pull request #%d is %s", domain.ErrForgePRNotMergeable, number, map[bool]string{true: "a draft", false: pr.State}[pr.Draft])
	case pr.Mergeable != nil && !*pr.Mergeable:
		return nil, fmt.Errorf("%w: pull request #%d has conflicts", domain.ErrForgePRNotMergeable, number)
	case pr.HeadSHA != req.HeadSHA:
		return nil, &domain.ForgePRHeadMismatchError{Expected: req.HeadSHA, Actual: pr.HeadSHA}
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%s#%d@%s/%s", ref, number, pr.HeadSHA, req.MergeMethod))) //nolint:gosec
	now := time.Now().UTC().Truncate(time.Second)
	pr.State, pr.Merged, pr.MergeSHA, pr.MergedAt, pr.UpdatedAt = domain.ForgePRStateClosed, true, hex.EncodeToString(sum[:]), &now, now
	p.merges[number] = append(p.merges[number], req)
	return &domain.ForgePRMergeResult{SHA: pr.MergeSHA, Merged: true, Message: "Pull Request successfully merged"}, nil
}

// ClosePullRequest implements domain.ForgePRs.
func (f *Forge) ClosePullRequest(ctx context.Context, ref domain.ForgeRepoRef, number int, req domain.ForgePRCloseRequest) (*domain.ForgePR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	pr, err := p.get(number)
	if err != nil {
		return nil, err
	}
	if req.Comment != "" {
		p.comments[number] = append(p.comments[number], req.Comment)
	}
	pr.State, pr.UpdatedAt = domain.ForgePRStateClosed, time.Now().UTC().Truncate(time.Second)
	c := clone(*pr)
	return &c, nil
}

// UpdatePullRequest implements domain.ForgePRs. Like GitHub, it refuses a new
// target branch for closed pull requests.
func (f *Forge) UpdatePullRequest(ctx context.Context, ref domain.ForgeRepoRef, number int, upd domain.ForgePRUpdate) (*domain.ForgePR, error) {
	if err := upd.Validate(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	pr, err := p.get(number)
	if err != nil {
		return nil, err
	}
	if upd.Base != nil {
		if pr.State != domain.ForgePRStateOpen {
			return nil, fmt.Errorf("%w: cannot change the base branch of closed pull request #%d", domain.ErrInvalidForgePRRequest, number)
		}
		pr.TargetBranch = *upd.Base
	}
	if upd.Title != nil {
		pr.Title = *upd.Title
	}
	if upd.Body != nil {
		pr.Body = *upd.Body
	}
	pr.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	c := clone(*pr)
	return &c, nil
}

// DeleteBranch implements domain.ForgePRs.
func (f *Forge) DeleteBranch(ctx context.Context, ref domain.ForgeRepoRef, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return err
	}
	if p.deleteErr != nil {
		return p.deleteErr
	}
	if !p.branches[branch] {
		return fmt.Errorf("%w: branch %s", domain.ErrForgeNotFound, branch)
	}
	delete(p.branches, branch)
	return nil
}

// GetPullRequestDiff implements domain.ForgePRs.
func (f *Forge) GetPullRequestDiff(ctx context.Context, ref domain.ForgeRepoRef, number int, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.prState(ctx, ref)
	if err != nil {
		return nil, err
	}
	if _, err := p.get(number); err != nil {
		return nil, err
	}
	return domain.BuildForgePRDiff(p.files[number], false, lim)
}
