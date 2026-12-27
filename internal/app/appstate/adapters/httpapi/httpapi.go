// Package httpapi serves the API of the app state module. It decides who is calling;
// the module decides what they may do.
package httpapi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// maxBody is ample for the small messages of the user API.
const maxBody = 64 << 10

// PathPrefix is where the API is served.
const PathPrefix = "/combine/v1/app-state/"

// Options says who is calling.
type Options struct {
	// User returns the immutable user ID of the person who signed in, or
	// false if the credentials do not prove that a person is calling.
	User func(*http.Request) (string, bool)
	// Gateway reports whether the app gateway is calling, which may load and
	// write the slot of a user it names. If nil, nobody may.
	Gateway func(*http.Request) bool
	// TrustedOrigins are web origins, besides the API's own, whose pages may
	// change app state.
	TrustedOrigins []string
	Logger         *log.Logger
}

type api struct {
	m       *appstate.Module
	user    func(*http.Request) (string, bool)
	gateway func(*http.Request) bool
	csrf    *http.CrossOriginProtection
	logger  *log.Logger
}

// New returns a handler that serves everything under PathPrefix. Requests must have
// been authenticated, so that Options.User can tell who is calling.
func New(m *appstate.Module, opts Options) (http.Handler, error) {
	if m == nil || opts.User == nil || opts.Logger == nil {
		return nil, errors.New("appstate: a module, User and Logger are required")
	}
	a := &api{m: m, user: opts.User, gateway: opts.Gateway, csrf: http.NewCrossOriginProtection(), logger: opts.Logger}
	for _, origin := range opts.TrustedOrigins {
		if err := a.csrf.AddTrustedOrigin(origin); err != nil {
			opts.Logger.Warn("not trusting a web origin to change app state", "origin", origin, "err", err)
		}
	}
	return a.handler(), nil
}

func (a *api) handler() http.Handler {
	mux := http.NewServeMux()
	const slots = PathPrefix + "user/slots"
	mux.HandleFunc("GET "+slots, a.asUser(a.handleListSlots))
	mux.HandleFunc("POST "+slots, a.asUser(a.handleCreateSlot))
	mux.HandleFunc("PATCH "+slots+"/{slot}", a.asUser(a.handleRenameSlot))
	mux.HandleFunc("DELETE "+slots+"/{slot}", a.asUser(a.handleDeleteSlot))
	mux.HandleFunc("GET "+slots+"/{slot}/snapshots", a.asUser(a.handleListSnapshots))
	mux.HandleFunc("DELETE "+PathPrefix+"user/conflicts/{snapshot}", a.asUser(a.handleDiscardConflict))
	mux.HandleFunc("POST "+PathPrefix+"user/delete-all", a.asUser(a.handleDeleteAll))
	const snapshots, invitations = PathPrefix + "user/snapshots", PathPrefix + "user/invitations"
	mux.HandleFunc("POST "+snapshots+"/{snapshot}/fork", a.asUser(a.handleFork))
	mux.HandleFunc("POST "+snapshots+"/{snapshot}/share", a.asUser(a.handleShare))
	mux.HandleFunc("GET "+invitations, a.asUser(a.handleListInvitations))
	mux.HandleFunc("POST "+invitations+"/{invitation}/withdraw", a.asUser(a.handleWithdraw))
	mux.HandleFunc("POST "+invitations+"/{invitation}/accept", a.asUser(a.handleAccept))
	mux.HandleFunc("POST "+invitations+"/{invitation}/decline", a.asUser(a.handleDecline))
	a.runtimeRoutes(mux)
	mux.HandleFunc(PathPrefix, func(w http.ResponseWriter, r *http.Request) {
		a.write(w, r, nil, appstate.ErrNotFound)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := a.m.Prepare(r.Context()); err != nil {
			a.write(w, r, nil, err)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// asUser runs handle for the person who signed in. Nothing in a request can
// name another user. A page of another origin, such as a hosted app, cannot change
// anything, even on the same site.
func (a *api) asUser(handle func(r *http.Request, userID string) (proto.Message, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := a.csrf.Check(r); err != nil {
			a.write(w, r, nil, &appstate.Error{Code: appstate.CodeForbidden, Message: "requests from other web origins are not allowed"})
			return
		}
		userID, ok := a.user(r)
		if !ok || userID == "" {
			a.write(w, r, nil, &appstate.Error{Code: appstate.CodeForbidden, Message: "only a signed-in user can use this"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		resp, err := handle(r, userID)
		a.write(w, r, resp, err)
	}
}

func (a *api) handleListSlots(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalidRequest("the query is not valid")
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
	return a.m.ListSlots(r.Context(), userID, req)
}

func (a *api) handleListSnapshots(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalidRequest("the query is not valid")
	}
	req := &combinev1.ListAppStateSnapshotsRequest{SlotId: r.PathValue("slot"), PageToken: q.Get("page_token")}
	if req.ConflictsOnly, err = conflictsOnly(q); err != nil {
		return nil, err
	}
	if req.PageSize, err = pageSize(q); err != nil {
		return nil, err
	}
	return a.m.ListSnapshots(r.Context(), userID, req)
}

func (a *api) handleDiscardConflict(r *http.Request, userID string) (proto.Message, error) {
	if err := a.m.DiscardConflict(r.Context(), userID, r.PathValue("snapshot")); err != nil {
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
		return false, invalidRequest("conflicts_only must be true or false")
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
		return 0, invalidRequest("page_size must be a number")
	}
	return int32(n), nil
}

func (a *api) handleCreateSlot(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.CreateAppStateSlotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := a.m.CreateSlot(r.Context(), userID, &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.CreateAppStateSlotResponse{Slot: s}, nil
}

func (a *api) handleRenameSlot(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.RenameAppStateSlotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := a.m.RenameSlot(r.Context(), userID, r.PathValue("slot"), req.GetLabel())
	if err != nil {
		return nil, err
	}
	return &combinev1.RenameAppStateSlotResponse{Slot: s}, nil
}

func (a *api) handleDeleteSlot(r *http.Request, userID string) (proto.Message, error) {
	if err := a.m.DeleteSlot(r.Context(), userID, r.PathValue("slot")); err != nil {
		return nil, err
	}
	return &combinev1.DeleteAppStateSlotResponse{}, nil
}

func (a *api) handleDeleteAll(r *http.Request, userID string) (proto.Message, error) {
	if err := readBody(r, &combinev1.DeleteAllAppStateRequest{}); err != nil {
		return nil, err
	}
	if err := a.m.DeleteAll(r.Context(), userID); err != nil {
		return nil, err
	}
	return &combinev1.DeleteAllAppStateResponse{}, nil
}

func (a *api) handleFork(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.ForkAppStateSnapshotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := a.m.Fork(r.Context(), userID, r.PathValue("snapshot"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.ForkAppStateSnapshotResponse{Slot: s}, nil
}

func (a *api) handleShare(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.ShareAppStateSnapshotRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	invitations, err := a.m.Share(r.Context(), userID, r.PathValue("snapshot"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.ShareAppStateSnapshotResponse{Invitations: invitations}, nil
}

func (a *api) handleListInvitations(r *http.Request, userID string) (proto.Message, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalidRequest("the query is not valid")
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
	return a.m.ListInvitations(r.Context(), userID, req)
}

func (a *api) handleWithdraw(r *http.Request, userID string) (proto.Message, error) {
	inv, err := a.m.Withdraw(r.Context(), userID, r.PathValue("invitation"))
	if err != nil {
		return nil, err
	}
	return &combinev1.WithdrawAppStateInvitationResponse{Invitation: inv}, nil
}

func (a *api) handleDecline(r *http.Request, userID string) (proto.Message, error) {
	inv, err := a.m.Decline(r.Context(), userID, r.PathValue("invitation"))
	if err != nil {
		return nil, err
	}
	return &combinev1.DeclineAppStateInvitationResponse{Invitation: inv}, nil
}

func (a *api) handleAccept(r *http.Request, userID string) (proto.Message, error) {
	var req combinev1.AcceptAppStateInvitationRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := a.m.Accept(r.Context(), userID, r.PathValue("invitation"), &req)
	if err != nil {
		return nil, err
	}
	return &combinev1.AcceptAppStateInvitationResponse{Slot: s}, nil
}

// badBody is a refusal of a request as such, with a status that its code doesn't
// have.
type badBody struct {
	status  int
	message string
}

func (e *badBody) Error() string { return appstate.CodeInvalidRequest + ": " + e.message }

func invalidRequest(format string, args ...any) error {
	return &appstate.Error{Code: appstate.CodeInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// readBody requires the JSON media type, which a plain HTML form cannot send.
func readBody(r *http.Request, into proto.Message) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return &badBody{http.StatusUnsupportedMediaType, "the Content-Type must be application/json"}
	}
	body, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &badBody{http.StatusRequestEntityTooLarge, "the body is too large"}
	}
	if err == nil {
		err = wire.Unmarshal(body, into)
	}
	if err != nil {
		return invalidRequest("the body must be a %s", into.ProtoReflect().Descriptor().Name())
	}
	return nil
}

// write sends resp, or the AppStateError for err.
func (a *api) write(w http.ResponseWriter, r *http.Request, resp proto.Message, err error) {
	status := http.StatusOK
	if err != nil {
		var refused *appstate.Error
		var bad *badBody
		switch {
		case errors.As(err, &bad):
			status = bad.status
			refused = &appstate.Error{Code: appstate.CodeInvalidRequest, Message: bad.message}
		case errors.As(err, &refused):
			status = statusOf(refused.Code)
		default:
			a.logger.Error("app state request failed", "method", r.Method, "err", err)
			status = http.StatusInternalServerError
			refused = &appstate.Error{Code: appstate.CodeInternal, Message: "internal error"}
		}
		if refused.RetryAfterSeconds > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(refused.RetryAfterSeconds)))
		}
		resp = &combinev1.AppStateError{
			Code: refused.Code, Message: refused.Message,
			Conflict: refused.Conflict, RetryAfterSeconds: refused.RetryAfterSeconds,
		}
	}
	body, err := wire.Marshal(resp)
	if err != nil {
		a.logger.Error("failed to encode an app state response", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// statusOf returns the HTTP status for the code of a refusal.
func statusOf(code string) int {
	switch code {
	case appstate.CodeInvalidRequest:
		return http.StatusBadRequest
	case appstate.CodeForbidden:
		return http.StatusForbidden
	case appstate.CodeNotFound:
		return http.StatusNotFound
	case appstate.CodeStaleRevision, appstate.CodeMissingFiles, appstate.CodeKeyReused, appstate.CodeInvitationClosed:
		return http.StatusConflict
	case appstate.CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case appstate.CodeInvalidState, appstate.CodeHashMismatch, appstate.CodeWrongApp:
		return http.StatusUnprocessableEntity
	case appstate.CodeTooManyRequests:
		return http.StatusTooManyRequests
	case appstate.CodeStorageUnavailable:
		return http.StatusServiceUnavailable
	case appstate.CodeOverQuota:
		return http.StatusInsufficientStorage
	}
	return http.StatusInternalServerError
}
