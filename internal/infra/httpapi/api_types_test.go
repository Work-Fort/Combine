package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// typedBodies are the routes that decode their body with a Proto type.
var typedBodies = map[string]proto.Message{
	"POST /api/v1/repos/{repo:.+}/issues":                                   &combinev1.CreateIssueRequest{},
	"PATCH /api/v1/repos/{repo:.+}/issues/{number:[0-9]+}":                  &combinev1.UpdateIssueRequest{},
	"POST /api/v1/repos/{repo:.+}/issues/{number:[0-9]+}/comments":          &combinev1.CreateCommentRequest{},
	"POST /api/v1/repos/{repo:.+}/pulls":                                    &combinev1.CreatePullRequestRequest{},
	"PATCH /api/v1/repos/{repo:.+}/pulls/{number:[0-9]+}":                   &combinev1.UpdatePullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/publish":                         &combinev1.PublishBranchRequest{},
	"PATCH /api/v1/repos/{repo:.+}/upstream/prs/{number:[0-9]+}":            &combinev1.PatchUpstreamPullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/review":      &combinev1.ReviewUpstreamPullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/merge":       &combinev1.MergeUpstreamPullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/close":       &combinev1.CloseUpstreamPullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/comments": &combinev1.CommentUpstreamIssueRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/close":    &combinev1.CloseUpstreamIssueRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/reopen":   &combinev1.ReopenUpstreamIssueRequest{},
	"POST /api/v1/bundles/uploads":                                          &combinev1.BeginWebBundleUploadRequest{},
	"POST /api/v1/bundles/promotions":                                       &combinev1.PromoteWebBundleRequest{},
	"POST /api/v1/bundles/visibility":                                       &combinev1.SetWebBundleVisibilityRequest{},
	"POST /api/v1/bundles/promoted":                                         &combinev1.ListPromotedWebBundlesRequest{},
	"PUT /api/v1/policy/shared":                                             &policyv1.ReplacePolicyRequest{},
	"POST /api/v1/policy/shared/validate":                                   &policyv1.ValidatePolicyRequest{},
	"POST /api/v1/policy/shared/rollback":                                   &policyv1.RollbackPolicyRequest{},
	"POST /api/v1/policy/shared/eval":                                       &policyv1.EvalPolicyRequest{},
	"POST /api/v1/policy/setup-grants/rules/enable":                         &commonv1.EnableSetupGrantsRequest{},
	"POST /api/v1/policy/setup-grants/rules/disable":                        &commonv1.DisableSetupGrantsRequest{},
	"POST /api/v1/policy/setup-grants/grants/revoke":                        &commonv1.RevokeSetupGrantRequest{},
	"POST /api/v1/policy/setup-grants/grants/bulk-revoke":                   &commonv1.BulkRevokeSetupGrantsRequest{},
	"POST /api/v1/repos":                                                    &combinev1.CreateRepoRequest{},
	"POST /api/v1/repos/import":                                             &combinev1.ImportRepoRequest{},
	"PATCH /api/v1/repos/{repo:.+}":                                         &combinev1.UpdateRepoRequest{},
	"PUT /api/v1/provisioning/repos/{repo_id}/merge-policy":                 &combinev1.SetRepoMergePolicyRequest{},
	"POST /api/v1/provisioning/repos":                                       &combinev1.ProvisionRepoRequest{},
	"POST /api/v1/provisioning/webhooks":                                    &combinev1.ProvisionRepoWebhookRequest{},
	"POST /api/v1/provisioning/repos/{repo_id}/conditional-delete":          &combinev1.ConditionalDeleteRepoRequest{},
	"POST /api/v1/provisioning/webhooks/{webhook_id}/conditional-delete":    &combinev1.ConditionalDeleteRepoWebhookRequest{},
	"POST /api/v1/workflow-actions/publish-branch":                          &combinev1.PublishForkBranchRequest{},
	"POST /api/v1/workflow-actions/upstream-pull-requests":                  &combinev1.CreateUpstreamPullRequestRequest{},
	"POST /api/v1/workflow-actions/upstream-pull-requests/update":           &combinev1.UpdateUpstreamPullRequestRequest{},
	"POST /api/v1/workflow-actions/merge":                                   &combinev1.WorkflowMergeRequest{},
	"POST /api/v1/workflow-actions/revoke-publication":                      &combinev1.RevokeForgePublicationRequest{},
	"POST /api/v1/workflow-actions/operations/{operation_id}/status":        &combinev1.GetForgeOperationRequest{},
	"POST /api/v1/forge-grants":                                             &combinev1.CreateForgeGrantRequest{},
	"POST /api/v1/forge-grants/{grant_id}/revoke":                           &combinev1.RevokeForgeGrantRequest{},
	"POST /api/v1/import-sources":                                           &combinev1.CreateImportSourceRequest{},
	"POST /api/v1/provisioning/imports":                                     &combinev1.StartImportRequest{},
	"POST /api/v1/provisioning/imports/{operation_id}/status":               &combinev1.GetImportRequest{},
	"POST /api/v1/provisioning/imports/{operation_id}/cancel":               &combinev1.CancelImportRequest{},
	"POST /api/v1/provisioning/imports/{operation_id}/resume":               &combinev1.ResumeImportRequest{},
	"POST /api/v1/provisioning/preview":                                     &combinev1.PreviewRepoProvisioningRequest{},
	"PATCH /api/v1/repos/{repo:.+}/upstream":                                &combinev1.UpdateRepoUpstreamRequest{},
	"POST /api/v1/repos/{repo:.+}/upstream/unpublish":                       &combinev1.UnpublishBranchRequest{},
	"POST /api/v1/repos/{repo:.+}/sync":                                     &combinev1.SyncUpstreamRequest{},
	"POST /api/v1/repos/{repo:.+}/pulls/{number:[0-9]+}/merge":              &combinev1.MergePullRequestRequest{},
	"POST /api/v1/repos/{repo:.+}/pulls/{number:[0-9]+}/reviews":            &combinev1.SubmitPullRequestReviewRequest{},
	"PUT /api/v1/repos/{repo:.+}/pulls/{number:[0-9]+}/review-state":        &combinev1.PullRequestReviewState{},
	"POST /api/v1/repos/{repo:.+}/webhooks":                                 &combinev1.CreateRepoWebhookRequest{},
	"POST /api/v1/repos/{repo:.+}/build-receipts/verify":                    &combinev1.VerifyBuildReceiptRequest{},
	"PATCH /api/v1/repos/{repo:.+}/webhooks/{id:[0-9]+}":                    &combinev1.UpdateRepoWebhookRequest{},
	"PUT /api/v1/repos/{repo:.+}/forge/desired":                             &combinev1.SetForgeDesiredRequest{},
	"POST /api/v1/repos/{repo:.+}/ci/workflows/{workflow:[^/]+}/dispatch":   &combinev1.DispatchCiWorkflowRequest{},
	"PUT /api/v1/policy/rules/{index:[0-9]+}":                               &combinev1.CombinePolicyRule{},
	"POST /api/v1/policy/rules":                                             &combinev1.CombinePolicyRule{},
	"POST /api/v1/policy/groups":                                            &combinev1.CreateCombinePolicyGroupRequest{},
	"POST /api/v1/policy/check":                                             &combinev1.CheckCombinePolicyRequest{},
	"POST /api/v1/policy/rollback":                                          &combinev1.RollbackCombinePolicyRequest{},
	"PUT /api/v1/network":                                                   &combinev1.UpstreamNetworkSettings{},
	"POST /api/v1/api-keys":                                                 &combinev1.CreateCombineApiKeyRequest{},
	"POST /api/v1/user/tokens":                                              &combinev1.CreateUserTokenRequest{},
	"POST /api/v1/repos/{repo:.+}/revision-offers":                          &combinev1.CreateRevisionOfferRequest{},
	"POST /api/v1/revision-offers/{offer_id}/revoke":                        &combinev1.RevokeRevisionOfferRequest{},
	"POST /api/v1/repos/{repo:.+}/revision-imports/{import_id}/promote":     &combinev1.PromoteRevisionImportRequest{},
	"POST /api/v1/user/keys":                                                &combinev1.AddUserSshKeyRequest{},
}

// noJSONBody are the routes that take no body, or a file.
var noJSONBody = []string{
	"POST /api/v1/repos/{repo:.+}/revision-imports", // a part of a form, read strictly
	"PUT /api/v1/bundles/uploads/{upload}/files/{sha256}",
	"POST /api/v1/bundles/uploads/{upload}/complete",
	"POST /api/v1/bundles/cleanup",
	"POST /api/v1/repos/{repo:.+}/ci/runs/{run_id:[0-9]+}/rerun-failed",
	"POST /api/v1/repos/{repo:.+}/ci/runs/{run_id:[0-9]+}/cancel",
	"PUT /api/v1/policy/groups/{group}/members/{principal}",
	"DELETE /api/v1/policy/groups/{group}/members/{principal}",
	"DELETE /api/v1/policy/groups/{group}",
	"DELETE /api/v1/policy/rules/{index:[0-9]+}",
	"DELETE /api/v1/import-sources/{import_ref}",
	"DELETE /api/v1/api-keys/{id}",
	"DELETE /api/v1/user/keys/{id}",
	"DELETE /api/v1/user/tokens/{id}",
	"DELETE /api/v1/repos/{repo:.+}/webhooks/{id:[0-9]+}",
	"POST /api/v1/repos/{repo:.+}/webhooks/{id:[0-9]+}/deliveries/redeliver",
	"POST /api/v1/repos/{repo:.+}/webhooks/{id:[0-9]+}/deliveries/{delivery_id}/redeliver",
	"DELETE /api/v1/repos/{repo:.+}",
}

// untypedBodies are the routes of the web UI and the CLI that still decode a
// hand-written struct. Don't add to it: define the body in Proto instead.
var untypedBodies = []string{
	"PUT /api/v1/policy", // HuJSON, with comments: policy.Parse reads it strictly
	"PUT /api/v1/settings/{key}",
}

// apiRoutes lists the routes under /api/v1/ as "METHOD path", without GET and
// HEAD, which have no body. A route for any method is "ANY path".
func apiRoutes(t *testing.T, router *mux.Router) []string {
	t.Helper()
	var routes []string
	err := router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		path, err := route.GetPathTemplate()
		if err != nil || route.GetHandler() == nil || !strings.HasPrefix(path, "/api/v1") {
			return nil // a subrouter, or not of the API
		}
		methods, err := route.GetMethods()
		if err != nil {
			methods = []string{"ANY"}
		}
		for _, m := range methods {
			if m != http.MethodGet && m != http.MethodHead {
				routes = append(routes, m+" "+path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

func unlistedRoutes(routes []string) []string {
	var missing []string
	for _, route := range routes {
		if typedBodies[route] == nil && !slices.Contains(noJSONBody, route) && !slices.Contains(untypedBodies, route) {
			missing = append(missing, route)
		}
	}
	return missing
}

// Every body that a route under /api/v1/ reads is a Proto type
// (docs/service-calls.md in Proto), except those listed above.
func TestAPIRoutesHaveProtoTypes(t *testing.T) {
	router := newRoutes(context.Background(), NewHTTPAuth(HTTPAuthOptions{}), nil)
	routes := apiRoutes(t, router)
	for _, route := range unlistedRoutes(routes) {
		t.Errorf("%s has no Proto type: define its request body in Proto, decode it with wire, and add it to typedBodies (or to noJSONBody if it has none)", route)
	}

	listed := slices.Concat(noJSONBody, untypedBodies)
	for route := range typedBodies {
		listed = append(listed, route)
	}
	slices.Sort(listed)
	for i, route := range listed {
		if i > 0 && listed[i-1] == route {
			t.Errorf("%s is listed twice", route)
		}
		if !slices.Contains(routes, route) {
			t.Errorf("%s is listed, but no such route is registered", route)
		}
	}

	// The check sees new routes, also those for any method.
	h := func(http.ResponseWriter, *http.Request) {}
	router.HandleFunc("/api/v1/new", h).Methods("GET", "POST")
	router.PathPrefix("/api/v1").Subrouter().HandleFunc("/any", h)
	want := []string{"POST /api/v1/new", "ANY /api/v1/any"}
	if got := unlistedRoutes(apiRoutes(t, router)); !slices.Equal(got, want) {
		t.Errorf("new routes without a type = %v, want %v", got, want)
	}
}
