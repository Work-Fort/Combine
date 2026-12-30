package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
)

const (
	setupPreview = "combine:delegate:repo-preview"
	setupCreate  = "combine:delegate:repo-create"
)

// setupGrantEnv is a server whose Hive tells in which order it created its teams. The
// team n is "team-<n>" with the project "prj-<n>" and person-1. By hand, service-flow may
// only preview for team-1.
type setupGrantEnv struct {
	*provisioningEnv
	created int
	down    bool
}

func newSetupGrantEnv(t *testing.T) *setupGrantEnv {
	t.Helper()
	e := &setupGrantEnv{created: 1}
	e.start(t, t.TempDir())
	e.policy(teamRule,
		`{"repo": "*", "principals": ["adm", "kazw"], "capabilities": ["policy:admin"]}`,
		`{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]}`,
		`{"repo": "*", "principals": ["bot"], "capabilities": ["policy:read"]}`,
		fmt.Sprintf(`{"principals": ["service-flow"], "grants": [{"permission": %q, "scope": {"team": "team-1"}}]}`, setupPreview))
	return e
}

// start starts a server on what is in dir.
func (e *setupGrantEnv) start(t *testing.T, dir string) {
	t.Helper()
	e.provisioningEnv = startProvisioningServer(t, openFileStore(t, dir), dir, nil, backend.BackendConfig{}, nil, nil,
		func(ctx context.Context, p *provisioningEnv, pc *provisioning.Config) context.Context {
			policies := testports.People(policy.ProviderFromContext(ctx), p.st)
			p.gate = delegation.NewGate(delegation.Config{
				Policies: policies, Store: p.st, Issuer: vectorIssuer, History: e,
				Refresh: func(ctx context.Context) error { _, err := e.FreshTeams(ctx); return err },
			})
			pc.Gate = p.gate
			return delegation.WithSetupGrants(ctx, delegation.NewSetupGrants(delegation.SetupGrantsConfig{Policies: policies, Store: p.st, History: e}))
		})
}

func (e *setupGrantEnv) restart() {
	e.t.Helper()
	if err := e.st.Close(); err != nil {
		e.t.Fatal(err)
	}
	e.start(e.t, e.dir)
}

func (e *setupGrantEnv) tip() domain.TeamHistoryTip {
	return domain.TeamHistoryTip{Epoch: "ep", Seq: uint64(e.created), Digest: fmt.Sprint("h", e.created)}
}

// FreshTeams implements domain.TeamHistory.
func (e *setupGrantEnv) FreshTeams(ctx context.Context) (*domain.TeamSnapshot, error) {
	if e.down {
		return nil, errors.New("no answer")
	}
	tip := e.tip()
	snap := &domain.TeamSnapshot{Tip: &tip}
	for n := 1; n <= e.created; n++ {
		team := hiveTeam(fmt.Sprint("team-", n), 1, 0, fmt.Sprint("prj-", n))
		team.CreatedSeq, team.CreationHistoryDigest = uint64(n), fmt.Sprint("h", n)
		snap.Teams = append(snap.Teams, team)
	}
	return snap, e.st.ReplaceTeamDirectory(ctx, fmt.Sprint("etag-", e.created), snap.Teams, time.Now())
}

// TeamCheckpoint implements domain.TeamHistory.
func (e *setupGrantEnv) TeamCheckpoint(_ context.Context, seq uint64) (*domain.TeamHistoryCheckpoint, error) {
	if e.down {
		return nil, errors.New("no answer")
	}
	return &domain.TeamHistoryCheckpoint{Tip: e.tip(), Seq: seq, Digest: fmt.Sprint("h", seq)}, nil
}

func (e *setupGrantEnv) send(user, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), method, setupGrantsBasePath+path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

// admin makes a call as the policy administrator that must succeed, and decodes the answer.
func (e *setupGrantEnv) admin(method, path, body string, out proto.Message) {
	e.t.Helper()
	w := e.send("adm", method, path, body)
	if w.Code != http.StatusOK {
		e.t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
	}
	if err := wire.Unmarshal(w.Body.Bytes(), out); err != nil {
		e.t.Fatal(err)
	}
}

// wantCall makes a delegated preview for team n.
func (e *setupGrantEnv) wantCall(what string, n, status int) {
	e.t.Helper()
	req := previewRequest()
	req.Context.TeamId, req.ProjectId = fmt.Sprint("team-", n), fmt.Sprint("prj-", n)
	body, err := wire.Marshal(req)
	if err != nil {
		e.t.Fatal(err)
	}
	w := e.preview("service-flow", string(body))
	if status == http.StatusForbidden {
		wantRefusal(e.t, w, status, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED)
	}
	if w.Code != status {
		e.t.Errorf("%s: call for team-%d = %d %s, want %d", what, n, w.Code, w.Body, status)
	}
}

// wantGrants compares the listed grants, each as its team and state.
func (e *setupGrantEnv) wantGrants(what, query string, want ...string) {
	e.t.Helper()
	var list commonv1.ListSetupGrantsResponse
	e.admin("GET", "/grants"+query, "", &list)
	var got []string
	for _, g := range list.GetGrants() {
		got = append(got, g.GetTeamId()+" "+strings.TrimPrefix(g.GetState().String(), "SETUP_GRANT_STATE_"))
		if revoked := g.GetState() == commonv1.SetupGrantState_SETUP_GRANT_STATE_REVOKED; revoked != (g.GetRevokedBy().GetSubject() == "sub-adm") || revoked != (g.RevokedAt != nil) {
			e.t.Errorf("%s: grant = %v", what, g)
		}
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("%s: grants = %q, want %q", what, got, want)
	}
}

func enableBody(key, base string, operations ...string) string {
	return fmt.Sprintf(`{"idempotency_key": %q, "service_principal": "service-flow", "operations": ["%s"], "base_revision": %q}`, key, strings.Join(operations, `","`), base)
}

// Turning automatic setup off stops new grants only. Issued ones stay visible and work,
// also after a restart, until they are revoked. Grants in the policy never change.
func TestHTTPDisableAutoSetupKeepsIssuedGrants(t *testing.T) {
	e := newSetupGrantEnv(t)
	enabled, disabled := commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_ENABLED, commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_DISABLED
	wantRule := func(what string, state commonv1.SetupGrantRuleState, active uint32) {
		t.Helper()
		var rules commonv1.ListSetupGrantRulesResponse
		e.admin("GET", "/rules", "", &rules)
		if len(rules.GetRules()) != 1 || rules.GetRules()[0].GetState() != state || rules.GetRules()[0].GetActiveGrantCount() != active {
			t.Errorf("%s: rules = %v", what, &rules)
		}
	}

	var on commonv1.EnableSetupGrantsResponse
	e.admin("POST", "/rules/enable", enableBody("on-1", "0", setupPreview), &on)
	if len(on.GetRules()) != 1 || on.GetRevision() != 1 || on.GetRules()[0].GetCutoff().GetOptInAfterSeq() != 1 || on.GetRules()[0].GetUpdatedBy().GetSubject() != "sub-adm" {
		t.Errorf("enabled = %v", &on)
	}
	e.wantGrants("before a new team", "")

	e.created = 3
	e.wantCall("a new team", 2, 200)
	e.wantCall("another new team", 3, 200)
	wantRule("after issuing", enabled, 2)

	var off commonv1.DisableSetupGrantsResponse
	e.admin("POST", "/rules/disable", `{"idempotency_key": "off-1", "service_principal": "service-flow", "operations": ["`+setupPreview+`"]}`, &off)
	if len(off.GetRules()) != 1 || off.GetRules()[0].GetState() != disabled || off.GetRules()[0].GetActiveGrantCount() != 2 {
		t.Errorf("disabled = %v", &off)
	}

	e.restart()
	e.created = 4
	wantRule("after a restart", disabled, 2)
	e.wantGrants("after a restart", "", "team-2 ACTIVE", "team-3 ACTIVE")
	e.wantCall("an issued grant after disabling", 2, 200)
	e.wantCall("a new team after disabling", 4, 403)
	e.wantCall("by hand after disabling", 1, 200)

	revoke := `{"service_principal": "service-flow", "operation": "` + setupPreview + `", "team_id": "team-2", "note": "done"}`
	var one, again commonv1.RevokeSetupGrantResponse
	e.admin("POST", "/grants/revoke", revoke, &one)
	e.admin("POST", "/grants/revoke", revoke, &again)
	if one.GetGrant().GetState() != commonv1.SetupGrantState_SETUP_GRANT_STATE_REVOKED || !proto.Equal(&one, &again) {
		t.Errorf("revoked = %v, then %v", &one, &again)
	}
	e.wantCall("a revoked grant", 2, 403)
	e.wantCall("a retry of a revoked grant", 2, 403)
	e.wantCall("the other grant", 3, 200)
	e.wantGrants("active ones", "", "team-3 ACTIVE")
	e.wantGrants("all", "?include_revoked=true", "team-2 REVOKED", "team-3 ACTIVE")
	e.wantGrants("one team", "?include_revoked=true&team_id=team-2", "team-2 REVOKED")

	// Enabling again doesn't bring it back.
	e.admin("POST", "/rules/enable", enableBody("on-2", "2", setupPreview), &on)
	if on.GetRules()[0].GetCutoff().GetOptInAfterSeq() != 4 {
		t.Errorf("enabled again = %v", &on)
	}
	e.wantCall("a revoked grant after enabling again", 2, 403)

	policyBefore, err := e.st.GetLatestPolicyRevisionNumber(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var bulk commonv1.BulkRevokeSetupGrantsResponse
	e.admin("POST", "/grants/bulk-revoke", `{"service_principal": "service-flow", "operations": ["`+setupPreview+`"], "all_teams": true}`, &bulk)
	if bulk.GetRevokedCount() != 1 {
		t.Errorf("bulk revocation = %v", &bulk)
	}
	e.wantGrants("after the bulk revocation", "?include_revoked=true", "team-2 REVOKED", "team-3 REVOKED")
	e.wantCall("a grant that was revoked in bulk", 3, 403)
	e.wantCall("by hand after the bulk revocation", 1, 200)
	if after, err := e.st.GetLatestPolicyRevisionNumber(t.Context()); err != nil || after != policyBefore {
		t.Errorf("policy revision = %d, %v, want %d", after, err, policyBefore)
	}
}

// Only policy:admin manages setup grants, and only it sees them.
func TestHTTPSetupGrantsNeedPolicyAdmin(t *testing.T) {
	e := newSetupGrantEnv(t)
	calls := []struct{ method, path, body string }{
		{"GET", "/rules", ""},
		{"POST", "/rules/enable", enableBody("k", "0", setupPreview)},
		{"POST", "/rules/disable", enableBody("k", "0", setupPreview)},
		{"GET", "/grants", ""},
		{"POST", "/grants/revoke", `{"service_principal": "service-flow", "operation": "` + setupPreview + `", "team_id": "team-1"}`},
		{"POST", "/grants/bulk-revoke", `{"service_principal": "service-flow", "operations": ["` + setupPreview + `"], "all_teams": true}`},
	}
	for _, c := range calls {
		// ops has policy:onboard, bot policy:read, and scoped is kazw with a token for
		// repo:read only.
		for _, user := range []string{"ops", "bot", "scoped", "service-flow", "person-1"} {
			if w := e.send(user, c.method, c.path, c.body); w.Code != http.StatusForbidden {
				t.Errorf("%s: %s %s = %d %s, want 403", user, c.method, c.path, w.Code, w.Body)
			}
			// Neither does a bad request tell them anything else.
			if w := e.send(user, c.method, c.path, "{"); w.Code != http.StatusForbidden {
				t.Errorf("%s: a bad %s %s = %d %s, want 403", user, c.method, c.path, w.Code, w.Body)
			}
		}
		if w := e.send("", c.method, c.path, c.body); w.Code != http.StatusUnauthorized {
			t.Errorf("nobody: %s %s = %d %s, want 401", c.method, c.path, w.Code, w.Body)
		}
	}
	var rules commonv1.ListSetupGrantRulesResponse
	e.admin("GET", "/rules", "", &rules)
	if len(rules.GetRules()) != 0 || rules.Revision == nil || rules.GetRevision() != 0 {
		t.Errorf("rules after refusals = %v", &rules)
	}
}

// Without a fresh answer from Hive nothing is enabled, but disabling needs none.
func TestHTTPEnableSetupGrantsFailsClosed(t *testing.T) {
	e := newSetupGrantEnv(t)
	unavailable := commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	e.down = true
	wantRefusal(t, e.send("adm", "POST", "/rules/enable", enableBody("k", "0", setupPreview)), 503, unavailable)
	var rules commonv1.ListSetupGrantRulesResponse
	e.admin("GET", "/rules", "", &rules)
	if len(rules.GetRules()) != 0 || rules.GetRevision() != 0 {
		t.Errorf("rules after a failure = %v", &rules)
	}

	// The same request works once Hive answers.
	e.down = false
	var on commonv1.EnableSetupGrantsResponse
	e.admin("POST", "/rules/enable", enableBody("k", "0", setupPreview), &on)
	// Adding an operation later takes a cutoff of its own.
	e.created = 2
	e.admin("POST", "/rules/enable", enableBody("k2", "1", setupPreview, setupCreate), &on)
	if r := on.GetRules(); len(r) != 2 || r[0].GetCutoff().GetOptInAfterSeq() != 1 || r[1].GetCutoff().GetOptInAfterSeq() != 2 {
		t.Errorf("rules = %v", r)
	}
	e.down = true
	var off commonv1.DisableSetupGrantsResponse
	e.admin("POST", "/rules/disable", `{"idempotency_key": "off", "service_principal": "service-flow", "operations": ["`+setupPreview+`"]}`, &off)
}

func TestHTTPSetupGrantRefusals(t *testing.T) {
	e := newSetupGrantEnv(t)
	var on commonv1.EnableSetupGrantsResponse
	e.admin("POST", "/rules/enable", enableBody("on-1", "0", setupPreview), &on)

	var rules commonv1.ListSetupGrantRulesResponse
	e.admin("GET", "/rules", "", &rules)
	if ops := rules.GetOperations(); len(ops) != 9 || slices.ContainsFunc(ops, func(op string) bool { return strings.Contains(op, "workflow") }) {
		t.Errorf("operations = %q", ops)
	}
	for _, op := range []string{"publish-branch", "pr-open", "pr-update", "merge", "status", "revoke-publication", "*"} {
		if w := e.send("adm", "POST", "/rules/enable", enableBody("w", "1", "combine:delegate:workflow-"+op)); w.Code != http.StatusBadRequest {
			t.Errorf("enable workflow-%s = %d %s, want 400", op, w.Code, w.Body)
		}
	}

	wantRefusal(t, e.send("adm", "POST", "/rules/enable", enableBody("on-2", "0", setupCreate)), 409, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE)
	wantRefusal(t, e.send("adm", "POST", "/rules/enable", enableBody("on-1", "1", setupCreate)), 409, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT)

	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/rules/enable", "{", 400},
		{"POST", "/rules/enable", `{"idempotency_key": "x", "service_principal": "service-flow", "operations": ["` + setupPreview + `"]}`, 400},
		{"POST", "/rules/enable", enableBody("x", "1", "*"), 400},
		{"POST", "/grants/revoke", `{"service_principal": "service-flow", "operation": "` + setupPreview + `", "team_id": "team-9"}`, 404},
		{"POST", "/grants/bulk-revoke", `{"service_principal": "service-flow", "operations": ["` + setupPreview + `"]}`, 400},
		{"GET", "/grants?limit=-1", "", 400},
		{"GET", "/grants?include_revoked=perhaps", "", 400},
		{"GET", "/grants?page_token=x", "", 400},
		{"GET", "/rules/enable", "", 404},
	} {
		if w := e.send("adm", c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s %s %s = %d %s, want %d", c.method, c.path, c.body, w.Code, w.Body, c.want)
		}
	}
}

func TestHTTPSetupGrantPages(t *testing.T) {
	e := newSetupGrantEnv(t)
	var on commonv1.EnableSetupGrantsResponse
	e.admin("POST", "/rules/enable", enableBody("on-1", "0", setupPreview), &on)
	e.created = 3
	e.wantCall("a new team", 2, 200)
	e.wantCall("another new team", 3, 200)
	var page commonv1.ListSetupGrantsResponse
	e.admin("GET", "/grants?limit=1", "", &page)
	if len(page.GetGrants()) != 1 || page.GetNextPageToken() == "" {
		t.Fatalf("first page = %v", &page)
	}
	e.wantGrants("second page", "?limit=1&page_token="+page.GetNextPageToken(), "team-3 ACTIVE")
}

func TestUIHealthAdvertisesSetupGrantOptIn(t *testing.T) {
	r := mux.NewRouter()
	registerUIRoutes(r, fstest.MapFS{}, "v1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ui/health", nil))
	var m commonv1.ServiceManifest
	if err := wire.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	const contract = "workfort.common.v1.delegation_opt_in"
	if !slices.Contains(m.GetCapabilities(), contract) || m.GetCapabilityBasePaths()[contract] != "/api/v1/policy/setup-grants" {
		t.Errorf("manifest = %v", &m)
	}
}
