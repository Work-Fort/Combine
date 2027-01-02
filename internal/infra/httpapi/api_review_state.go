package web

import (
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

func reviewStateToProto(st *domain.SavedReviewState) *combinev1.PullRequestReviewState {
	return &combinev1.PullRequestReviewState{
		HeadSha:     st.HeadSHA,
		ViewedFiles: st.ViewedFiles,
		Drafts: protoList(st.Drafts, func(d domain.ReviewDraft) *combinev1.ReviewDraftComment {
			return &combinev1.ReviewDraftComment{Id: d.ID, Path: d.Path, Line: int32(d.Line), Side: d.Side, Body: d.Body}
		}),
	}
}

// reviewStatePull finds the pull request of a review state request and its
// caller, or answers the request and returns nil. Who may read a pull request
// may keep a state of their own for it.
func reviewStatePull(w http.ResponseWriter, r *http.Request) (*domain.Identity, *domain.PullRequest) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, nil
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return nil, nil
	}
	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return nil, nil
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)
	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return nil, nil
	}
	return identity, pr
}

func handleGetReviewState(w http.ResponseWriter, r *http.Request) {
	identity, pr := reviewStatePull(w, r)
	if pr == nil {
		return
	}
	ctx := r.Context()
	st, err := domain.StoreFromContext(ctx).GetSavedReviewState(ctx, pr.ID, identity.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read the review state"})
		return
	}
	if len(st.ViewedFiles) > 0 {
		head := pr.HeadSHA
		if be := backend.FromContext(ctx); be != nil {
			if c, err := be.ResolvePullRequestCommits(ctx, mux.Vars(r)["repo"], pr); err == nil {
				head = c.HeadSHA
			}
		}
		if st.HeadSHA != head {
			st.ViewedFiles = nil
		}
	}
	writeProto(w, r, http.StatusOK, reviewStateToProto(st))
}

func handlePutReviewState(w http.ResponseWriter, r *http.Request) {
	identity, pr := reviewStatePull(w, r)
	if pr == nil {
		return
	}
	ctx := r.Context()
	var req combinev1.PullRequestReviewState
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if len(req.ViewedFiles) > 0 && !isCommitSHA(req.HeadSha) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "viewed_files needs head_sha, a full commit SHA"})
		return
	}
	st := &domain.SavedReviewState{PRID: pr.ID, IdentityID: identity.ID, HeadSHA: req.HeadSha, ViewedFiles: req.ViewedFiles}
	for _, d := range req.Drafts {
		side := d.Side
		if side == "" {
			side = "right"
		}
		if d.Id == "" || d.Path == "" || d.Line < 1 || (side != "left" && side != "right") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a draft needs an id, a path, a line, and left or right as its side"})
			return
		}
		st.Drafts = append(st.Drafts, domain.ReviewDraft{ID: d.Id, Path: d.Path, Line: int(d.Line), Side: side, Body: d.Body})
	}
	if err := domain.StoreFromContext(ctx).PutSavedReviewState(ctx, st); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save the review state"})
		return
	}
	writeProto(w, r, http.StatusOK, reviewStateToProto(st))
}
