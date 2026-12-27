package provisioning

import (
	"context"
	"errors"
	"slices"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// CreateWebhook adds a webhook to a repository. answer turns it into what the API
// shows.
func (s *Service) CreateWebhook(ctx context.Context, caller auth.Identity, req *combinev1.ProvisionRepoWebhookRequest, answer func(*domain.Webhook, []*domain.WebhookEvent) *combinev1.RepoWebhook) (*combinev1.ProvisionRepoWebhookResponse, *delegation.Error) {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	id, refused := parseID("repo_id", req.GetRepoId())
	if refused != nil {
		return nil, refused
	}
	if s == nil {
		return nil, unavailable("This server can't do this.")
	}
	at, refused := s.placeOf(ctx, id)
	if refused != nil {
		return nil, refused
	}
	run := (&call{caller: caller, claim: claim}).runID()
	// A repository that is gone gives no rights, but its calls can be repeated.
	operation := delegation.CreateWebhook(at.use == nil || at.use.Origin.Run == run)
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, delegation.Request{Operation: operation, Claim: claim, ProjectID: at.projectID, Target: at.name}); refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, claim, operation, req)
	if refused != nil {
		return nil, refused
	}
	for range maxTries {
		op, refused := s.find(ctx, c)
		if refused != nil {
			return nil, refused
		}
		if op == nil || !op.Done {
			hook, events, refused := readWebhook(ctx, id, req.GetWebhook())
			if refused != nil {
				return nil, refused
			}
			if op, refused = s.createWebhook(ctx, c, at, run, hook, events, answer); refused != nil {
				return nil, refused
			}
		}
		if op != nil {
			var resp combinev1.ProvisionRepoWebhookResponse
			return &resp, replay(ctx, op, &resp)
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

// readWebhook checks the settings like the route of the web UI.
func readWebhook(ctx context.Context, repoID int64, req *combinev1.CreateRepoWebhookRequest) (*domain.Webhook, []int, *delegation.Error) {
	if req.GetUrl() == "" || len(req.GetEvents()) == 0 {
		return nil, nil, invalid("webhook.url and webhook.events are required.")
	}
	var events []int
	for _, name := range req.GetEvents() {
		ev, err := webhook.ParseEvent(name)
		if err != nil {
			return nil, nil, invalid("webhook.events has an unknown event.")
		}
		events = append(events, int(ev))
	}
	slices.Sort(events)
	contentType := webhook.ContentTypeJSON
	if req.GetContentType() == "form" {
		contentType = webhook.ContentTypeForm
	}
	h := &domain.Webhook{RepoID: repoID, URL: req.GetUrl(), ContentType: int(contentType), Format: domain.WebhookFormatLegacy, Active: true}
	if req.Format != nil {
		h.Format = req.GetFormat()
	}
	if req.Active != nil {
		h.Active = req.GetActive()
	}
	if err := webhook.ValidateFormat(h.Format, contentType); err != nil {
		return nil, nil, invalid("webhook.format can't be used like this.")
	}
	if err := webhook.ValidateWebhookURL(ctx, h.URL); err != nil {
		return nil, nil, invalid("Combine can't send webhooks to this URL.")
	}
	return h, slices.Compact(events), nil
}

// createWebhook reserves the key and creates the webhook in one transaction. It
// returns nil if the call has to start again.
func (s *Service) createWebhook(ctx context.Context, c *call, at place, run string, hook *domain.Webhook, events []int, answer func(*domain.Webhook, []*domain.WebhookEvent) *combinev1.RepoWebhook) (*domain.ProvisioningOperation, *delegation.Error) {
	op := c.operation("", at.name, at.projectID)
	return s.once(ctx, c, op, func(tx domain.Store) (int, string, int64, proto.Message, error) {
		fail := func(err error) (int, string, int64, proto.Message, error) { return 0, "", 0, nil, err }
		use, err := tx.LockRepoUse(ctx, hook.RepoID)
		if errors.Is(err, domain.ErrRepoNotFound) {
			return fail(changed("The repository is gone."))
		}
		if err != nil {
			return fail(err)
		}
		if use.Origin.Run != run {
			if err := tx.MarkRepoUsed(ctx, use.RepoID); err != nil {
				return fail(err)
			}
		}
		id, err := tx.CreateRunWebhook(ctx, hook)
		if errors.Is(err, domain.ErrAlreadyExists) {
			refused := nameTaken()
			refused.Message = "The repository already has a webhook with this URL."
			return fail(refused)
		}
		if err != nil {
			return fail(err)
		}
		if err := tx.CreateWebhookEvents(ctx, id, events); err != nil {
			return fail(err)
		}
		created, err := tx.GetWebhookByID(ctx, use.RepoID, id)
		if err != nil {
			return fail(err)
		}
		stored, err := tx.ListWebhookEventsByWebhookID(ctx, id)
		if err != nil {
			return fail(err)
		}
		now, err := tx.LockWebhookUse(ctx, id)
		if err != nil {
			return fail(err)
		}
		return statusCreated, strconv.FormatInt(id, 10), now.Revision,
			&combinev1.ProvisionRepoWebhookResponse{Webhook: answer(created, stored), Revision: now.Revision}, nil
	})
}

// once runs work, whose effects are all in the database, together with storing the
// key and the result. It returns nil if the call has to start again.
func (s *Service) once(ctx context.Context, c *call, op *domain.ProvisioningOperation, work func(domain.Store) (status int, resourceID string, revision int64, result proto.Message, err error)) (*domain.ProvisioningOperation, *delegation.Error) {
	var done *domain.ProvisioningOperation
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		// This waits for an equal call that runs now.
		created, err := tx.ReserveProvisioning(ctx, op)
		if err != nil {
			return err
		}
		if !created {
			return errAgain
		}
		status, id, revision, result, err := work(tx)
		if err != nil {
			return err
		}
		done = op
		return finish(ctx, tx, op, status, id, revision, result)
	})
	switch {
	case err == nil:
		return done, nil
	case errors.Is(err, errAgain):
		return nil, nil
	case asRefusal(err) != nil:
		return nil, asRefusal(err)
	}
	saved, refused := s.settle(ctx, c, op, func(domain.Store) error { return nil })
	if refused != nil || saved != nil {
		return saved, refused
	}
	return nil, failed(ctx, "change a webhook", err)
}

// DeleteWebhook removes a webhook that the same run created, if nobody changed it.
func (s *Service) DeleteWebhook(ctx context.Context, caller auth.Identity, req *combinev1.ConditionalDeleteRepoWebhookRequest) (*combinev1.ConditionalDeleteRepoWebhookResponse, *delegation.Error) {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	id := req.GetWebhookId()
	if id <= 0 {
		return nil, invalid("webhook_id is not a valid ID.")
	}
	if s == nil {
		return nil, unavailable("This server can't do this.")
	}
	var at place
	hook, err := s.cfg.Store.LockWebhookUse(ctx, id)
	switch {
	case err == nil:
		at, refused = s.placeOf(ctx, hook.RepoID)
	case errors.Is(err, domain.ErrNotFound):
		at, refused = s.placeFrom(ctx, delegation.CreateWebhook(false), id)
	default:
		refused = failed(ctx, "look up a webhook", err)
	}
	if refused != nil {
		return nil, refused
	}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, delegation.Request{Operation: delegation.DeleteWebhook, Claim: claim, ProjectID: at.projectID, Target: at.name}); refused != nil {
		return nil, refused
	}
	c, refused := newCall(caller, claim, delegation.DeleteWebhook, req)
	if refused != nil {
		return nil, refused
	}
	for range maxTries {
		op, refused := s.find(ctx, c)
		if refused != nil {
			return nil, refused
		}
		if op == nil {
			if refused := checkExpected(req.GetExpectedIdempotencyKey(), req.GetExpectedRevision()); refused != nil {
				return nil, refused
			}
			if op, refused = s.deleteWebhook(ctx, c, at, req); refused != nil {
				return nil, refused
			}
		}
		if op != nil {
			var resp combinev1.ConditionalDeleteRepoWebhookResponse
			return &resp, replay(ctx, op, &resp)
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

func (s *Service) deleteWebhook(ctx context.Context, c *call, at place, req *combinev1.ConditionalDeleteRepoWebhookRequest) (*domain.ProvisioningOperation, *delegation.Error) {
	resource := strconv.FormatInt(req.GetWebhookId(), 10)
	return s.once(ctx, c, c.operation(resource, at.name, at.projectID), func(tx domain.Store) (int, string, int64, proto.Message, error) {
		fail := func(err error) (int, string, int64, proto.Message, error) { return 0, "", 0, nil, err }
		if err := createdBy(ctx, tx, c, delegation.CreateWebhook(false), req.GetExpectedIdempotencyKey(), resource); err != nil {
			return fail(err)
		}
		resp := &combinev1.ConditionalDeleteRepoWebhookResponse{WebhookId: req.GetWebhookId()}
		use, err := tx.LockWebhookUse(ctx, req.GetWebhookId())
		switch {
		case errors.Is(err, domain.ErrNotFound):
			resp.AlreadyRemoved = true
		case err != nil:
			return fail(err)
		case use.Revision != req.GetExpectedRevision():
			return fail(changed("The webhook was changed since it was created."))
		default:
			if err := tx.DeleteRunWebhook(ctx, use.ID); err != nil {
				return fail(err)
			}
		}
		return statusOK, resource, req.GetExpectedRevision(), resp, nil
	})
}
