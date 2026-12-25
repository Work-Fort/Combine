package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	// sharedPolicyContract names the shared policy API in the service manifest,
	// and sharedPolicyBasePath is where it is served.
	sharedPolicyContract = "workfort.policy.v1"
	sharedPolicyBasePath = "/api/v1" + sharedPolicyRoute
	sharedPolicyRoute    = "/policy/shared"

	defaultSharedRevisions = 50
	maxSharedRevisions     = 200
)

// RegisterSharedPolicyRoutes registers workfort.policy.v1, the policy API that
// every WorkFort service serves.
func RegisterSharedPolicyRoutes(r *mux.Router) {
	r.HandleFunc(sharedPolicyRoute, handleGetSharedPolicy).Methods("GET")
	r.HandleFunc(sharedPolicyRoute, handleReplaceSharedPolicy).Methods("PUT")
	r.HandleFunc(sharedPolicyRoute+"/validate", handleValidateSharedPolicy).Methods("POST")
	r.HandleFunc(sharedPolicyRoute+"/rollback", handleRollbackSharedPolicy).Methods("POST")
	r.HandleFunc(sharedPolicyRoute+"/capabilities", handleListSharedCapabilities).Methods("GET")
	r.HandleFunc(sharedPolicyRoute+"/eval", handleEvalSharedPolicy).Methods("POST")
	r.HandleFunc(sharedPolicyRoute+"/revisions", handleListSharedRevisions).Methods("GET")
	r.HandleFunc(sharedPolicyRoute+"/revisions/{rev:[0-9]+}", handleGetSharedRevision).Methods("GET")
}

func handleListSharedCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	writeProto(w, r, http.StatusOK, policy.SharedCapabilities())
}

func handleGetSharedPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	resp := &policyv1.GetPolicyResponse{
		CanReplace: req.holds(policy.CapPolicyAdmin) || req.snap.Source == policy.SourceDatabase && req.holds(policy.CapPolicyOnboard),
	}
	if req.snap.Revision > 0 {
		rev, ok := lookupRevision(w, r, req.snap.Revision)
		if !ok {
			return
		}
		resp.Snapshot = sharedSnapshot(r, rev)
	} else {
		// From a file or the bootstrap configuration, so not a saved revision.
		data, err := req.snap.Policy.Canonical()
		if err != nil {
			writePolicyError(w, http.StatusInternalServerError, "failed to encode policy")
			return
		}
		sum := sha256.Sum256(data)
		resp.Snapshot = &policyv1.PolicySnapshot{
			Revision: &policyv1.PolicyRevision{Sha256: hex.EncodeToString(sum[:])},
			Policy:   req.snap.Policy.Shared(),
			Hujson:   string(data),
		}
	}
	writeProto(w, r, http.StatusOK, resp)
}

func sharedRevision(rev *domain.PolicyRevision) *policyv1.PolicyRevision {
	out := &policyv1.PolicyRevision{
		Revision:  rev.Revision,
		Sha256:    rev.SHA256,
		CreatedBy: rev.CreatedBy,
		Note:      rev.Note,
		CreatedAt: timestamppb.New(rev.CreatedAt),
	}
	if rev.RolledBackFrom > 0 {
		out.RolledBackFrom = &rev.RolledBackFrom
	}
	return out
}

// sharedSnapshot returns rev in both forms. A revision that no longer validates,
// for example because it names a capability that is gone, has only its source.
func sharedSnapshot(r *http.Request, rev *domain.PolicyRevision) *policyv1.PolicySnapshot {
	snap := &policyv1.PolicySnapshot{Revision: sharedRevision(rev), Hujson: rev.PolicyJSON}
	pol, err := policy.Parse([]byte(rev.PolicyJSON))
	if err != nil {
		log.FromContext(r.Context()).Warn("policy revision is not valid; returning only its source", "revision", rev.Revision, "err", err)
		return snap
	}
	snap.Policy = pol.Shared()
	return snap
}

// positiveQuery parses an optional query parameter that must be at least 1, and
// returns 0 without it.
func positiveQuery(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		writePolicyError(w, http.StatusBadRequest, "invalid "+name)
		return 0, false
	}
	return n, true
}

func handleListSharedRevisions(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	before, ok := positiveQuery(w, r, "before")
	if !ok {
		return
	}
	limit, ok := positiveQuery(w, r, "limit")
	if !ok {
		return
	}
	if limit == 0 {
		limit = defaultSharedRevisions
	}
	limit = min(limit, maxSharedRevisions)

	// Newest first.
	revs, err := domain.StoreFromContext(r.Context()).ListPolicyRevisions(r.Context())
	if err != nil {
		writePolicyError(w, http.StatusInternalServerError, "failed to list policy revisions")
		return
	}
	resp := &policyv1.ListPolicyRevisionsResponse{}
	for _, rev := range revs {
		if before > 0 && rev.Revision >= before {
			continue
		}
		if n := len(resp.Revisions); int64(n) == limit {
			resp.NextBefore = &resp.Revisions[n-1].Revision
			break
		}
		resp.Revisions = append(resp.Revisions, sharedRevision(rev))
	}
	writeProto(w, r, http.StatusOK, resp)
}

func handleGetSharedRevision(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicy(w, r, policyReaders); !ok {
		return
	}
	n, err := strconv.ParseInt(mux.Vars(r)["rev"], 10, 64)
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid revision")
		return
	}
	if rev, ok := lookupRevision(w, r, n); ok {
		writeProto(w, r, http.StatusOK, &policyv1.GetPolicyRevisionResponse{Snapshot: sharedSnapshot(r, rev)})
	}
}
