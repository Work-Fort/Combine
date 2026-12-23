package web

import (
	"context"
	"io"
	"net/http"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// maxPromotedListBody fits thousands of project IDs and a page token with a very
// long title.
const maxPromotedListBody = 4 << 20

// bundleViewer is the user that a list of promoted apps is for. If a service
// reads for them, it only gets the apps for which it has bundle:read.
type bundleViewer struct {
	appaccess.Viewer
	service context.Context
}

func (v bundleViewer) MaySee(c domain.WebBundleChannel, visibility string) bool {
	return v.Viewer.MaySee(c.ProjectID, visibility) &&
		(v.service == nil || mayBundle(v.service, policy.CapBundleRead, c.ProjectID, c.AppID))
}

func (v bundleViewer) Names(projectID string) bundles.ProjectNames {
	o := v.Owner(projectID)
	return bundles.ProjectNames{Project: o.ProjectName, TeamID: o.TeamID, Team: o.TeamDisplayName}
}

// handleListPromotedBundles lists what is live for people who signed in, and for
// services with bundle:act-for-user that name such a person in the user header.
func handleListPromotedBundles(w http.ResponseWriter, r *http.Request) {
	invalid := func(message string) {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: message})
	}
	subject := r.Header.Values(userSubjectHeader)
	if len(subject) > 1 {
		invalid(userSubjectHeader + " must name the user once")
		return
	}
	onBehalfOf := strings.Join(subject, "")
	caller, _ := auth.IdentityFromContext(r.Context())
	access := appaccess.FromContext(r.Context())
	user, err := access.User(r.Context(), caller, onBehalfOf)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPromotedListBody))
	var req combinev1.ListPromotedWebBundlesRequest
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		invalid("the body must be a ListPromotedWebBundlesRequest")
		return
	}
	list, err := bundles.CheckPromotedList(&req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	viewer := bundleViewer{Viewer: access.Viewer(r.Context(), user)}
	if onBehalfOf != "" {
		viewer.service = r.Context()
	}
	resp, err := backend.FromContext(r.Context()).Bundles().Promoted(r.Context(), list, viewer)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, resp)
}
