package web

import (
	"context"
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

func reviewToProto(ctx context.Context, store domain.Store, rev *domain.PullRequestReview) *combinev1.PullRequestReview {
	return &combinev1.PullRequestReview{
		Id:        rev.ID,
		Author:    resolveIdentity(ctx, store, rev.AuthorID),
		State:     string(rev.State),
		Body:      rev.Body,
		CreatedAt: timestamppb.New(rev.CreatedAt),
		Comments: protoList(rev.Comments, func(c *domain.ReviewComment) *combinev1.ReviewComment {
			return &combinev1.ReviewComment{
				Id: c.ID, Path: c.Path, Line: int32(c.Line), Side: c.Side, Body: c.Body, CreatedAt: timestamppb.New(c.CreatedAt),
			}
		}),
	}
}

func handleListReviews(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	reviews, err := store.ListReviewsByPRID(ctx, pr.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list reviews"})
		return
	}

	writePlainList(w, r, http.StatusOK, protoList(reviews, func(rev *domain.PullRequestReview) *combinev1.PullRequestReview {
		return reviewToProto(ctx, store, rev)
	}))
}

func handleSubmitReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:write", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	var req combinev1.SubmitPullRequestReviewRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}

	state := domain.ReviewState(req.State)
	if state != domain.ReviewStateApproved &&
		state != domain.ReviewStateChangesRequested &&
		state != domain.ReviewStateCommented {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be approved, changes_requested, or commented"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	if pr.Status != domain.PullRequestStatusOpen {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot review a closed or merged pull request"})
		return
	}

	review := domain.PullRequestReview{
		PRID:     pr.ID,
		AuthorID: identity.ID,
		State:    state,
		Body:     req.Body,
	}

	// A merge policy may need a review of exactly the commit that is merged. The branch
	// may move while somebody reads it, so this is where it is now, like on a forge.
	if be := backend.FromContext(ctx); be != nil {
		reviewed := *pr
		be.CapturePullRequestCommits(ctx, repoName, &reviewed)
		review.HeadSHA = reviewed.HeadSHA
	}

	for _, c := range req.Comments {
		side := c.Side
		if side == "" {
			side = "right"
		}
		review.Comments = append(review.Comments, &domain.ReviewComment{
			Path: c.Path,
			Line: int(c.Line),
			Side: side,
			Body: c.Body,
		})
	}

	// The review has the comments the author was drafting.
	err = store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.CreateReview(ctx, &review); err != nil {
			return err
		}
		return tx.ClearReviewDrafts(ctx, pr.ID, identity.ID)
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to submit review"})
		return
	}

	writePlain(w, r, http.StatusCreated, reviewToProto(ctx, store, &review))

	// Fire webhook.
	sendEvent(ctx, repo, identity, domain.PullRequestReviewed{PullRequest: pr, Review: &review})
}
