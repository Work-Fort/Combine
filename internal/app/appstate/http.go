package appstate

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
)

// maxBody is ample for the small messages of the user API.
const maxBody = 64 << 10

// Handler serves everything under PathPrefix. Requests must have been
// authenticated, so that Options.User can tell who is calling.
func (m *Module) Handler() http.Handler {
	mux := http.NewServeMux()
	const slots = PathPrefix + "user/slots"
	mux.HandleFunc("GET "+slots, m.asUser(m.handleListSlots))
	mux.HandleFunc("POST "+slots, m.asUser(m.handleCreateSlot))
	mux.HandleFunc("PATCH "+slots+"/{slot}", m.asUser(m.handleRenameSlot))
	mux.HandleFunc("DELETE "+slots+"/{slot}", m.asUser(m.handleDeleteSlot))
	mux.HandleFunc("GET "+slots+"/{slot}/snapshots", m.asUser(m.handleListSnapshots))
	mux.HandleFunc("DELETE "+PathPrefix+"user/conflicts/{snapshot}", m.asUser(m.handleDiscardConflict))
	mux.HandleFunc("POST "+PathPrefix+"user/delete-all", m.asUser(m.handleDeleteAll))
	const snapshots, invitations = PathPrefix + "user/snapshots", PathPrefix + "user/invitations"
	mux.HandleFunc("POST "+snapshots+"/{snapshot}/fork", m.asUser(m.handleFork))
	mux.HandleFunc("POST "+snapshots+"/{snapshot}/share", m.asUser(m.handleShare))
	mux.HandleFunc("GET "+invitations, m.asUser(m.handleListInvitations))
	mux.HandleFunc("POST "+invitations+"/{invitation}/withdraw", m.asUser(m.handleWithdraw))
	mux.HandleFunc("POST "+invitations+"/{invitation}/accept", m.asUser(m.handleAccept))
	mux.HandleFunc("POST "+invitations+"/{invitation}/decline", m.asUser(m.handleDecline))
	m.runtimeRoutes(mux)
	mux.HandleFunc(PathPrefix, func(w http.ResponseWriter, r *http.Request) {
		m.write(w, r, nil, errNotFound)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := m.prepare(r.Context()); err != nil {
			m.write(w, r, nil, err)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// asUser runs handle for the person who signed in. Nothing in a request can
// name another user. A page of another origin, such as a hosted app, cannot change
// anything, even on the same site.
func (m *Module) asUser(handle func(r *http.Request, userID string) (proto.Message, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := m.csrf.Check(r); err != nil {
			m.write(w, r, nil, &apiError{http.StatusForbidden, codeForbidden, "requests from other web origins are not allowed"})
			return
		}
		userID, ok := m.user(r)
		if !ok || userID == "" {
			m.write(w, r, nil, &apiError{http.StatusForbidden, codeForbidden, "only a signed-in user can use this"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		resp, err := handle(r, userID)
		m.write(w, r, resp, err)
	}
}

func (m *Module) handleListSlots(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalid("the query is not valid")
	}
	req := &combinev1.ListAppStateSlotsRequest{
		ProjectId:    q.Get("project_id"),
		AppId:        q.Get("app_id"),
		BundleDigest: q.Get("bundle_digest"),
		LabelQuery:   q.Get("label_query"),
		PageToken:    q.Get("page_token"),
	}
	if req.ConflictsOnly, err = conflictsOnly(q); err != nil {
		return nil, err
	}
	if req.PageSize, err = pageSize(q); err != nil {
		return nil, err
	}
	return m.listSlots(r.Context(), userID, req)
}

func (m *Module) handleListSnapshots(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalid("the query is not valid")
	}
	req := &combinev1.ListAppStateSnapshotsRequest{SlotId: r.PathValue("slot"), PageToken: q.Get("page_token")}
	if req.ConflictsOnly, err = conflictsOnly(q); err != nil {
		return nil, err
	}
	if req.PageSize, err = pageSize(q); err != nil {
		return nil, err
	}
	return m.listSnapshots(r.Context(), userID, req)
}

func (m *Module) handleDiscardConflict(r *http.Request, userID string) (proto.Message, error) {
	if err := m.discardConflict(r.Context(), userID, r.PathValue("snapshot")); err != nil {
		return nil, err
	}
	return &combinev1.DiscardAppStateConflictResponse{}, nil
}

func conflictsOnly(q url.Values) (bool, error) {
	v := q.Get("conflicts_only")
	if v == "" {
		return false, nil
	}
	only, err := strconv.ParseBool(v)
	if err != nil {
		return false, invalid("conflicts_only must be true or false")
	}
	return only, nil
}

func pageSize(q url.Values) (int32, error) {
	v := q.Get("page_size")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0, invalid("page_size must be a number")
	}
	return int32(n), nil
}

func (m *Module) handleCreateSlot(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.CreateAppStateSlotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.createSlot(r.Context(), userID, &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.CreateAppStateSlotResponse{Slot: s}, nil
}

func (m *Module) handleRenameSlot(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.RenameAppStateSlotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.renameSlot(r.Context(), userID, r.PathValue("slot"), req.GetLabel())
	if err != nil {
		return nil, err
	}
	return &combinev1.RenameAppStateSlotResponse{Slot: s}, nil
}

func (m *Module) handleDeleteSlot(r *http.Request, userID string) (proto.Message, error) {
	if err := m.deleteSlot(r.Context(), userID, r.PathValue("slot")); err != nil {
		return nil, err
	}
	return &combinev1.DeleteAppStateSlotResponse{}, nil
}

func (m *Module) handleDeleteAll(r *http.Request, userID string) (proto.Message, error) {
	if err := readBody(r, &combinev1.DeleteAllAppStateRequest{}); err != nil {
		return nil, err
	}
	if err := m.deleteAll(r.Context(), userID); err != nil {
		return nil, err
	}
	return &combinev1.DeleteAllAppStateResponse{}, nil
}

func (m *Module) handleFork(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.ForkAppStateSnapshotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.fork(r.Context(), userID, r.PathValue("snapshot"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.ForkAppStateSnapshotResponse{Slot: s}, nil
}

func (m *Module) handleShare(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.ShareAppStateSnapshotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	invitations, err := m.share(r.Context(), userID, r.PathValue("snapshot"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.ShareAppStateSnapshotResponse{Invitations: invitations}, nil
}

func (m *Module) handleListInvitations(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalid("the query is not valid")
	}
	req := &combinev1.ListAppStateInvitationsRequest{
		Direction:  q.Get("direction"),
		State:      q.Get("state"),
		SnapshotId: q.Get("snapshot_id"),
		PageToken:  q.Get("page_token"),
	}
	if req.PageSize, err = pageSize(q); err != nil {
		return nil, err
	}
	return m.listInvitations(r.Context(), userID, req)
}

func (m *Module) handleWithdraw(r *http.Request, userID string) (proto.Message, error) {
	inv, err := m.closeInvitation(r.Context(), userID, r.PathValue("invitation"), invitationWithdrawn)
	if err != nil {
		return nil, err
	}
	return &combinev1.WithdrawAppStateInvitationResponse{Invitation: inv}, nil
}

func (m *Module) handleDecline(r *http.Request, userID string) (proto.Message, error) {
	inv, err := m.closeInvitation(r.Context(), userID, r.PathValue("invitation"), invitationDeclined)
	if err != nil {
		return nil, err
	}
	return &combinev1.DeclineAppStateInvitationResponse{Invitation: inv}, nil
}

func (m *Module) handleAccept(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.AcceptAppStateInvitationRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.accept(r.Context(), userID, r.PathValue("invitation"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.AcceptAppStateInvitationResponse{Slot: s}, nil
}

// readBody requires the JSON media type, which a plain HTML form cannot send.
func readBody(r *http.Request, into proto.Message) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return &apiError{http.StatusUnsupportedMediaType, codeInvalidRequest, "the Content-Type must be application/json"}
	}
	body, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &apiError{http.StatusRequestEntityTooLarge, codeInvalidRequest, "the body is too large"}
	}
	if err == nil {
		err = wire.Unmarshal(body, into)
	}
	if err != nil {
		return invalid("the body must be a %s", into.ProtoReflect().Descriptor().Name())
	}
	return nil
}

// write sends resp, or the AppStateError for err.
func (m *Module) write(w http.ResponseWriter, r *http.Request, resp proto.Message, err error) {
	status := http.StatusOK
	if err != nil {
		var refused *apiError
		if !errors.As(err, &refused) {
			m.logger.Error("app state request failed", "method", r.Method, "err", err)
			refused = &apiError{http.StatusInternalServerError, codeInternal, "internal error"}
		}
		status = refused.status
		body := &combinev1.AppStateError{Code: refused.code, Message: refused.message}
		var detailed *detailedError
		if errors.As(err, &detailed) {
			body.Conflict, body.RetryAfterSeconds = detailed.conflict, detailed.retryAfter
		}
		if body.GetRetryAfterSeconds() > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(body.GetRetryAfterSeconds())))
		}
		resp = body
	}
	body, err := wire.Marshal(resp)
	if err != nil {
		m.logger.Error("failed to encode an app state response", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
