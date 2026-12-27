package web

import (
	"bytes"
	"net/http"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

// This file builds the answers of the repository API with the types of
// combine/v1/repo_api.proto. writeProto and writeProtoList send them.

// marshalAnswer is wire.Marshal for text that may not be valid UTF-8, such as
// CI logs and git data. ProtoJSON refuses such text; it is sent with the
// replacement character instead, as encoding/json does.
func marshalAnswer(m proto.Message) ([]byte, error) {
	body, err := wire.Marshal(m)
	if err == nil {
		return body, nil
	}
	m = proto.Clone(m)
	fixUTF8(m.ProtoReflect())
	return wire.Marshal(m)
}

// fixUTF8 replaces invalid UTF-8 in the string fields of m. It doesn't look
// into maps, which no answer has.
func fixUTF8(m protoreflect.Message) {
	fix := func(v protoreflect.Value) protoreflect.Value {
		return protoreflect.ValueOfString(strings.ToValidUTF8(v.String(), "\uFFFD"))
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		isString, isMessage := fd.Kind() == protoreflect.StringKind, fd.Message() != nil
		switch {
		case fd.IsMap():
		case fd.IsList():
			for i, l := 0, v.List(); i < l.Len(); i++ {
				if isString {
					l.Set(i, fix(l.Get(i)))
				} else if isMessage {
					fixUTF8(l.Get(i).Message())
				}
			}
		case isString:
			m.Set(fd, fix(v))
		case isMessage:
			fixUTF8(v.Message())
		}
		return true
	})
}

// writeProtoList answers with a JSON array of messages.
func writeProtoList[M proto.Message](w http.ResponseWriter, r *http.Request, status int, list []M) {
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, m := range list {
		body, err := marshalAnswer(m)
		if err != nil {
			writeEncodeError(w, r, err)
			return
		}
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(body)
	}
	buf.WriteByte(']')
	writeJSONBody(w, status, buf.Bytes())
}

// protoTime leaves out a time that is not set.
func protoTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func protoTimePtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return protoTime(*t)
}

// plainTimePtr also keeps a zero time, for writePlain.
func plainTimePtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func protoList[T, M any](list []T, convert func(T) M) []M {
	out := make([]M, len(list))
	for i, v := range list {
		out[i] = convert(v)
	}
	return out
}

func publishToProto(p *backend.PublishResult) *combinev1.PublishBranchResponse {
	return &combinev1.PublishBranchResponse{
		Repo:           p.Repo,
		Branch:         p.Branch,
		UpstreamBranch: p.UpstreamBranch,
		Commit:         p.Commit,
		UpstreamUrl:    p.UpstreamURL,
		DryRun:         p.DryRun,
		Pushed:         p.Pushed,
		Forced:         p.Forced,
	}
}

func ciChecksToProto(c *backend.ForgeChecksResult) *combinev1.ListCiChecksResponse {
	return &combinev1.ListCiChecksResponse{
		Repo:     c.Repo,
		Upstream: c.Upstream,
		Sha:      c.SHA,
		Pr:       int64(c.PR),
		Summary: &combinev1.CiCheckSummary{
			Total:   int32(c.Summary.Total),
			Passed:  int32(c.Summary.Passed),
			Failed:  int32(c.Summary.Failed),
			Pending: int32(c.Summary.Pending),
			Other:   int32(c.Summary.Other),
		},
		Checks: protoList(c.Checks, func(c domain.ForgeCheck) *combinev1.CiCheck {
			return &combinev1.CiCheck{
				Name:        c.Name,
				State:       c.State,
				Status:      c.Status,
				Conclusion:  c.Conclusion,
				CheckId:     c.CheckID,
				RunId:       c.RunID,
				JobId:       c.JobID,
				HtmlUrl:     c.HTMLURL,
				App:         c.App,
				StartedAt:   protoTimePtr(c.StartedAt),
				CompletedAt: protoTimePtr(c.CompletedAt),
			}
		}),
	}
}

func ciStepToProto(s domain.ForgeJobStep) *combinev1.CiJobStep {
	return &combinev1.CiJobStep{
		Number:      int32(s.Number),
		Name:        s.Name,
		Status:      s.Status,
		Conclusion:  s.Conclusion,
		StartedAt:   protoTimePtr(s.StartedAt),
		CompletedAt: protoTimePtr(s.CompletedAt),
	}
}

func ciJobLogToProto(l *backend.ForgeJobLog) *combinev1.CiJobLog {
	return &combinev1.CiJobLog{
		Repo: l.Repo,
		Job: &combinev1.CiJob{
			Id:          l.Job.ID,
			RunId:       l.Job.RunID,
			Name:        l.Job.Name,
			Status:      l.Job.Status,
			Conclusion:  l.Job.Conclusion,
			HeadSha:     l.Job.HeadSHA,
			HtmlUrl:     l.Job.HTMLURL,
			StartedAt:   protoTimePtr(l.Job.StartedAt),
			CompletedAt: protoTimePtr(l.Job.CompletedAt),
			Steps:       protoList(l.Job.Steps, ciStepToProto),
		},
		Steps:     protoList(l.Steps, ciStepToProto),
		Full:      l.Full,
		Log:       l.Log,
		Excerpt:   l.Excerpt,
		Truncated: l.Truncated,
	}
}

func ciRerunToProto(c *backend.ForgeRerunResult) *combinev1.RerunFailedCiJobsResponse {
	return &combinev1.RerunFailedCiJobsResponse{
		Repo: c.Repo, RunId: c.RunID, HeadSha: c.HeadSHA, Reruns: int32(c.Reruns), MaxReruns: int32(c.MaxReruns),
	}
}

func ciCancelToProto(c *backend.ForgeCancelResult) *combinev1.CancelCiRunResponse {
	return &combinev1.CancelCiRunResponse{Repo: c.Repo, RunId: c.RunID, Force: c.Force}
}

func ciDispatchToProto(c *backend.ForgeDispatchResult) *combinev1.DispatchCiWorkflowResponse {
	return &combinev1.DispatchCiWorkflowResponse{
		Repo: c.Repo, Workflow: c.Workflow, Ref: c.Ref, RunId: c.RunID, HtmlUrl: c.HTMLURL, Note: c.Note,
	}
}

func upstreamPRToProto(p domain.ForgePR) *combinev1.UpstreamPullRequest {
	return &combinev1.UpstreamPullRequest{
		Number:            int64(p.Number),
		Title:             p.Title,
		Body:              p.Body,
		State:             p.State,
		Merged:            p.Merged,
		Draft:             p.Draft,
		Author:            p.Author,
		AuthorAssociation: p.AuthorAssociation,
		SourceBranch:      p.SourceBranch,
		TargetBranch:      p.TargetBranch,
		HeadSha:           p.HeadSHA,
		BaseSha:           p.BaseSHA,
		MergeSha:          p.MergeSHA,
		Url:               p.URL,
		HeadRepo:          p.HeadRepo,
		Mergeable:         p.Mergeable,
		MergeableState:    p.MergeableState,
		CreatedAt:         protoTime(p.CreatedAt),
		UpdatedAt:         protoTime(p.UpdatedAt),
		MergedAt:          protoTimePtr(p.MergedAt),
	}
}

func upstreamPRListToProto(l *backend.ForgePRList) *combinev1.ListUpstreamPullRequestsResponse {
	return &combinev1.ListUpstreamPullRequestsResponse{
		Repo: l.Repo, Upstream: l.Upstream, State: l.State, PullRequests: protoList(l.PullRequests, upstreamPRToProto),
	}
}

func upstreamReviewToProto(r *domain.ForgePRReviewResult) *combinev1.ReviewUpstreamPullRequestResponse {
	return &combinev1.ReviewUpstreamPullRequestResponse{
		Id: r.ID, State: r.State, Body: r.Body, HeadSha: r.HeadSHA, SubmittedAt: protoTime(r.SubmittedAt), Url: r.URL,
	}
}

func upstreamMergeToProto(m *backend.ForgePRMergeOutput) *combinev1.MergeUpstreamPullRequestResponse {
	return &combinev1.MergeUpstreamPullRequestResponse{
		Sha:                     m.SHA,
		Merged:                  m.Merged,
		AlreadyMerged:           m.AlreadyMerged,
		Message:                 m.Message,
		Repo:                    m.Repo,
		Upstream:                m.Upstream,
		Number:                  int64(m.Number),
		MergeMethod:             string(m.MergeMethod),
		TargetBranch:            m.TargetBranch,
		BaseSynced:              m.BaseSynced,
		BranchDeleted:           m.BranchDeleted,
		BranchDeleteWarning:     m.BranchDeleteWarning,
		LocalPullRequestsMerged: m.LocalPullRequestsMerged,
		LocalBranchDeleted:      m.LocalBranchDeleted,
	}
}

func upstreamIssueToProto(i domain.ForgeIssue) *combinev1.UpstreamIssue {
	return &combinev1.UpstreamIssue{
		Number:        int64(i.Number),
		Title:         i.Title,
		Body:          i.Body,
		State:         i.State,
		StateReason:   i.StateReason,
		Author:        i.Author,
		Labels:        i.Labels,
		Assignees:     i.Assignees,
		Url:           i.URL,
		CommentsCount: int32(i.CommentsCount),
		CreatedAt:     protoTime(i.CreatedAt),
		UpdatedAt:     protoTime(i.UpdatedAt),
		ClosedAt:      protoTimePtr(i.ClosedAt),
		Comments:      protoList(i.Comments, upstreamIssueCommentToProto),
	}
}

func upstreamIssueCommentToProto(c domain.ForgeIssueComment) *combinev1.UpstreamIssueComment {
	return &combinev1.UpstreamIssueComment{
		Id: c.ID, Author: c.Author, Body: c.Body, Url: c.URL, CreatedAt: protoTime(c.CreatedAt), UpdatedAt: protoTime(c.UpdatedAt),
	}
}

func upstreamIssueListToProto(l *backend.ForgeIssueList) *combinev1.ListUpstreamIssuesResponse {
	return &combinev1.ListUpstreamIssuesResponse{
		Repo: l.Repo, Upstream: l.Upstream, Issues: protoList(l.Issues, upstreamIssueToProto), NextCursor: l.NextCursor,
	}
}
