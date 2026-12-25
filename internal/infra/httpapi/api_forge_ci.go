package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/github"
)

// registerForgeCIRoutes registers the CI routes of a repository's upstream
// forge. They must come before the catch-all /repos/{repo} routes.
func registerForgeCIRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/ci/checks", handleForgeCIChecks).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/ci/jobs/{job_id:[0-9]+}/log", handleForgeCIJobLog).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/ci/runs/{run_id:[0-9]+}/rerun-failed", handleForgeCIRerun).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/ci/runs/{run_id:[0-9]+}/cancel", handleForgeCICancel).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/ci/workflows/{workflow:[^/]+}/dispatch", handleForgeCIDispatch).Methods("POST")
}

// forgeFailure logs an error that CI and pull request requests map to no
// status of their own, and returns the message for the client: that the forge
// itself failed if it answered 5xx, else the generic one. The cause may hold
// the forge's response, so it is only logged.
func forgeFailure(r *http.Request, generic string, err error) string {
	log.FromContext(r.Context()).Error(generic, "err", err)
	var unavailable *domain.ForgeUnavailableError
	if errors.As(err, &unavailable) {
		return unavailable.Error()
	}
	return generic
}

// writeForgeCIError maps CI errors to statuses. Missing token permissions
// are 424 Failed Dependency and name the permission; a repository without a
// GitHub upstream is 400.
func writeForgeCIError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *github.RateLimitError
	var rerunLimit *backend.ForgeRerunLimitError
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, backend.ErrForgeCIForbidden):
		status = http.StatusForbidden
	case errors.Is(err, domain.ErrRepoNotFound):
		status = http.StatusNotFound
	case errors.Is(err, backend.ErrUpstreamValidation), errors.Is(err, backend.ErrInvalidCIRequest):
		status = http.StatusBadRequest
	case errors.As(err, &rerunLimit):
		writePlain(w, r, http.StatusConflict, &combinev1.CiRerunLimitError{
			Error: err.Error(), Reruns: int32(rerunLimit.Count), MaxReruns: int32(rerunLimit.Max),
		})
		return
	case errors.Is(err, domain.ErrForgeDispatchRejected):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, domain.ErrForgeCIRunInProgress), errors.Is(err, domain.ErrForgeCIRunFinished),
		errors.Is(err, domain.ErrForgeCICancelRejected):
		status = http.StatusConflict
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrForgeTokenUnavailable):
		status = http.StatusFailedDependency
	case errors.Is(err, domain.ErrForgeNotFound), errors.Is(err, domain.ErrForgeRepoNotFound):
		status = http.StatusNotFound
	case errors.As(err, &limited):
		status = http.StatusServiceUnavailable
	case errors.Is(err, domain.ErrUnsupported):
		status = http.StatusNotImplemented
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": forgeFailure(r, "forge CI request failed", err)})
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func handleForgeCIChecks(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	q := r.URL.Query()
	pr := 0
	if raw := q.Get("pr"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pr must be a positive pull request number"})
			return
		}
		pr = n
	}
	res, err := backend.FromContext(r.Context()).ForgeChecks(r.Context(), name, q.Get("sha"), pr)
	if err != nil {
		writeForgeCIError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, ciChecksToProto(res))
}

func handleForgeCIJobLog(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	jobID, err := strconv.ParseInt(mux.Vars(r)["job_id"], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid job id"})
		return
	}
	full := false
	if raw := r.URL.Query().Get("full"); raw != "" {
		if full, err = strconv.ParseBool(raw); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "full must be true or false"})
			return
		}
	}
	res, err := backend.FromContext(r.Context()).ForgeJobLog(r.Context(), name, jobID, full)
	if err != nil {
		writeForgeCIError(w, r, err)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeProto(w, r, http.StatusOK, ciJobLogToProto(res))
		return
	}
	body := res.Log
	if res.Truncated {
		w.Header().Set("X-Combine-Log-Truncated", "true")
		if full {
			body = "[log truncated by Combine: showing its last 5 MiB]\n" + body
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func handleForgeCIRerun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:write", name, "") {
		return
	}
	runID, err := strconv.ParseInt(mux.Vars(r)["run_id"], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	var req backend.ForgeRerunRequest
	req.ActorID, req.ActorName = ciActor(ctx)
	req.Authorize = ciAuthorizer(ctx, name)
	res, err := backend.FromContext(ctx).RerunForgeFailedJobs(ctx, name, runID, req)
	if err != nil {
		writeForgeCIError(w, r, err)
		return
	}
	writePlain(w, r, http.StatusAccepted, ciRerunToProto(res))
}

func handleForgeCICancel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:write", name, "") {
		return
	}
	runID, err := strconv.ParseInt(mux.Vars(r)["run_id"], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	var req backend.ForgeCancelRequest
	if raw := r.URL.Query().Get("force"); raw != "" {
		if req.Force, err = strconv.ParseBool(raw); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "force must be true or false"})
			return
		}
	}
	req.ActorID, req.ActorName = ciActor(ctx)
	req.Authorize = ciAuthorizer(ctx, name)
	res, err := backend.FromContext(ctx).CancelForgeRun(ctx, name, runID, req)
	if err != nil {
		writeForgeCIError(w, r, err)
		return
	}
	writePlain(w, r, http.StatusAccepted, ciCancelToProto(res))
}

// ciAuthorizer checks which refs of name the caller may start, re-run and
// cancel CI for.
func ciAuthorizer(ctx context.Context, name string) backend.ForgeCIAuthorizer {
	return func(ref string) bool { return authorizeRef(ctx, name, ref) }
}

// ciActor returns the authenticated caller, for the audit trail.
func ciActor(ctx context.Context) (id, name string) {
	if id, ok := auth.IdentityFromContext(ctx); ok {
		return id.Subject, id.CanonicalName()
	}
	if id := domain.IdentityFromContext(ctx); id != nil {
		return id.ID, id.Username
	}
	return "", ""
}

// maxDispatchBody is above GitHub's own limit of 65,535 characters of inputs.
const maxDispatchBody = 256 << 10

func handleForgeCIDispatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:write", name, "") {
		return
	}
	var body combinev1.DispatchCiWorkflowRequest
	inputs, err := readDispatchBody(http.MaxBytesReader(w, r.Body, maxDispatchBody), &body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body: " + err.Error()})
		return
	}
	req := backend.ForgeDispatchRequest{Workflow: mux.Vars(r)["workflow"], Ref: body.Ref, Inputs: inputs}
	req.ActorID, req.ActorName = ciActor(ctx)
	req.Authorize = ciAuthorizer(ctx, name)
	res, err := backend.FromContext(ctx).DispatchForgeWorkflow(ctx, name, req)
	if err != nil {
		writeForgeCIError(w, r, err)
		return
	}
	writePlain(w, r, http.StatusAccepted, ciDispatchToProto(res))
}

// readDispatchBody decodes the body, which may be missing, into m and returns
// the inputs. A Struct holds numbers as doubles, so they are read as they were
// written: 1.10 stays "1.10".
func readDispatchBody(body io.Reader, m *combinev1.DispatchCiWorkflowRequest) (map[string]string, error) {
	data, err := io.ReadAll(body)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return nil, err
	}
	members, err := unmarshalStrict(data, m)
	if err != nil || len(m.GetInputs().GetFields()) == 0 {
		return nil, err
	}
	var raw map[string]dispatchInput
	if err := json.Unmarshal(members["inputs"], &raw); err != nil {
		return nil, err
	}
	inputs := make(map[string]string, len(raw))
	for k, v := range raw {
		inputs[k] = string(v)
	}
	return inputs, nil
}

// dispatchInput is a workflow input. GitHub takes strings; JSON numbers and
// booleans are accepted as they are written.
type dispatchInput string

func (v *dispatchInput) UnmarshalJSON(data []byte) error {
	switch data[0] {
	case '"':
		return json.Unmarshal(data, (*string)(v))
	case '{', '[', 'n':
		return fmt.Errorf("workflow inputs must be strings, numbers or booleans")
	}
	*v = dispatchInput(data)
	return nil
}
