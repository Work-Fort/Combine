package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

type redeliveryResponse struct {
	DeliveryID      uuid.UUID `json:"delivery_id"`
	RedeliveredFrom uuid.UUID `json:"redelivered_from"`
	Success         bool      `json:"success"`
	ResponseStatus  int       `json:"response_status"`
	Error           string    `json:"error,omitempty"`
}

type bulkRedeliveryResponse struct {
	Sent      int `json:"sent"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
	Remaining int `json:"remaining"`
}

// webhookForRedelivery checks the caller's right to manage the webhook in the
// path and returns its repository and ID. It answers and returns nil if the
// request ends here.
func webhookForRedelivery(w http.ResponseWriter, r *http.Request) (*domain.Repo, int64) {
	ctx := r.Context()
	if domain.IdentityFromContext(ctx) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, 0
	}
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return nil, 0
	}
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
		return nil, 0
	}
	store := domain.StoreFromContext(ctx)
	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return nil, 0
	}
	if _, err := store.GetWebhookByID(ctx, repo.ID, id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
		return nil, 0
	}
	return repo, id
}

func redeliveryActor(ctx context.Context) backend.RedeliveryActor {
	id, name := ciActor(ctx)
	return backend.RedeliveryActor{ID: id, Name: name}
}

// redeliveryError describes why a receiver gave no answer. The full error can
// name internal addresses, so it is only logged.
func redeliveryError(err error) string {
	if err == nil {
		return ""
	}
	for _, known := range []error{webhook.ErrPrivateIP, webhook.ErrInternalScheme} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if netErr := net.Error(nil); errors.As(err, &netErr) && netErr.Timeout() {
		return "the webhook URL did not answer in time"
	}
	return "no complete answer from the webhook URL"
}

func handleRedeliverWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	repo, id := webhookForRedelivery(w, r)
	if repo == nil {
		return
	}
	delID, err := uuid.Parse(mux.Vars(r)["delivery_id"])
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid delivery ID"})
		return
	}
	ctx := r.Context()
	res, err := backend.FromContext(ctx).RedeliverWebhookDelivery(ctx, repo, id, delID, redeliveryActor(ctx))
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "delivery not found"})
	case errors.Is(err, backend.ErrWebhookInactive):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		log.FromContext(ctx).Error("failed to redeliver a webhook delivery", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to redeliver"})
	default:
		writeJSON(w, http.StatusOK, redeliveryResponse{
			DeliveryID:      res.ID,
			RedeliveredFrom: delID,
			Success:         res.Succeeded(),
			ResponseStatus:  res.ResponseStatus,
			Error:           redeliveryError(res.RequestError),
		})
	}
}

func handleRedeliverFailedWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	repo, id := webhookForRedelivery(w, r)
	if repo == nil {
		return
	}
	q := r.URL.Query()
	if q.Get("failed") != "true" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed=true is required"})
		return
	}
	since, err := time.Parse(time.RFC3339, q.Get("since"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "since is required, as an RFC 3339 time"})
		return
	}
	ctx := r.Context()
	res, err := backend.FromContext(ctx).RedeliverFailedWebhookDeliveries(ctx, repo, id, since, redeliveryActor(ctx))
	switch {
	case errors.Is(err, backend.ErrRedeliveryRunning), errors.Is(err, backend.ErrWebhookInactive):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		log.FromContext(ctx).Error("failed to redeliver failed webhook deliveries", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "stopped before all failed deliveries were sent again",
			"sent":  res.Sent, "skipped": res.Skipped, "failed": res.Failed, "remaining": res.Remaining,
		})
	default:
		writeJSON(w, http.StatusOK, bulkRedeliveryResponse(res))
	}
}
