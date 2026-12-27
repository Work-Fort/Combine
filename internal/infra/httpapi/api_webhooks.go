package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// RegisterWebhookRoutes registers the webhook REST API routes on the given router.
func RegisterWebhookRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/webhooks", handleListWebhooks).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/webhooks", handleCreateWebhook).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/webhooks/{id:[0-9]+}", handleGetWebhook).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/webhooks/{id:[0-9]+}", handleUpdateWebhook).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}/webhooks/{id:[0-9]+}", handleDeleteWebhook).Methods("DELETE")
	r.HandleFunc("/repos/{repo:.+}/webhooks/{id:[0-9]+}/deliveries/redeliver", handleRedeliverFailedWebhookDeliveries).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/webhooks/{id:[0-9]+}/deliveries/{delivery_id}/redeliver", handleRedeliverWebhookDelivery).Methods("POST")
}

func contentTypeFromString(s string) int {
	switch s {
	case "form":
		return int(domain.WebhookContentTypeForm)
	default:
		return int(domain.WebhookContentTypeJSON)
	}
}

func contentTypeToString(ct int) string {
	switch domain.WebhookContentType(ct) {
	case domain.WebhookContentTypeForm:
		return "form"
	default:
		return "json"
	}
}

func webhookToProto(w *domain.Webhook, events []*domain.WebhookEvent) *combinev1.RepoWebhook {
	return &combinev1.RepoWebhook{
		Id:          w.ID,
		Url:         w.URL,
		Events:      protoList(events, func(e *domain.WebhookEvent) string { return domain.WebhookEventType(e.Event).String() }),
		ContentType: contentTypeToString(w.ContentType),
		Format:      w.Format,
		Active:      w.Active,
		CreatedAt:   timestamppb.New(w.CreatedAt),
		UpdatedAt:   timestamppb.New(w.UpdatedAt),
	}
}

// checkWebhookURL applies the delivery rules to a URL about to be saved. It
// answers 400 and returns false if they refuse it.
func checkWebhookURL(w http.ResponseWriter, r *http.Request, rawURL string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := backend.FromContext(ctx).CheckWebhookURL(ctx, rawURL)
	if err == nil {
		return true
	}
	msg := err.Error()
	// A lookup error names the DNS server, which callers need not know.
	if dnsErr := (*net.DNSError)(nil); errors.As(err, &dnsErr) {
		msg = webhook.ErrInvalidURL.Error() + ": cannot resolve hostname " + strconv.Quote(dnsErr.Name)
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
	return false
}

// sendEvent tells the webhooks of repo what by did. The answer to by is already
// written, so nobody hears of an error.
func sendEvent(ctx context.Context, repo *domain.Repo, by *domain.Identity, e domain.RepoEvent) {
	if be := backend.FromContext(ctx); be != nil {
		be.SendEvent(ctx, repo, by, e) //nolint:errcheck
	}
}

func handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return
	}

	var req combinev1.CreateRepoWebhookRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Url == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "url is required"})
		return
	}
	if len(req.Events) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "events is required"})
		return
	}

	eventInts := make([]int, 0, len(req.Events))
	for _, name := range req.Events {
		ev, err := domain.ParseWebhookEvent(name)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid event: " + name})
			return
		}
		eventInts = append(eventInts, int(ev))
	}

	ct := contentTypeFromString(req.ContentType)
	format := domain.WebhookFormatLegacy
	if req.Format != nil {
		format = *req.Format
	}
	if err := domain.ValidateWebhookFormat(format, domain.WebhookContentType(ct)); err != nil { //nolint:gosec
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	if !checkWebhookURL(w, r, req.Url) {
		return
	}

	active := true
	if req.Active != nil {
		active = *req.Active
	}

	whID, err := store.CreateWebhook(ctx, repo.ID, req.Url, ct, format, active)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create webhook"})
		return
	}

	if err := store.CreateWebhookEvents(ctx, whID, eventInts); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create webhook events"})
		return
	}

	wh, err := store.GetWebhookByID(ctx, repo.ID, whID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to retrieve webhook"})
		return
	}

	events, err := store.ListWebhookEventsByWebhookID(ctx, whID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to retrieve webhook events"})
		return
	}

	writePlain(w, r, http.StatusCreated, webhookToProto(wh, events))
}

func handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	webhooks, err := store.ListWebhooksByRepoID(ctx, repo.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list webhooks"})
		return
	}

	resp := make([]*combinev1.RepoWebhook, 0, len(webhooks))
	for _, wh := range webhooks {
		events, err := store.ListWebhookEventsByWebhookID(ctx, wh.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list webhook events"})
			return
		}
		resp = append(resp, webhookToProto(wh, events))
	}
	writePlainList(w, r, http.StatusOK, resp)
}

func handleGetWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return
	}
	whID, _ := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	wh, err := store.GetWebhookByID(ctx, repo.ID, whID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
		return
	}

	events, err := store.ListWebhookEventsByWebhookID(ctx, wh.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list webhook events"})
		return
	}

	writePlain(w, r, http.StatusOK, webhookToProto(wh, events))
}

func handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return
	}
	whID, _ := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)

	var req combinev1.UpdateRepoWebhookRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	newEvents, ok := stringList(req.Events)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	existing, err := store.GetWebhookByID(ctx, repo.ID, whID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
		return
	}

	url := existing.URL
	if req.Url != nil {
		url = *req.Url
	}
	ct := existing.ContentType
	if req.ContentType != nil {
		ct = contentTypeFromString(*req.ContentType)
	}
	format := existing.Format
	if req.Format != nil {
		format = *req.Format
	}
	if err := domain.ValidateWebhookFormat(format, domain.WebhookContentType(ct)); err != nil { //nolint:gosec
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	active := existing.Active
	if req.Active != nil {
		active = *req.Active
	}

	// Without a new URL, a webhook whose URL is refused by now can still be
	// changed, for example deactivated.
	if req.Url != nil && !checkWebhookURL(w, r, url) {
		return
	}

	if err := store.UpdateWebhookByID(ctx, repo.ID, whID, url, ct, format, active); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update webhook"})
		return
	}

	if newEvents != nil {
		eventInts := make([]int, 0, len(newEvents))
		for _, name := range newEvents {
			ev, err := domain.ParseWebhookEvent(name)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid event: " + name})
				return
			}
			eventInts = append(eventInts, int(ev))
		}

		existingEvents, err := store.ListWebhookEventsByWebhookID(ctx, whID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list webhook events"})
			return
		}
		if len(existingEvents) > 0 {
			ids := make([]int64, len(existingEvents))
			for i, e := range existingEvents {
				ids[i] = e.ID
			}
			if err := store.DeleteWebhookEventsByID(ctx, ids); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete webhook events"})
				return
			}
		}
		if err := store.CreateWebhookEvents(ctx, whID, eventInts); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create webhook events"})
			return
		}
	}

	wh, err := store.GetWebhookByID(ctx, repo.ID, whID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to retrieve webhook"})
		return
	}
	events, err := store.ListWebhookEventsByWebhookID(ctx, whID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list webhook events"})
		return
	}

	writePlain(w, r, http.StatusOK, webhookToProto(wh, events))
}

func handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "webhook:admin", repoName, "") {
		return
	}
	whID, _ := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	if err := store.DeleteWebhookForRepoByID(ctx, repo.ID, whID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete webhook"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
