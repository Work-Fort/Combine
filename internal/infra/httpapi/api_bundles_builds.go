package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

// mayListBuilds reports whether the caller may list the builds of an app: a
// holder of bundle:promote or bundle:read, a signed-in member of the team that
// owns the project, and a service with bundle:read that reads for such a member
// (onBehalfOf, from the user header; it then also needs bundle:act-for-user).
// Opening an app to more people does not show them its builds. hidden is set for
// those who may not see the project: they get the same 404 as for an unknown one.
func mayListBuilds(ctx context.Context, projectID, appID, onBehalfOf string) (ok, hidden bool) {
	reads := mayBundle(ctx, policy.CapBundleRead, projectID, appID)
	if reads && onBehalfOf == "" || mayBundle(ctx, policy.CapBundlePromote, projectID, appID) {
		return true, false
	}
	caller, signedIn := domain.CallerFromContext(ctx)
	if !signedIn {
		return false, true
	}
	access := appaccess.FromContext(ctx)
	if reads || onBehalfOf == "" {
		if user, err := access.User(ctx, caller, onBehalfOf); err == nil {
			ok = access.Projects(ctx, user).Has(projectID)
			return ok, !ok
		}
	}
	return false, !reads && !access.OwnsProject(ctx, caller.Principal, projectID)
}

func buildListRequest(r *http.Request) (*combinev1.ListWebBundleBuildsRequest, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: "the query is not valid"}
	}
	vars := mux.Vars(r)
	req := &combinev1.ListWebBundleBuildsRequest{
		ProjectId: vars["project"], AppId: vars["app"], PageToken: q.Get("page_token"),
	}
	req.GameId = q.Get("game_id") // Deprecated; goes when Proto drops the field.
	if v := q.Get("page_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil {
			return nil, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: "page_size must be a number"}
		}
		req.PageSize = int32(n)
	}
	return req, nil
}

func handleListBundleBuilds(w http.ResponseWriter, r *http.Request) {
	req, err := buildListRequest(r)
	var list bundles.BuildList
	if err == nil {
		list, err = bundles.CheckBuildList(req)
	}
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	subject := r.Header.Values(userSubjectHeader)
	if len(subject) > 1 {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: userSubjectHeader + " must name the user once"})
		return
	}
	if ok, hidden := mayListBuilds(r.Context(), list.ProjectID, list.AppID, strings.Join(subject, "")); hidden {
		writeBundleError(w, r, bundles.ErrNotFound)
		return
	} else if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	resp, err := backend.FromContext(r.Context()).Bundles().Builds(r.Context(), list)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, resp)
}
