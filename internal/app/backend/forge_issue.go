package backend

import (
	"context"
	"fmt"
	"strings"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Page sizes of ListForgeIssues.
const (
	DefaultForgeIssueLimit = 30
	MaxForgeIssueLimit     = 100
)

// ForgeIssueList is a page of the issues of a repository's upstream.
type ForgeIssueList struct {
	Repo     string
	Upstream string
	domain.ForgeIssuePage
}

// ForgeIssueListInput selects issues of an upstream.
type ForgeIssueListInput struct {
	// State is open (default), closed or all.
	State string
	// Limit defaults to DefaultForgeIssueLimit.
	Limit  int
	Cursor string
}

// ForgeIssueCloseInput closes an upstream issue.
type ForgeIssueCloseInput struct {
	Comment string
	// Reason is completed, not_planned or, for the forge's default, empty.
	Reason string
}

func invalidIssue(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidForgeIssueRequest, fmt.Sprintf(format, args...))
}

// forgeIssueContext resolves a repository's upstream and its issue port.
func (d *Backend) forgeIssueContext(ctx context.Context, name string) (*domain.Repo, domain.ForgeRepoRef, domain.ForgeIssues, error) {
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, ref, nil, err
	}
	f, err := d.forge(ref)
	if err != nil {
		return nil, ref, nil, err
	}
	issues, ok := f.(domain.ForgeIssues)
	if !ok {
		return nil, ref, nil, domain.Unsupported(f.Kind(), "upstream issues")
	}
	return repo, ref, issues, nil
}

func checkIssueNumber(number int) error {
	if number <= 0 {
		return invalidIssue("invalid issue number %d", number)
	}
	return nil
}

// ListForgeIssues returns a page of the issues of a repository's upstream,
// without its pull requests.
func (d *Backend) ListForgeIssues(ctx context.Context, name string, in ForgeIssueListInput) (*ForgeIssueList, error) {
	state := strings.ToLower(strings.TrimSpace(in.State))
	switch state {
	case "":
		state = domain.ForgeIssueStateOpen
	case domain.ForgeIssueStateOpen, domain.ForgeIssueStateClosed, domain.ForgeIssueStateAll:
	default:
		return nil, invalidIssue("state must be open, closed or all, not %q", in.State)
	}
	if in.Limit == 0 {
		in.Limit = DefaultForgeIssueLimit
	}
	if in.Limit < 1 || in.Limit > MaxForgeIssueLimit {
		return nil, invalidIssue("limit must be from 1 to %d", MaxForgeIssueLimit)
	}
	repo, ref, issues, err := d.forgeIssueContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	page, err := issues.ListIssues(ctx, ref, domain.ForgeIssueListOptions{State: state, Limit: in.Limit, Cursor: in.Cursor})
	if err != nil {
		return nil, err
	}
	return &ForgeIssueList{Repo: repo.Name, Upstream: ref.String(), ForgeIssuePage: *page}, nil
}

// GetForgeIssue returns an issue of a repository's upstream with its comments.
func (d *Backend) GetForgeIssue(ctx context.Context, name string, number int) (*domain.ForgeIssue, error) {
	if err := checkIssueNumber(number); err != nil {
		return nil, err
	}
	_, ref, issues, err := d.forgeIssueContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	return issues.GetIssue(ctx, ref, number)
}

// writeForgeIssue runs a write on an upstream issue and records it, or the
// forge's refusal, in the audit log.
func writeForgeIssue[T any](ctx context.Context, d *Backend, action, name string, number int, actor ForgePRActor, attrs []any,
	write func(context.Context, domain.ForgeIssues, domain.ForgeRepoRef) (T, error),
) (T, error) {
	var none T
	if err := checkIssueNumber(number); err != nil {
		return none, err
	}
	repo, ref, issues, err := d.forgeIssueContext(ctx, name)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	logger := d.issueAudit(action, repo, ref, number, actor).With(attrs...)
	out, err := write(ctx, issues, ref)
	if err != nil {
		logger.Warn("forge issue "+action+" failed", "err", err)
		return none, err
	}
	logger.Info("forge issue " + action)
	return out, nil
}

func (d *Backend) issueAudit(action string, repo *domain.Repo, ref domain.ForgeRepoRef, number int, actor ForgePRActor) *log.Logger {
	logger := d.logger.With(
		"audit", "forge_issue_"+action, "action", action, "actor_id", actor.ActorID, "actor_name", actor.ActorName,
		"repo", repo.Name, "upstream", ref.String(), "issue_number", number,
	)
	if actor.OnBehalfOf != "" {
		logger = logger.With("on_behalf_of", actor.OnBehalfOf)
	}
	return logger
}

// CommentForgeIssue posts a comment on an issue of a repository's upstream.
func (d *Backend) CommentForgeIssue(ctx context.Context, name string, number int, body string, actor ForgePRActor) (*domain.ForgeIssueComment, error) {
	if strings.TrimSpace(body) == "" {
		return nil, invalidIssue("a comment needs a body")
	}
	return writeForgeIssue(ctx, d, "comment", name, number, actor, nil,
		func(ctx context.Context, issues domain.ForgeIssues, ref domain.ForgeRepoRef) (*domain.ForgeIssueComment, error) {
			return issues.CommentIssue(ctx, ref, number, body)
		})
}

// CloseForgeIssue closes an issue of a repository's upstream, posting the
// comment first if set. Closing a closed issue succeeds.
func (d *Backend) CloseForgeIssue(ctx context.Context, name string, number int, in ForgeIssueCloseInput, actor ForgePRActor) (*domain.ForgeIssue, error) {
	reason := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(in.Reason), "-", "_"))
	switch reason {
	case "", domain.ForgeIssueCompleted, domain.ForgeIssueNotPlanned:
	default:
		return nil, invalidIssue("reason must be completed or not_planned, not %q", in.Reason)
	}
	return writeForgeIssue(ctx, d, "close", name, number, actor, []any{"reason", reason, "commented", in.Comment != ""},
		func(ctx context.Context, issues domain.ForgeIssues, ref domain.ForgeRepoRef) (*domain.ForgeIssue, error) {
			return issues.CloseIssue(ctx, ref, number, domain.ForgeIssueCloseRequest{Comment: in.Comment, Reason: reason})
		})
}

// ReopenForgeIssue reopens an issue of a repository's upstream, posting comment
// first if set. Reopening an open issue succeeds.
func (d *Backend) ReopenForgeIssue(ctx context.Context, name string, number int, comment string, actor ForgePRActor) (*domain.ForgeIssue, error) {
	return writeForgeIssue(ctx, d, "reopen", name, number, actor, []any{"commented", comment != ""},
		func(ctx context.Context, issues domain.ForgeIssues, ref domain.ForgeRepoRef) (*domain.ForgeIssue, error) {
			return issues.ReopenIssue(ctx, ref, number, domain.ForgeIssueReopenRequest{Comment: comment})
		})
}
