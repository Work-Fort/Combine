package web

import (
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/workflow"
)

// RegisterWorkflowActionRoutes registers the routes with which a service publishes
// branches, opens pull requests and merges for a work item
// (combine/v1/workflow_action.proto).
func RegisterWorkflowActionRoutes(r *mux.Router) {
	r.HandleFunc("/workflow-actions/publish-branch", handleWorkflowPublish).Methods("POST")
	r.HandleFunc("/workflow-actions/upstream-pull-requests", handleWorkflowOpenPR).Methods("POST")
	r.HandleFunc("/workflow-actions/upstream-pull-requests/update", handleWorkflowUpdatePR).Methods("POST")
	r.HandleFunc("/workflow-actions/merge", handleWorkflowMerge).Methods("POST")
	r.HandleFunc("/workflow-actions/revoke-publication", handleRevokePublication).Methods("POST")
	r.HandleFunc("/workflow-actions/operations/{operation_id}/status", handleWorkflowStatus).Methods("POST")
}

func handleWorkflowPublish(w http.ResponseWriter, r *http.Request) {
	var req combinev1.PublishForkBranchRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).Publish(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleWorkflowOpenPR(w http.ResponseWriter, r *http.Request) {
	var req combinev1.CreateUpstreamPullRequestRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).OpenPullRequest(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleWorkflowUpdatePR(w http.ResponseWriter, r *http.Request) {
	var req combinev1.UpdateUpstreamPullRequestRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).UpdatePullRequest(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleWorkflowMerge(w http.ResponseWriter, r *http.Request) {
	var req combinev1.WorkflowMergeRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).Merge(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleRevokePublication(w http.ResponseWriter, r *http.Request) {
	var req combinev1.RevokeForgePublicationRequest
	if !readGrantBody(w, r, &req) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).Revoke(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleWorkflowStatus(w http.ResponseWriter, r *http.Request) {
	var req combinev1.GetForgeOperationRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "operation_id", req.GetOperationId()) {
		return
	}
	resp, refused := workflow.FromContext(r.Context()).Status(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}
