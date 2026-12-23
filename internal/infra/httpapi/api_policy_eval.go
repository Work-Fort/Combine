package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
)

const (
	defaultEvalLimit = 50
	maxEvalLimit     = 200
)

// evalPageToken continues a "who may" list. It is valid for one policy, one
// version of the bundles and one query.
type evalPageToken struct {
	Policy  string `json:"p"`
	Bundles string `json:"b"`
	Query   string `json:"q"`
	// After is the last principal of the previous page.
	After string `json:"a"`
}

func (t evalPageToken) encode() (string, error) {
	data, err := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(data), err
}

func decodeEvalPageToken(s string) (t evalPageToken, err error) {
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(data, &t)
	}
	return t, err
}

// newEvalPageToken returns the token for the current policy and req, without a
// position.
func newEvalPageToken(snap policy.Snapshot, req *policyv1.EvalPolicyRequest) (evalPageToken, error) {
	query := proto.CloneOf(req)
	query.Limit, query.PageToken = nil, nil
	data, err := wire.Marshal(query)
	if err != nil {
		return evalPageToken{}, err
	}
	sum := sha256.Sum256(data)
	t := evalPageToken{Bundles: snap.Bundles.Version(), Query: hex.EncodeToString(sum[:])}
	switch {
	case req.GetDraft() != nil: // part of the query
	case snap.Revision > 0:
		t.Policy = strconv.FormatInt(snap.Revision, 10)
	default: // a file, which can change without a revision
		doc, err := snap.Policy.Canonical()
		if err != nil {
			return evalPageToken{}, err
		}
		sum := sha256.Sum256(doc)
		t.Policy = hex.EncodeToString(sum[:])
	}
	return t, nil
}

func handleEvalSharedPolicy(w http.ResponseWriter, r *http.Request) {
	req, ok := authorizePolicy(w, r, policyReaders)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPolicyBody))
	var q policyv1.EvalPolicyRequest
	if err == nil {
		err = wire.Unmarshal(body, &q)
	}
	if err != nil {
		writePolicyError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	bad := func(msg string) { writePolicyError(w, http.StatusBadRequest, msg) }

	who := q.GetPrincipal()
	switch {
	case who == "" && q.GetPermission() == "":
		bad("principal or permission is required")
		return
	case strings.HasPrefix(who, "group:"), strings.HasPrefix(who, "team:"):
		bad("principal must be the name of a user or agent, not a group or team")
		return
	case q.GetAnywhere() && len(q.GetResource()) > 0:
		bad("resource must be empty with anywhere")
		return
	}
	for key := range q.GetResource() {
		if !policy.IsScopeKey(key) {
			bad("unknown resource key " + strconv.Quote(key))
			return
		}
	}
	resp := &policyv1.EvalPolicyResponse{Resource: q.GetResource()}
	var capability string
	if q.GetPermission() != "" {
		if capability, ok = policy.SharedPermission(q.GetPermission()); !ok {
			bad("unknown permission " + strconv.Quote(q.GetPermission()))
			return
		}
		resp.Permission = policy.SharedPermissionName(capability)
	}

	pol := req.snap.Policy
	if q.GetDraft() == nil {
		resp.Revision = &req.snap.Revision
	} else {
		source, isSource := q.GetDraft().GetSource().(*policyv1.PolicyDraft_Hujson)
		if !isSource {
			bad("only drafts with hujson can be evaluated")
			return
		}
		draft, err := policy.Parse([]byte(source.Hujson))
		if err != nil {
			bad(err.Error())
			return
		}
		pol = draft.WithBootstrap(req.provider.Bootstrap()).WithTeams(req.snap.Teams).WithBundles(req.snap.Bundles)
	}
	if !req.holds(policy.CapPolicyAdmin) {
		// As in handleCheckPolicy, only they learn who the bootstrap admins are.
		pol = pol.WithoutBootstrapAdmins()
	}

	ctx := r.Context()
	people, err := principal.People(ctx, domain.StoreFromContext(ctx), pol, req.snap.Teams)
	if err != nil {
		log.FromContext(ctx).Error("failed to list principals", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to list principals")
		return
	}
	eval := policy.NewEvaluator(pol, people, q.GetResource(), q.GetAnywhere())
	switch {
	case who == "":
		if !evalPage(w, r, req, &q, resp, eval, capability) {
			return
		}
	case capability == "":
		resp.Decisions = eval.Everything(who)
	default:
		resp.Decisions = []*policyv1.EvalDecision{eval.May(who, capability)}
	}
	writeProto(w, r, http.StatusOK, resp)
}

// evalPage fills resp with one page of who may exercise capability. It returns
// false if it wrote an error.
func evalPage(w http.ResponseWriter, r *http.Request, req *policyRequest, q *policyv1.EvalPolicyRequest, resp *policyv1.EvalPolicyResponse, eval *policy.Evaluator, capability string) bool {
	if q.Limit != nil && q.GetLimit() == 0 {
		writePolicyError(w, http.StatusBadRequest, "invalid limit")
		return false
	}
	limit := defaultEvalLimit
	if q.Limit != nil {
		limit = int(min(q.GetLimit(), maxEvalLimit))
	}
	token, err := newEvalPageToken(req.snap, q)
	if err != nil {
		log.FromContext(r.Context()).Error("failed to encode page token", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "failed to evaluate policy")
		return false
	}
	after := ""
	if q.GetPageToken() != "" {
		prev, err := decodeEvalPageToken(q.GetPageToken())
		switch {
		case err != nil || prev.After == "" || prev.Query != token.Query:
			writePolicyError(w, http.StatusBadRequest, "invalid page_token: it belongs to another query")
			return false
		case prev.Policy != token.Policy || prev.Bundles != token.Bundles:
			writePolicyError(w, http.StatusConflict, "the policy or its bundles changed; restart the list")
			return false
		}
		after = prev.After
	}

	all := eval.WhoMay(capability, q.GetPrincipalQuery())
	total := uint32(len(all)) //nolint:gosec // a number of principals
	resp.Total = &total
	start := 0
	if after != "" {
		start = sort.Search(len(all), func(i int) bool { return all[i].GetPrincipal() > after })
	}
	page := all[start:]
	if len(page) > limit {
		page = page[:limit]
		token.After = page[limit-1].GetPrincipal()
		next, err := token.encode()
		if err != nil {
			writePolicyError(w, http.StatusInternalServerError, "failed to evaluate policy")
			return false
		}
		resp.NextPageToken = &next
	}
	resp.Decisions = slices.Clip(page)
	return true
}
