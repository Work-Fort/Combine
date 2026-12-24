package web

import (
	"io"
	"net/http"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

const maxVisibilityBody = 16 << 10

// visibilityToProto leaves out who changed the setting unless the reader is a
// member of the owning team.
func visibilityToProto(v *domain.WebBundleVisibility, member, canChange bool) *combinev1.WebBundleVisibility {
	out := &combinev1.WebBundleVisibility{
		ProjectId: v.ProjectID, AppId: v.AppID, GameId: v.AppID, Channel: v.Channel,
		Visibility: domain.VisibilityTeam, CanChange: canChange,
		Kind: bundles.KindToProto(v.Kind),
	}
	if v.Visibility == domain.VisibilitySignedIn {
		out.Visibility = domain.VisibilitySignedIn
	}
	if member && v.Revision > 0 {
		out.UpdatedBy = &commonv1.ActorRef{Kind: domain.PrincipalUser, Subject: v.ChangedBy, Username: v.ChangedByName}
		out.UpdatedAt = timestamppb.New(v.ChangedAt)
	}
	return out
}

func handleGetBundleVisibility(w http.ResponseWriter, r *http.Request) {
	channel, member, ok := authorizeChannelRead(w, r)
	if !ok {
		return
	}
	v, err := backend.FromContext(r.Context()).Bundles().Visibility(r.Context(), channel)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	// A service that reads for a member may not change anything for them.
	canChange := member && r.Header.Get(userSubjectHeader) == ""
	w.Header().Set("Cache-Control", "no-store")
	writeProto(w, r, http.StatusOK, &combinev1.GetWebBundleVisibilityResponse{Visibility: visibilityToProto(v, member, canChange)})
}

// handleSetBundleVisibility is only for people who signed in and are in the team
// that owns the project. No capability allows it.
func handleSetBundleVisibility(w http.ResponseWriter, r *http.Request) {
	forbidden := func() { writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"}) }
	if !sameOrigin(r) {
		forbidden()
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVisibilityBody))
	var req combinev1.SetWebBundleVisibilityRequest
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: "the body must be a SetWebBundleVisibilityRequest"})
		return
	}
	channel, err := bundles.CheckVisibility(&req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	kind, err := bundles.CheckKind(body, &req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	caller, _ := auth.IdentityFromContext(r.Context())
	access := appaccess.FromContext(r.Context())
	user, err := access.User(r.Context(), caller, "")
	if err != nil || !access.Projects(r.Context(), user).Has(channel.ProjectID) {
		forbidden()
		return
	}
	v, err := backend.FromContext(r.Context()).Bundles().SetVisibility(r.Context(), channel, req.GetVisibility(), kind, user.Subject, caller.Username)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, &combinev1.SetWebBundleVisibilityResponse{Visibility: visibilityToProto(v, true, true)})
}

// sameOrigin refuses a browser's request from another web origin, such as that
// of a hosted app, which could otherwise open itself to everyone in the name of
// whoever uses it.
func sameOrigin(r *http.Request) bool {
	csrf := http.NewCrossOriginProtection()
	for _, origin := range config.FromContext(r.Context()).HTTP.CORS.AllowedOrigins {
		if err := csrf.AddTrustedOrigin(origin); err != nil {
			log.FromContext(r.Context()).Debug("not trusting a web origin", "origin", origin, "err", err)
		}
	}
	return csrf.Check(r) == nil
}
