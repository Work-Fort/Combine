package web

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// This file has the routes of workfort.policy.v1 that save or check a policy.
// The older routes use the same checks.

// maxSharedPolicyBody leaves room for the escaping of a HuJSON draft.
const maxSharedPolicyBody = 2 * maxPolicyBody

func readSharedPolicyBody(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSharedPolicyBody))
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// checkBase refuses a change that was based on another revision than the
// current one.
func (p *policyRequest) checkBase(w http.ResponseWriter, base *int64) bool {
	if base != nil && *base != p.snap.Revision {
		writePolicyError(w, http.StatusConflict, "policy changed: current revision is "+strconv.FormatInt(p.snap.Revision, 10))
		return false
	}
	return true
}

// readDraft turns a draft of a request into a document.
func (p *policyRequest) readDraft(w http.ResponseWriter, r *http.Request, draft *policyv1.PolicyDraft) (*policy.Draft, bool) {
	switch source := draft.GetSource().(type) {
	case *policyv1.PolicyDraft_Hujson:
		return policy.NewDraft([]byte(source.Hujson)), true
	case *policyv1.PolicyDraft_Policy:
		d, err := p.snap.Policy.NewSharedDraft(source.Policy)
		if err != nil {
			log.FromContext(r.Context()).Error("failed to edit policy", "err", err)
			writePolicyError(w, http.StatusInternalServerError, "failed to edit policy")
			return nil, false
		}
		return d, true
	}
	writePolicyError(w, http.StatusBadRequest, "draft.policy or draft.hujson is required")
	return nil, false
}

// checkDraft validates d as the next policy and runs its tests. forbidden is set
// if the caller may not make this change. The report of a caller who may edit the
// policy has it as an issue too.
func (p *policyRequest) checkDraft(w http.ResponseWriter, r *http.Request, d *policy.Draft) (report *policyv1.ValidationReport, forbidden error, ok bool) {
	report = &policyv1.ValidationReport{Issues: d.Issues, CommentsDropped: d.CommentsDropped}
	if !d.Valid() {
		return report, nil, true
	}
	d.Policy = d.Policy.WithTeams(p.snap.Teams).WithBundles(p.snap.Bundles)
	problems, err := checkChange(r, p, d.Policy)
	if err != nil {
		log.FromContext(r.Context()).Error("failed to check policy change", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to check policy change")
		return nil, nil, false
	}
	report.Valid = true
	fail := func(err error) {
		report.Valid = false
		report.Issues = append(report.Issues, &policyv1.ValidationIssue{Severity: "error", Code: problemCode(err), Message: err.Error()})
	}
	// Someone who may only read asks about the draft, not about their own rights.
	if problems.forbidden != nil && slices.ContainsFunc(policyEditors, p.holds) {
		fail(problems.forbidden)
	}
	for _, err := range problems.invalid {
		fail(err)
	}
	for _, msg := range append(d.Policy.IneffectiveWarnings(), superAdminWarnings(r, d.Policy)...) {
		report.Issues = append(report.Issues, &policyv1.ValidationIssue{Severity: "warning", Code: "grants_nothing", Message: msg})
	}
	for _, warning := range d.Policy.TeamRightsWarnings() {
		report.Issues = append(report.Issues, &policyv1.ValidationIssue{Severity: "warning", Code: "team_strong_rights", Path: warning.Path, Message: warning.Message})
	}
	report.Tests = d.Policy.RunAssertions()
	for _, t := range report.Tests {
		report.Valid = report.Valid && t.GetPassed()
	}
	return report, problems.forbidden, true
}

func problemCode(err error) string {
	switch {
	case errors.Is(err, errOwnAccess):
		return "removes_own_access"
	case errors.Is(err, policy.ErrSuperAdminRequired):
		return "super_admin_required"
	case errors.Is(err, policy.ErrProtected):
		return "policy_admin_required"
	case errors.Is(err, policy.ErrInvalidSuperAdmins):
		return "invalid_super_admins"
	case errors.Is(err, policy.ErrInvalidTeams):
		return "unknown_team"
	case errors.Is(err, policy.ErrScopedBundle):
		return "privileged_scoped"
	case errors.Is(err, policy.ErrInvalidBundles):
		return "unknown_bundle"
	}
	return "invalid_pattern"
}

// saveDraft checks d and stores it. rev is nil if it is not valid. ok is false if
// the response is written.
func (p *policyRequest) saveDraft(w http.ResponseWriter, r *http.Request, d *policy.Draft, note string, rolledBackFrom int64) (rev *domain.PolicyRevision, report *policyv1.ValidationReport, ok bool) {
	report, forbidden, ok := p.checkDraft(w, r, d)
	switch {
	case !ok:
		return nil, nil, false
	case forbidden != nil:
		p.auditRefusal(r, forbidden.Error())
		writePolicyError(w, http.StatusForbidden, forbidden.Error())
		return nil, nil, false
	case !report.GetValid():
		return nil, report, true
	}
	rev, _, ok = storePolicy(w, r, p, d.Policy, d.Source, note, rolledBackFrom)
	return rev, report, ok
}

// handleReplaceSharedPolicy lets delegated admins save too: checkChange refuses
// every difference that they may not make.
func handleReplaceSharedPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyEditors)
	if !ok {
		return
	}
	var body policyv1.ReplacePolicyRequest
	if !readSharedPolicyBody(w, r, &body) {
		return
	}
	if err := policy.CheckNote(body.GetNote()); err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !req.holds(policy.CapPolicyAdmin) {
		if !req.fromDatabase(w) {
			return
		}
		// Otherwise it would undo what others saved in the meantime.
		if body.BaseRevision == nil {
			writePolicyError(w, http.StatusBadRequest, "base_revision is required")
			return
		}
	}
	if !req.checkBase(w, body.BaseRevision) {
		return
	}
	draft, ok := req.readDraft(w, r, body.GetDraft())
	if !ok {
		return
	}
	rev, report, ok := req.saveDraft(w, r, draft, body.GetNote(), 0)
	switch {
	case !ok:
	case rev == nil:
		writeProto(w, r, http.StatusUnprocessableEntity, &policyv1.ReplacePolicyResponse{Report: report})
	default:
		writeProto(w, r, http.StatusOK, &policyv1.ReplacePolicyResponse{Saved: true, Revision: sharedRevision(rev), Report: report})
	}
}

func handleValidateSharedPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	var body policyv1.ValidatePolicyRequest
	if !readSharedPolicyBody(w, r, &body) {
		return
	}
	draft, ok := req.readDraft(w, r, body.GetDraft())
	if !ok {
		return
	}
	if report, _, ok := req.checkDraft(w, r, draft); ok {
		writeProto(w, r, http.StatusOK, &policyv1.ValidatePolicyResponse{Report: report})
	}
}

func handleRollbackSharedPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyAdmins)
	if !ok {
		return
	}
	var body policyv1.RollbackPolicyRequest
	if !readSharedPolicyBody(w, r, &body) {
		return
	}
	if body.GetRevision() < 1 {
		writePolicyError(w, http.StatusBadRequest, "revision is required")
		return
	}
	if err := policy.CheckNote(body.GetNote()); err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !req.checkBase(w, body.BaseRevision) {
		return
	}
	old, ok := lookupRevision(w, r, body.GetRevision())
	if !ok {
		return
	}
	source := req.snap.Policy.RestoreSource(old.PolicyJSON)
	rev, report, ok := req.saveDraft(w, r, policy.NewDraft(source), body.GetNote(), old.Revision)
	switch {
	case !ok:
	case rev == nil:
		writeProto(w, r, http.StatusUnprocessableEntity, &policyv1.RollbackPolicyResponse{Report: report})
	default:
		writeProto(w, r, http.StatusOK, &policyv1.RollbackPolicyResponse{Saved: true, Revision: sharedRevision(rev), Report: report})
	}
}
