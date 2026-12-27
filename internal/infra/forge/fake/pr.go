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
	reviews  map[int][]domain.ForgePRReviewRequest
	comments map[int][]string
	merges   map[int][]domain.ForgePRMergeRequest
	files    map[int][]domain.ForgePRFile
	nextID   int64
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

// PutPR sets a pull request. Its source branch exists on the forge when it
// is in the repository itself.
func (f *Forge) PutPR(ref domain.ForgeRepoRef, pr domain.ForgePR) {
	f.editPRs(ref, func(p *prState) {
		c := clone(pr)
		p.prs[pr.Number] = &c
		if pr.SourceBranch != "" && strings.EqualFold(pr.HeadRepo, ref.Owner+"/"+ref.Name) {
			p.branches[pr.SourceBranch] = true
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
	state := opts.State
	if state == "" {
		state = domain.ForgePRStateOpen
	}
	out := []domain.ForgePR{}
	for _, pr := range p.prs {
		if state == domain.ForgePRStateAll || pr.State == state {
			out = append(out, clone(*pr))
		}
	}
	slices.SortFunc(out, func(a, b domain.ForgePR) int { return b.Number - a.Number })
	return out, nil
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
