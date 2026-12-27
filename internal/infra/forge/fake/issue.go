package fake

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgeIssues = (*Forge)(nil)

// issueState is the issue state of a repository.
type issueState struct {
	issues map[int]*domain.ForgeIssue
	nextID int64
	// denyRead and denyWrite make reads and writes fail for lack of
	// permission.
	denyRead, denyWrite bool
}

func (st *repoState) issueState() *issueState {
	if st.issue == nil {
		st.issue = &issueState{issues: map[int]*domain.ForgeIssue{}, nextID: 1000}
	}
	return st.issue
}

func (f *Forge) editIssues(ref domain.ForgeRepoRef, edit func(*issueState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	if st == nil {
		panic("fake forge: unknown repository " + ref.String())
	}
	edit(st.issueState())
}

// PutIssue sets an issue with its comments.
func (f *Forge) PutIssue(ref domain.ForgeRepoRef, issue domain.ForgeIssue) {
	f.editIssues(ref, func(s *issueState) {
		c := clone(issue)
		c.CommentsCount = len(c.Comments)
		s.issues[issue.Number] = &c
	})
}

// Issue returns an issue as the forge has it, or nil.
func (f *Forge) Issue(ref domain.ForgeRepoRef, number int) *domain.ForgeIssue {
	var out *domain.ForgeIssue
	f.editIssues(ref, func(s *issueState) {
		if issue := s.issues[number]; issue != nil {
			c := clone(*issue)
			out = &c
		}
	})
	return out
}

// DenyIssues makes issue reads, writes or both fail for lack of permission.
func (f *Forge) DenyIssues(ref domain.ForgeRepoRef, read, write bool) {
	f.editIssues(ref, func(s *issueState) { s.denyRead, s.denyWrite = read, write })
}

func (f *Forge) enterIssues(ctx context.Context, ref domain.ForgeRepoRef, write bool) (*repoState, *issueState, error) {
	st, err := f.enter(ctx, ref, true, "")
	if err != nil {
		return nil, nil, err
	}
	s := st.issueState()
	switch {
	case write && s.denyWrite:
		return nil, nil, &domain.ForgePermissionError{Permission: "issues:write"}
	case !write && s.denyRead:
		return nil, nil, &domain.ForgePermissionError{Permission: "issues:read"}
	}
	return st, s, nil
}

// findIssue returns the stored issue. Pull requests share the numbers.
func (f *Forge) findIssue(ctx context.Context, ref domain.ForgeRepoRef, number int, write bool) (*issueState, *domain.ForgeIssue, error) {
	st, s, err := f.enterIssues(ctx, ref, write)
	if err != nil {
		return nil, nil, err
	}
	if issue := s.issues[number]; issue != nil {
		return s, issue, nil
	}
	if st.pr != nil && st.pr.prs[number] != nil {
		return nil, nil, fmt.Errorf("%w: #%d is a pull request", domain.ErrForgeIssueNotFound, number)
	}
	return nil, nil, fmt.Errorf("%w: #%d", domain.ErrForgeIssueNotFound, number)
}

// ListIssues implements domain.ForgeIssues. Its cursor is the number of the
// last issue of the page before.
func (f *Forge) ListIssues(ctx context.Context, ref domain.ForgeRepoRef, opts domain.ForgeIssueListOptions) (*domain.ForgeIssuePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, s, err := f.enterIssues(ctx, ref, false)
	if err != nil {
		return nil, err
	}
	before := 0
	if opts.Cursor != "" {
		if before, err = strconv.Atoi(opts.Cursor); err != nil || before <= 0 {
			return nil, fmt.Errorf("%w: unknown cursor %q", domain.ErrInvalidForgeIssueRequest, opts.Cursor)
		}
	}
	state := opts.State
	if state == "" {
		state = domain.ForgeIssueStateOpen
	}
	out := &domain.ForgeIssuePage{Issues: []domain.ForgeIssue{}}
	for _, issue := range s.issues {
		if (state == domain.ForgeIssueStateAll || issue.State == state) && (before == 0 || issue.Number < before) {
			c := clone(*issue)
			c.Comments = nil
			out.Issues = append(out.Issues, c)
		}
	}
	slices.SortFunc(out.Issues, func(a, b domain.ForgeIssue) int { return b.Number - a.Number })
	if len(out.Issues) > opts.Limit {
		out.Issues = out.Issues[:opts.Limit]
		out.NextCursor = strconv.Itoa(out.Issues[opts.Limit-1].Number)
	}
	return out, nil
}

// GetIssue implements domain.ForgeIssues.
func (f *Forge) GetIssue(ctx context.Context, ref domain.ForgeRepoRef, number int) (*domain.ForgeIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, issue, err := f.findIssue(ctx, ref, number, false)
	if err != nil {
		return nil, err
	}
	c := clone(*issue)
	return &c, nil
}

func (s *issueState) comment(issue *domain.ForgeIssue, body string) domain.ForgeIssueComment {
	s.nextID++
	now := time.Now().UTC().Truncate(time.Second)
	c := domain.ForgeIssueComment{
		ID: s.nextID, Author: "combine", Body: body, CreatedAt: now, UpdatedAt: now,
		URL: issue.URL + "#issuecomment-" + strconv.FormatInt(s.nextID, 10),
	}
	issue.Comments = append(issue.Comments, c)
	issue.CommentsCount++
	issue.UpdatedAt = now
	return c
}

// CommentIssue implements domain.ForgeIssues.
func (f *Forge) CommentIssue(ctx context.Context, ref domain.ForgeRepoRef, number int, body string) (*domain.ForgeIssueComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, issue, err := f.findIssue(ctx, ref, number, true)
	if err != nil {
		return nil, err
	}
	c := s.comment(issue, body)
	return &c, nil
}

// CloseIssue implements domain.ForgeIssues.
func (f *Forge) CloseIssue(ctx context.Context, ref domain.ForgeRepoRef, number int, req domain.ForgeIssueCloseRequest) (*domain.ForgeIssue, error) {
	return f.changeIssue(ctx, ref, number, req.Comment, func(issue *domain.ForgeIssue, now time.Time) {
		if issue.State != domain.ForgeIssueStateClosed {
			issue.State, issue.StateReason, issue.ClosedAt = domain.ForgeIssueStateClosed, domain.ForgeIssueCompleted, &now
		}
		if req.Reason != "" {
			issue.StateReason = req.Reason
		}
	})
}

// ReopenIssue implements domain.ForgeIssues.
func (f *Forge) ReopenIssue(ctx context.Context, ref domain.ForgeRepoRef, number int, req domain.ForgeIssueReopenRequest) (*domain.ForgeIssue, error) {
	return f.changeIssue(ctx, ref, number, req.Comment, func(issue *domain.ForgeIssue, _ time.Time) {
		if issue.State != domain.ForgeIssueStateOpen {
			issue.State, issue.StateReason, issue.ClosedAt = domain.ForgeIssueStateOpen, "reopened", nil
		}
	})
}

func (f *Forge) changeIssue(ctx context.Context, ref domain.ForgeRepoRef, number int, comment string, change func(*domain.ForgeIssue, time.Time)) (*domain.ForgeIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, issue, err := f.findIssue(ctx, ref, number, true)
	if err != nil {
		return nil, err
	}
	if comment != "" {
		s.comment(issue, comment)
	}
	change(issue, time.Now().UTC().Truncate(time.Second))
	c := clone(*issue)
	c.Comments = nil
	return &c, nil
}
