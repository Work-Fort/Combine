package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
)

const maxPolicyBody = 1 << 20

var (
	policyReaders = []string{policy.CapPolicyRead, policy.CapPolicyOnboard, policy.CapPolicyAdmin}
	policyEditors = []string{policy.CapPolicyOnboard, policy.CapPolicyAdmin}
	policyAdmins  = []string{policy.CapPolicyAdmin}
)

// RegisterPolicyRoutes registers the runtime authorization policy API.
func RegisterPolicyRoutes(r *mux.Router) {
	r.HandleFunc("/policy", handleGetPolicy).Methods("GET")
	r.HandleFunc("/policy", handlePutPolicy).Methods("PUT")
	r.HandleFunc("/policy/revisions", handleListPolicyRevisions).Methods("GET")
	r.HandleFunc("/policy/revisions/{rev:[0-9]+}", handleGetPolicyRevision).Methods("GET")
	r.HandleFunc("/policy/rollback", handleRollbackPolicy).Methods("POST")
	r.HandleFunc("/policy/audit", handleListPolicyAudit).Methods("GET")
	r.HandleFunc("/policy/check", handleCheckPolicy).Methods("POST")
	r.HandleFunc("/policy/teams", handlePolicyTeams).Methods("GET")
	r.HandleFunc("/policy/groups", handleListPolicyGroups).Methods("GET")
	r.HandleFunc("/policy/groups", handleCreatePolicyGroup).Methods("POST")
	r.HandleFunc("/policy/groups/{group}", handleDeletePolicyGroup).Methods("DELETE")
	r.HandleFunc("/policy/groups/{group}/members/{principal}", handleAddPolicyMember).Methods("PUT")
	r.HandleFunc("/policy/groups/{group}/members/{principal}", handleRemovePolicyMember).Methods("DELETE")
	r.HandleFunc("/policy/rules", handleListPolicyRules).Methods("GET")
	r.HandleFunc("/policy/rules", handleCreatePolicyRule).Methods("POST")
	r.HandleFunc("/policy/rules/{index:[0-9]+}", handleUpdatePolicyRule).Methods("PUT")
	r.HandleFunc("/policy/rules/{index:[0-9]+}", handleDeletePolicyRule).Methods("DELETE")
}

// revisionToProto returns rev, and its document as JSON if it was loaded.
func revisionToProto(rev *domain.PolicyRevision) (*combinev1.CombinePolicyRevision, json.RawMessage) {
	out := &combinev1.CombinePolicyRevision{
		Revision:  rev.Revision,
		Sha256:    rev.SHA256,
		CreatedBy: rev.CreatedBy,
		Note:      rev.Note,
		CreatedAt: timestamppb.New(rev.CreatedAt),
	}
	if rev.PolicyJSON == "" {
		return out, nil
	}
	doc, err := policy.CanonicalSource(rev.PolicyJSON)
	if err != nil {
		log.Error("stored policy revision is unreadable", "revision", rev.Revision, "err", err)
	}
	return out, doc
}

// writePolicyDocument answers with m, a CombinePolicy or CombinePolicyRevision,
// and doc as its policy. A stored document that is no longer valid is sent
// whole, so doc may not fit the type of that field.
func writePolicyDocument(w http.ResponseWriter, r *http.Request, status int, m proto.Message, doc json.RawMessage) {
	body, err := appendPlain(nil, m.ProtoReflect())
	if err == nil && len(doc) > 0 {
		body, err = appendJSON(append(body[:len(body)-1], `,"policy":`...), doc)
		body = append(body, '}')
	}
	if err != nil {
		writeEncodeError(w, r, err)
		return
	}
	writeJSONBody(w, status, append(body, '\n'))
}

// policyRequest is an authorized call against the policy API.
type policyRequest struct {
	provider *policy.Provider
	snap     policy.Snapshot
	id       auth.Identity
}

func (p *policyRequest) holds(capability string) bool {
	return p.snap.Policy.Allows(policy.CallerOf(p.id), capability, "", "")
}

// auditRecord describes the current request for the super admin audit trail.
func (p *policyRequest) auditRecord(r *http.Request, result, detail string, revision int64) *domain.SuperAdminAudit {
	return &domain.SuperAdminAudit{
		ID:             uuid.NewString(),
		ActorID:        p.id.Subject,
		ActorName:      p.id.CanonicalName(),
		AuthMethod:     p.id.AuthMethod,
		Action:         r.Method + " " + r.URL.Path,
		Result:         result,
		Detail:         detail,
		PolicyRevision: revision,
		CreatedAt:      time.Now(),
	}
}

// auditRefusal records a refused policy change. The change stays refused if
// the record cannot be written.
func (p *policyRequest) auditRefusal(r *http.Request, reason string) {
	ctx := r.Context()
	rec := p.auditRecord(r, domain.SuperAdminAuditRefused, reason, p.snap.Revision)
	log.FromContext(ctx).Warn("refused policy change", "by", rec.ActorName, "auth_method", rec.AuthMethod, "action", rec.Action, "reason", reason)
	if err := domain.StoreFromContext(ctx).CreateSuperAdminAudit(ctx, rec); err != nil {
		log.FromContext(ctx).Error("failed to audit refused policy change", "err", err)
	}
}

// authorizePolicy requires one of caps. Unlike authorize, it denies when no
// policy is active: the legacy fallback never grants policy access.
func authorizePolicy(w http.ResponseWriter, r *http.Request, caps []string) (*policyRequest, bool) {
	ctx := r.Context()
	id, ok := auth.IdentityFromContext(ctx)
	provider := policy.ProviderFromContext(ctx)
	if ok && provider != nil {
		// Writes must be computed against the newest revision.
		provider.Invalidate()
		req := &policyRequest{provider: provider, snap: provider.Snapshot(ctx), id: id}
		if req.snap.Policy != nil && slices.ContainsFunc(caps, req.holds) {
			return req, true
		}
		if slices.Equal(caps, policyAdmins) || slices.Equal(caps, policyEditors) {
			req.auditRefusal(r, "missing capability: needs one of "+strings.Join(caps, ", "))
		}
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	return nil, false
}

func writePolicyError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// expectedRevision parses the optional expected_revision query parameter and
// rejects the request if it does not match the active revision.
func expectedRevision(w http.ResponseWriter, r *http.Request, req *policyRequest, required bool) bool {
	raw := r.URL.Query().Get("expected_revision")
	if raw == "" {
		if required {
			writePolicyError(w, http.StatusBadRequest, "expected_revision is required")
			return false
		}
		return true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid expected_revision")
		return false
	}
	if n != req.snap.Revision {
		writePolicyError(w, http.StatusConflict, "policy changed: active revision is "+strconv.FormatInt(req.snap.Revision, 10))
		return false
	}
	return true
}

// changeProblems are the reasons not to replace the policy with another.
type changeProblems struct {
	// forbidden is set if the caller may not make the change.
	forbidden error
	// invalid are the reasons why nobody may.
	invalid []error
}

// errOwnAccess refuses a change that locks its author out.
var errOwnAccess = errors.New("refusing a policy that removes your own policy:admin; configure --bootstrap-super-admin or keep a rule granting it to you")

// checkChange enforces the admin tiers and checks what proposed, a valid
// document, adds to the policy of req. The error is a failure of the store.
func checkChange(r *http.Request, req *policyRequest, proposed *policy.Policy) (problems changeProblems, err error) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	caller := policy.CallerOf(req.id)
	isAdmin := req.holds(policy.CapPolicyAdmin)
	var checks []error
	if !isAdmin {
		err := policy.CheckDelegated(ctx, store, req.snap.Policy, proposed, caller)
		if err == nil {
			err = policy.CheckDelegatedBranches(req.snap.Policy, proposed, func(matches func(string) bool) ([]policy.RepoBranches, error) {
				return repoBranches(ctx, matches)
			})
		}
		checks = append(checks, err)
	}
	checks = append(checks,
		policy.CheckSuperAdmins(ctx, store, req.snap.Policy, proposed, caller),
		policy.CheckWildcards(req.snap.Policy, proposed),
		policy.CheckTeams(req.snap.Teams, req.snap.Policy, proposed),
		policy.CheckBundles(req.snap.Bundles, req.snap.Policy, proposed))
	for _, err := range checks {
		switch {
		case err == nil:
		case errors.Is(err, policy.ErrProtected), errors.Is(err, policy.ErrSuperAdminRequired):
			if problems.forbidden == nil {
				problems.forbidden = err
			}
		case errors.Is(err, policy.ErrInvalidSuperAdmins), errors.Is(err, policy.ErrInvalidTeams), errors.Is(err, policy.ErrInvalidBundles), errors.Is(err, policy.ErrInvalidWildcard):
			problems.invalid = append(problems.invalid, err)
		default:
			return changeProblems{}, err
		}
	}
	if isAdmin && problems.forbidden == nil && len(problems.invalid) == 0 {
		boot := req.provider.Bootstrap()
		bootSuper, err := policy.AnySuperAdmin(ctx, store, boot.SuperAdmins)
		if err != nil {
			return changeProblems{}, err
		}
		if len(boot.Admins) == 0 && !bootSuper && !proposed.Allows(caller, policy.CapPolicyAdmin, "", "") {
			problems.invalid = append(problems.invalid, errOwnAccess)
		}
	}
	return problems, nil
}

// repoBranches returns the default and protected branches of the repositories
// whose names match.
func repoBranches(ctx context.Context, matches func(name string) bool) ([]policy.RepoBranches, error) {
	repos, err := domain.StoreFromContext(ctx).ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	be := backend.FromContext(ctx)
	var out []policy.RepoBranches
	for _, repo := range repos {
		if !matches(repo.Name) {
			continue
		}
		b := policy.RepoBranches{Repo: repo.Name, Protected: repo.UpstreamPublicBranches}
		if r, err := be.OpenRepo(repo.Name); err != nil {
			log.FromContext(ctx).Error("failed to read the default branch", "repo", repo.Name, "err", err)
		} else {
			b.Default = r.DefaultBranch()
		}
		out = append(out, b)
	}
	return out, nil
}

// storePolicy saves source, the document of proposed, as the revision following
// req.snap, and logs its warnings. It writes the response if that fails.
func storePolicy(w http.ResponseWriter, r *http.Request, req *policyRequest, proposed *policy.Policy, source []byte, note string, rolledBackFrom int64) (rev *domain.PolicyRevision, warnings []string, ok bool) {
	ctx := r.Context()
	author := req.id.Username
	if author == "" {
		author = req.id.Subject
	}
	// The audit record commits with the change, so neither exists alone.
	change := policy.DiffSuperAdmins(req.snap.Policy, proposed)
	err := domain.StoreFromContext(ctx).Transaction(ctx, func(tx domain.Store) error {
		var err error
		rev, err = policy.SaveSource(ctx, tx, source, &domain.PolicyRevision{
			Revision: req.snap.Revision + 1, CreatedBy: author, Note: note, RolledBackFrom: rolledBackFrom,
		})
		if err != nil {
			return err
		}
		// The database sets the time.
		if rev, err = tx.GetPolicyRevision(ctx, rev.Revision); err != nil || change.Empty() {
			return err
		}
		return tx.CreateSuperAdminAudit(ctx, req.auditRecord(r, domain.SuperAdminAuditApplied, change.String(), rev.Revision))
	})
	req.provider.Invalidate()
	switch {
	case errors.Is(err, domain.ErrPolicyConflict):
		writePolicyError(w, http.StatusConflict, "policy changed concurrently; retry")
		return nil, nil, false
	case err != nil:
		log.FromContext(ctx).Error("failed to save policy", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to save policy")
		return nil, nil, false
	}
	log.FromContext(ctx).Info("policy updated", "revision", rev.Revision, "by", rev.CreatedBy, "sha256", rev.SHA256)
	// With the bootstrap principals, whose warnings belong here too.
	warnings = policyWarnings(r, proposed.WithBootstrap(req.provider.Bootstrap()))
	for _, msg := range warnings {
		log.FromContext(ctx).Warn("policy saved with a problem", "revision", rev.Revision, "problem", msg)
	}
	return rev, warnings, true
}

// commitPolicy validates proposed, enforces the admin tiers, and
// stores it as the revision following req.snap. toSource returns the document to
// store for the validated policy, or is nil to store only what Combine knows.
func commitPolicy(w http.ResponseWriter, r *http.Request, req *policyRequest, proposed *policy.Policy, status int, rolledBackFrom int64, toSource func(*policy.Policy) ([]byte, error)) {
	note := r.URL.Query().Get("note")
	if err := policy.CheckNote(note); err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Invalid tests are not in the canonical form.
	err := proposed.TestsProblem()
	var data []byte
	if err == nil {
		data, err = proposed.Canonical()
	}
	if err == nil {
		proposed, err = policy.Parse(data)
	}
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	source := data
	if toSource != nil {
		if source, err = toSource(proposed); err == nil {
			// Check what will be stored, with the keys that Combine does not know.
			proposed, err = policy.Parse(source)
		}
		if err != nil {
			log.FromContext(r.Context()).Error("failed to edit policy", "err", err)
			writePolicyError(w, http.StatusInternalServerError, "failed to edit policy")
			return
		}
	}
	proposed = proposed.WithTeams(req.snap.Teams).WithBundles(req.snap.Bundles)

	problems, err := checkChange(r, req, proposed)
	switch {
	case err != nil:
		log.FromContext(r.Context()).Error("failed to check policy change", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to check policy change")
		return
	case problems.forbidden != nil:
		req.auditRefusal(r, problems.forbidden.Error())
		writePolicyError(w, http.StatusForbidden, problems.forbidden.Error())
		return
	case len(problems.invalid) > 0:
		if err := problems.invalid[0]; !errors.Is(err, errOwnAccess) {
			req.auditRefusal(r, err.Error())
		}
		writePolicyError(w, http.StatusBadRequest, problems.invalid[0].Error())
		return
	}
	if err := proposed.CheckAssertions(); err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}

	rev, warnings, ok := storePolicy(w, r, req, proposed, source, note, rolledBackFrom)
	if !ok {
		return
	}
	resp, doc := revisionToProto(rev)
	resp.Warnings = warnings
	writePolicyDocument(w, r, status, resp, doc)
}

// commitEdit is commitPolicy for a change to a part of the current policy. It
// keeps the rest of the document.
func commitEdit(w http.ResponseWriter, r *http.Request, req *policyRequest, next *policy.Policy, status int) {
	commitPolicy(w, r, req, next, status, 0, func(p *policy.Policy) ([]byte, error) {
		source, _, err := req.snap.Policy.Update(p)
		return source, err
	})
}

// fromDatabase refuses a change to a policy that is not in the database yet.
func (p *policyRequest) fromDatabase(w http.ResponseWriter) bool {
	if p.snap.Source != policy.SourceDatabase {
		writePolicyError(w, http.StatusConflict, "no database policy yet; a policy:admin must import one first")
		return false
	}
	return true
}

// editPolicy authorizes a group or rule change. Those edit the database
// policy only, so they never cut a file-backed daemon over by accident.
func editPolicy(w http.ResponseWriter, r *http.Request, indexed bool) (*policyRequest, bool) {
	req, ok := authorizePolicy(w, r, policyEditors)
	if !ok {
		return nil, false
	}
	if !req.fromDatabase(w) || !expectedRevision(w, r, req, indexed) {
		return nil, false
	}
	return req, true
}

func handleGetPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	data, err := req.snap.Policy.Canonical()
	if err != nil {
		writePolicyError(w, http.StatusInternalServerError, "failed to encode policy")
		return
	}
	writePolicyDocument(w, r, http.StatusOK, &combinev1.CombinePolicy{
		Source: string(req.snap.Source), Revision: req.snap.Revision, Warnings: policyWarnings(r, req.snap.Policy),
	}, data)
}

// policyWarnings lists every warning about pol.
func policyWarnings(r *http.Request, pol *policy.Policy) []string {
	return append(pol.Warnings(), superAdminWarnings(r, pol)...)
}

// superAdminWarnings lists the reasons why super admins of pol may be none.
func superAdminWarnings(r *http.Request, pol *policy.Policy) []string {
	ctx := r.Context()
	super, _, err := pol.SuperAdminWarnings(ctx, domain.StoreFromContext(ctx))
	if err != nil {
		log.FromContext(ctx).Error("failed to check super admins", "err", err)
	}
	return super
}

func handlePutPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyAdmins)
	if !ok || !expectedRevision(w, r, req, false) {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPolicyBody))
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	proposed, err := policy.Parse(body)
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	commitPolicy(w, r, req, proposed, http.StatusOK, 0, nil)
}

func handleListPolicyRevisions(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	revs, err := domain.StoreFromContext(r.Context()).ListPolicyRevisions(r.Context())
	if err != nil {
		writePolicyError(w, http.StatusInternalServerError, "failed to list policy revisions")
		return
	}
	writePlainList(w, r, http.StatusOK, protoList(revs, func(rev *domain.PolicyRevision) *combinev1.CombinePolicyRevision {
		resp, _ := revisionToProto(rev)
		return resp
	}))
}

func lookupRevision(w http.ResponseWriter, r *http.Request, n int64) (*domain.PolicyRevision, bool) {
	rev, err := domain.StoreFromContext(r.Context()).GetPolicyRevision(r.Context(), n)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writePolicyError(w, http.StatusNotFound, "policy revision not found")
	case err != nil:
		writePolicyError(w, http.StatusInternalServerError, "failed to load policy revision")
	default:
		return rev, true
	}
	return nil, false
}

func handleGetPolicyRevision(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	n, err := strconv.ParseInt(mux.Vars(r)["rev"], 10, 64)
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid revision")
		return
	}
	if rev, ok := lookupRevision(w, r, n); ok {
		resp, doc := revisionToProto(rev)
		writePolicyDocument(w, r, http.StatusOK, resp, doc)
	}
}

func handleRollbackPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyAdmins)
	if !ok || !expectedRevision(w, r, req, false) {
		return
	}
	var body combinev1.RollbackCombinePolicyRequest
	if err := decodePlainBody(w, r, maxPolicyBody, &body, false); err != nil || body.Revision <= 0 {
		writePolicyError(w, http.StatusBadRequest, "revision is required")
		return
	}
	rev, ok := lookupRevision(w, r, body.Revision)
	if !ok {
		return
	}
	proposed, err := policy.Parse([]byte(rev.PolicyJSON))
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, err.Error())
		return
	}
	commitPolicy(w, r, req, proposed, http.StatusOK, body.Revision, func(*policy.Policy) ([]byte, error) {
		return req.snap.Policy.RestoreSource(rev.PolicyJSON), nil
	})
}

// maxPolicyAudit bounds the audit listing to the most recent records.
const maxPolicyAudit = 500

func auditToProto(a *domain.SuperAdminAudit) *combinev1.CombinePolicyAuditRecord {
	return &combinev1.CombinePolicyAuditRecord{
		Id:             a.ID,
		ActorId:        a.ActorID,
		ActorName:      a.ActorName,
		AuthMethod:     a.AuthMethod,
		Action:         a.Action,
		Result:         a.Result,
		Detail:         a.Detail,
		PolicyRevision: a.PolicyRevision,
		CreatedAt:      timestamppb.New(a.CreatedAt),
	}
}

func handleListPolicyAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	records, err := domain.StoreFromContext(r.Context()).ListSuperAdminAudit(r.Context(), maxPolicyAudit)
	if err != nil {
		writePolicyError(w, http.StatusInternalServerError, "failed to list audit records")
		return
	}
	writePlainList(w, r, http.StatusOK, protoList(records, auditToProto))
}

func handleCheckPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	var body combinev1.CheckCombinePolicyRequest
	if err := decodePlainBody(w, r, maxPolicyBody, &body, false); err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if _, known := policy.KnownCapabilities[body.Capability]; !known {
		writePolicyError(w, http.StatusBadRequest, "unknown capability")
		return
	}
	if body.Kind == "" && body.Human {
		body.Kind = domain.PrincipalUser
	}
	if body.Kind != "" && body.Kind != domain.PrincipalAgent && body.Kind != domain.PrincipalUser {
		writePolicyError(w, http.StatusBadRequest, "kind must be agent or user")
		return
	}
	if body.Human && body.Kind != domain.PrincipalUser {
		writePolicyError(w, http.StatusBadRequest, "an agent is not human")
		return
	}
	ctx := r.Context()
	id, err := principal.Preview(ctx, domain.StoreFromContext(ctx),
		auth.Identity{Subject: body.Subject, Username: body.Username, Groups: body.Groups, Scopes: body.Scopes}, body.Kind, body.Human)
	resp := &combinev1.CheckCombinePolicyResponse{
		Allowed: proto.Bool(false), Subject: id.Subject, Username: id.Username,
		Source: string(req.snap.Source), Revision: req.snap.Revision,
	}
	switch {
	case errors.Is(err, principal.ErrNameTaken):
		// The request itself would be refused.
		resp.Note = err.Error()
	case err != nil:
		log.FromContext(ctx).Error("failed to resolve principal", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to resolve principal")
		return
	default:
		if body.Kind != "" {
			id.Principal = domain.Principal{Kind: body.Kind, ID: id.Subject}
		}
		caller := policy.CallerOf(id)
		// Only policy:admin holders learn who the bootstrap admins are;
		// everyone else gets the answer of the rules alone.
		byRules := req.snap.Policy.WithoutBootstrapAdmins().Allows(caller, body.Capability, body.Repo, body.Branch)
		resp.Allowed = &byRules
		resp.SuperAdmin = req.snap.Policy.IsSuperAdmin(caller)
		resp.Teams = req.snap.Teams.Of(caller.Principal)
		var notes []string
		if id.NameTrust == auth.NameForeign {
			notes = append(notes, "the username is the ID of another identity and matches nothing")
		}
		if req.holds(policy.CapPolicyAdmin) {
			bootstrapAdmin := req.snap.Policy.IsBootstrap(caller)
			resp.BootstrapAdmin = &bootstrapAdmin
			resp.AllowedByRules = &byRules
			if allowed := req.snap.Policy.Allows(caller, body.Capability, body.Repo, body.Branch); allowed && !byRules {
				resp.Allowed = proto.Bool(true)
				notes = append(notes, "allowed only by --bootstrap-admin; no rule grants it")
			}
		}
		if len(notes) > 0 {
			resp.Note = strings.Join(notes, "; ")
		}
	}
	writePlain(w, r, http.StatusOK, resp)
}

func handlePolicyTeams(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	dir, settings := req.snap.Teams.Directory()
	writePlain(w, r, http.StatusOK, teamSyncToProto(req.snap.Teams.State(), dir, settings, req.snap.Policy.TeamWarnings()))
}

// teamSyncToProto describes the sync of teams from Hive.
func teamSyncToProto(state policy.TeamState, dir domain.TeamDirectory, settings domain.TeamSyncSettings, warnings []string) *combinev1.CombinePolicyTeamSync {
	out := &combinev1.CombinePolicyTeamSync{
		State:        string(state),
		GrantsActive: state == policy.TeamsActive,
		Etag:         dir.ETag,
		LastError:    dir.LastError,
		Interval:     settings.Interval.String(),
		StaleAfter:   settings.StaleAfter.String(),
		Teams: protoList(dir.Teams, func(t domain.Team) *combinev1.CombinePolicyTeam {
			return &combinev1.CombinePolicyTeam{Slug: t.Slug, DisplayName: t.DisplayName, Members: int32(len(t.Members))} //nolint:gosec // a number of people
		}),
		Warnings: warnings,
	}
	if !dir.CheckedAt.IsZero() {
		age := int32(min(time.Since(dir.CheckedAt)/time.Second, math.MaxInt32)) //nolint:gosec // bounded
		out.LastSuccess, out.AgeSeconds = timestamppb.New(dir.CheckedAt), &age
	}
	if !dir.LastAttemptAt.IsZero() {
		out.LastAttempt = timestamppb.New(dir.LastAttemptAt)
	}
	return out
}

func handleListPolicyGroups(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	writePlain(w, r, http.StatusOK, &combinev1.ListCombinePolicyGroupsResponse{
		Source: string(req.snap.Source), Revision: req.snap.Revision, Groups: groupsToProto(req.snap.Policy.Clone().Groups),
	})
}

// groupsToProto keeps the null that a document may have instead of a list, as a
// nil value, which writePlain sends as null.
func groupsToProto(groups map[string][]string) map[string]*structpb.ListValue {
	out := make(map[string]*structpb.ListValue, len(groups))
	for name, members := range groups {
		if members == nil {
			out[name] = nil
			continue
		}
		out[name] = &structpb.ListValue{Values: protoList(members, structpb.NewStringValue)}
	}
	return out
}

func handleCreatePolicyGroup(w http.ResponseWriter, r *http.Request) {
	req, ok := editPolicy(w, r, false)
	if !ok {
		return
	}
	var body combinev1.CreateCombinePolicyGroupRequest
	if err := decodePlainBody(w, r, maxPolicyBody, &body, false); err != nil || strings.TrimSpace(body.Name) == "" {
		writePolicyError(w, http.StatusBadRequest, "name is required")
		return
	}
	next := req.snap.Policy.Clone()
	if _, exists := next.Groups[body.Name]; exists {
		writePolicyError(w, http.StatusConflict, "group already exists")
		return
	}
	if body.Members == nil {
		body.Members = []string{}
	}
	next.Groups[body.Name] = body.Members
	commitEdit(w, r, req, next, http.StatusCreated)
}

// editGroup applies change to an existing group's members.
func editGroup(w http.ResponseWriter, r *http.Request, change func(next *policy.Policy, name string, members []string) bool) {
	req, ok := editPolicy(w, r, false)
	if !ok {
		return
	}
	name := mux.Vars(r)["group"]
	next := req.snap.Policy.Clone()
	members, exists := next.Groups[name]
	if !exists {
		writePolicyError(w, http.StatusNotFound, "group not found")
		return
	}
	if !change(next, name, members) {
		writePolicyError(w, http.StatusNotFound, "member not found")
		return
	}
	commitEdit(w, r, req, next, http.StatusOK)
}

func handleDeletePolicyGroup(w http.ResponseWriter, r *http.Request) {
	editGroup(w, r, func(next *policy.Policy, name string, _ []string) bool {
		delete(next.Groups, name)
		return true
	})
}

func handleAddPolicyMember(w http.ResponseWriter, r *http.Request) {
	principal := mux.Vars(r)["principal"]
	editGroup(w, r, func(next *policy.Policy, name string, members []string) bool {
		if !slices.Contains(members, principal) {
			next.Groups[name] = append(members, principal)
		}
		return true
	})
}

func handleRemovePolicyMember(w http.ResponseWriter, r *http.Request) {
	principal := mux.Vars(r)["principal"]
	editGroup(w, r, func(next *policy.Policy, name string, members []string) bool {
		if !slices.Contains(members, principal) {
			return false
		}
		next.Groups[name] = slices.DeleteFunc(members, func(m string) bool { return m == principal })
		return true
	})
}

func handleListPolicyRules(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	rules := req.snap.Policy.Clone().Combine
	resp := &combinev1.ListCombinePolicyRulesResponse{
		Source: string(req.snap.Source), Revision: req.snap.Revision, Warnings: req.snap.Policy.Warnings(),
	}
	for i, rule := range rules {
		resp.Rules = append(resp.Rules, ruleEntryToProto(i, rule))
	}
	writePlain(w, r, http.StatusOK, resp)
}

func decodeRule(w http.ResponseWriter, r *http.Request) (policy.Rule, bool) {
	var rule combinev1.CombinePolicyRule
	// Strict: a misspelled branches must not make a rule for every branch.
	if err := decodePlainBody(w, r, maxPolicyBody, &rule, true); err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid rule")
		return policy.Rule{}, false
	}
	return ruleFromProto(&rule), true
}

func ruleFromProto(r *combinev1.CombinePolicyRule) policy.Rule {
	out := policy.Rule{
		ID:           r.GetId(),
		Description:  r.GetDescription(),
		Repo:         r.GetRepo(),
		Principals:   r.GetPrincipals(),
		Capabilities: r.GetCapabilities(),
		Branches:     r.GetBranches(),
	}
	for _, g := range r.GetGrants() {
		out.Grants = append(out.Grants, policy.Grant{Permission: g.GetPermission(), Scope: g.GetScope()})
	}
	return out
}

func ruleEntryToProto(i int, r policy.Rule) *combinev1.CombinePolicyRuleEntry {
	return &combinev1.CombinePolicyRuleEntry{
		Index:        proto.Int32(int32(i)), //nolint:gosec // an index in the policy
		Id:           r.ID,
		Description:  r.Description,
		Repo:         r.Repo,
		Principals:   r.Principals,
		Capabilities: r.Capabilities,
		Branches:     r.Branches,
		Grants: protoList(r.Grants, func(g policy.Grant) *policyv1.Grant {
			return &policyv1.Grant{Permission: g.Permission, Scope: g.Scope}
		}),
	}
}

func handleCreatePolicyRule(w http.ResponseWriter, r *http.Request) {
	req, ok := editPolicy(w, r, false)
	if !ok {
		return
	}
	rule, ok := decodeRule(w, r)
	if !ok {
		return
	}
	next := req.snap.Policy.Clone()
	next.Combine = append(next.Combine, rule)
	commitEdit(w, r, req, next, http.StatusCreated)
}

// editRule applies change at an existing rule index. The caller must name the
// revision the index was read from.
func editRule(w http.ResponseWriter, r *http.Request, change func(next *policy.Policy, i int)) {
	req, ok := editPolicy(w, r, true)
	if !ok {
		return
	}
	next := req.snap.Policy.Clone()
	i, err := strconv.Atoi(mux.Vars(r)["index"])
	if err != nil || i >= len(next.Combine) {
		writePolicyError(w, http.StatusNotFound, "rule not found")
		return
	}
	change(next, i)
	commitEdit(w, r, req, next, http.StatusOK)
}

func handleUpdatePolicyRule(w http.ResponseWriter, r *http.Request) {
	rule, ok := decodeRule(w, r)
	if !ok {
		return
	}
	editRule(w, r, func(next *policy.Policy, i int) { next.Combine[i] = rule })
}

func handleDeletePolicyRule(w http.ResponseWriter, r *http.Request) {
	editRule(w, r, func(next *policy.Policy, i int) {
		next.Combine = slices.Delete(next.Combine, i, i+1)
	})
}
