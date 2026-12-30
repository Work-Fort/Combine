package delegation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

// The vectors of Proto's contract-tests/delegation_opt_in_v1.json.
type optInVectors struct {
	Operations      map[string][]string        `json:"operations"`
	NeverOperations []string                   `json:"never_operations"`
	Directories     map[string]json.RawMessage `json:"directories"`
	Checkpoints     map[string]json.RawMessage `json:"checkpoints"`
	Scenarios       []optInScenario            `json:"scenarios"`
}

type optInScenario struct {
	ID       string        `json:"id"`
	Receiver string        `json:"receiver"`
	Cache    string        `json:"cache"`
	Manual   []manualGrant `json:"manual"`
	Steps    []optInStep   `json:"steps"`
}

type manualGrant struct {
	Principal string `json:"service_principal"`
	Operation string `json:"operation"`
	TeamID    string `json:"team_id"`
}

type hiveRead struct {
	Directory   string  `json:"directory"`
	Seq         *uint64 `json:"seq,string"`
	Checkpoint  string  `json:"checkpoint"`
	NotFound    bool    `json:"not_found"`
	Unavailable bool    `json:"unavailable"`
}

type optInStep struct {
	Do           string          `json:"do"`
	Request      json.RawMessage `json:"request"`
	Hive         []hiveRead      `json:"hive"`
	BeforeCommit []optInStep     `json:"before_commit"`
	CommitFails  bool            `json:"commit_fails"`
	PolicyAdmin  *bool           `json:"policy_admin"`
	Caller       string          `json:"caller"`
	manualGrant
	ProjectID    string `json:"project_id"`
	ActorAllowed *bool  `json:"actor_allowed"`
	Answer       struct {
		Status   int             `json:"status"`
		Code     string          `json:"code"`
		Body     json.RawMessage `json:"body"`
		Rules    json.RawMessage `json:"rules"`
		Revision string          `json:"revision"`
	} `json:"answer"`
}

func loadOptIn(t *testing.T) *optInVectors {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "delegation_opt_in_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	v := &optInVectors{}
	if err := json.Unmarshal(raw, v); err != nil || len(v.Scenarios) == 0 {
		t.Fatalf("no vectors: %v", err)
	}
	return v
}

// receiver is Combine with a Hive that gives the answers of the vectors.
type receiver struct {
	t      *testing.T
	v      *optInVectors
	dsn    string
	st     domain.Store
	gate   *delegation.Gate
	admin  *delegation.SetupGrants
	manual []manualGrant
	// The step that runs now.
	reads        []hiveRead
	beforeCommit []optInStep
	commitFails  bool
}

var (
	optInAdmin = domain.Caller{Subject: "admin-1", Username: "ada", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "admin-1"}}
	// delegatedAdmin may change parts of the policy, but isn't its administrator.
	delegatedAdmin = domain.Caller{Subject: "admin-2", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "admin-2"}}
)

func newReceiver(t *testing.T, v *optInVectors, cache string, manual ...manualGrant) *receiver {
	t.Helper()
	r := &receiver{t: t, v: v, dsn: filepath.Join(t.TempDir(), "combine.db"), manual: manual}
	r.open()
	t.Cleanup(func() { _ = r.st.Close() })
	r.store(r.directory(cache))
	r.savePolicy()
	return r
}

// open starts Combine on the same database.
func (r *receiver) open() {
	r.t.Helper()
	st, err := sqlite.Open(r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	r.st = st
	wrapped := failingStore{st, r}
	policies := testports.People(policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true}), st)
	r.gate = delegation.NewGate(delegation.Config{
		Policies: policies, Store: wrapped, Issuer: issuer, History: r,
		Refresh: func(ctx context.Context) error { _, err := r.FreshTeams(ctx); return err },
	})
	r.admin = delegation.NewSetupGrants(delegation.SetupGrantsConfig{Policies: policies, Store: wrapped, History: r})
}

func (r *receiver) restart() {
	r.t.Helper()
	if err := r.st.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.open()
}

// failingStore can't commit when the vector says so.
type failingStore struct {
	domain.Store
	r *receiver
}

func (s failingStore) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	return s.Store.Transaction(ctx, func(tx domain.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		if s.r.commitFails && len(s.r.reads) == 0 {
			return errors.New("the commit failed")
		}
		return nil
	})
}

func (r *receiver) savePolicy() {
	r.t.Helper()
	rules := []string{
		`{"repo": "*", "principals": ["admin-1"], "capabilities": ["policy:admin"]}`,
		`{"repo": "*", "principals": ["admin-2"], "capabilities": ["policy:onboard"]}`,
		`{"principals": ["*"], "grants": [{"permission": "combine:repo:read", "scope": {"repo": "self"}}]}`,
	}
	for _, m := range r.manual {
		rules = append(rules, fmt.Sprintf(`{"principals": [%q], "grants": [{"permission": %q, "scope": {"team": %q}}]}`, m.Principal, m.Operation, m.TeamID))
	}
	p, err := policy.Parse([]byte(`{"combine": [` + strings.Join(rules, ",") + `]}`))
	if err != nil {
		r.t.Fatal(err)
	}
	base, err := r.st.GetLatestPolicyRevisionNumber(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := policy.Save(r.t.Context(), r.st, p, base, "t", ""); err != nil {
		r.t.Fatal(err)
	}
}

func (r *receiver) directory(name string) *domain.TeamSnapshot {
	r.t.Helper()
	raw, ok := r.v.Directories[name]
	if !ok {
		r.t.Fatalf("no directory %q", name)
	}
	var doc hivev1.TeamDirectory
	if err := wire.Unmarshal(raw, &doc); err != nil {
		r.t.Fatal(err)
	}
	snap := &domain.TeamSnapshot{}
	if doc.GetDirectoryEpoch() != "" && doc.TeamCreationWatermark != nil && doc.GetTeamCreationDigest() != "" {
		snap.Tip = &domain.TeamHistoryTip{Epoch: doc.GetDirectoryEpoch(), Seq: doc.GetTeamCreationWatermark(), Digest: doc.GetTeamCreationDigest()}
	}
	for _, d := range doc.GetTeams() {
		team := domain.Team{ID: d.GetId(), Slug: d.GetSlug(), Members: []domain.TeamMember{member(domain.PrincipalUser, "person-1")}, CreatedSeq: d.GetCreatedSeq(), CreationHistoryDigest: d.GetCreationHistoryDigest()}
		for _, p := range d.GetProjects() {
			team.Projects = append(team.Projects, domain.TeamProject{ID: p.GetId(), Name: p.GetName()})
		}
		snap.Teams = append(snap.Teams, team)
	}
	return snap
}

func (r *receiver) store(snap *domain.TeamSnapshot) {
	r.t.Helper()
	if err := r.st.ReplaceTeamDirectory(r.t.Context(), "e", snap.Teams, time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *receiver) nextRead(what string) hiveRead {
	r.t.Helper()
	if len(r.reads) == 0 {
		r.t.Errorf("unexpected read of %s", what)
		return hiveRead{Unavailable: true}
	}
	next := r.reads[0]
	r.reads = r.reads[1:]
	return next
}

// lastRead does what others commit between the last answer of Hive and the commit.
func (r *receiver) lastRead() {
	if len(r.reads) == 0 && len(r.beforeCommit) > 0 {
		steps := r.beforeCommit
		r.beforeCommit = nil
		r.run(steps)
	}
}

func (r *receiver) FreshTeams(context.Context) (*domain.TeamSnapshot, error) {
	next := r.nextRead("the directory")
	if next.Seq != nil {
		r.t.Error("read the directory, want a checkpoint")
	}
	if next.Unavailable || next.Directory == "" {
		return nil, errors.New("no answer")
	}
	snap := r.directory(next.Directory)
	r.store(snap)
	r.lastRead()
	return snap, nil
}

func (r *receiver) TeamCheckpoint(_ context.Context, seq uint64) (*domain.TeamHistoryCheckpoint, error) {
	next := r.nextRead("a checkpoint")
	if next.Seq == nil || *next.Seq != seq {
		r.t.Errorf("read checkpoint %d, want %+v", seq, next)
	}
	if next.Unavailable || next.NotFound || next.Checkpoint == "" {
		return nil, errors.New("no answer")
	}
	var doc hivev1.TeamCreationCheckpoint
	if err := wire.Unmarshal(r.v.Checkpoints[next.Checkpoint], &doc); err != nil {
		r.t.Fatal(err)
	}
	r.lastRead()
	return &domain.TeamHistoryCheckpoint{
		Tip: domain.TeamHistoryTip{Epoch: doc.GetDirectoryEpoch(), Seq: doc.GetTeamCreationWatermark(), Digest: doc.GetTeamCreationDigest()},
		Seq: doc.GetSeq(), Digest: doc.GetHistoryDigest(),
	}, nil
}

// call is a delegated call of a setup operation, given by the name in the contract.
func (r *receiver) call(caller, operation, teamID, projectID string, actorAllowed bool) *delegation.Error {
	r.t.Helper()
	claim, refused := delegation.Preview(&commonv1.DelegatedPreviewContext{ActorIssuer: issuer, ActorSubject: "person-1", TeamId: teamID})
	if refused != nil {
		return refused
	}
	op := delegation.Operation{
		Permission: strings.TrimPrefix(operation, "combine:"), Context: delegation.PreviewContext,
		May: func(*delegation.Grant) bool { return actorAllowed },
	}
	who := domain.Caller{Subject: caller, AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: caller}}
	_, refused = r.gate.Authorize(r.t.Context(), who, delegation.Request{Operation: op, Claim: claim, ProjectID: projectID, Target: "orbit"})
	return refused
}

var refusalStatus = map[commonv1.ProvisioningErrorCode]int{
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT:       400,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED:     403,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE:           503,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT:  409,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE: 409,
}

func answerOf(err error) (status int, code string) {
	var refused *delegation.Error
	switch {
	case err == nil:
		return 200, ""
	case errors.As(err, &refused):
		return refusalStatus[refused.Code], refused.Code.String()
	case errors.Is(err, delegation.ErrSetupGrantRequest):
		return 400, ""
	case errors.Is(err, delegation.ErrNotPolicyAdmin):
		return 403, ""
	case errors.Is(err, domain.ErrNotFound):
		return 404, ""
	}
	return 500, ""
}

// plain leaves out who and when, which the vectors don't have.
func plain(m proto.Message) proto.Message {
	rule := func(r *commonv1.SetupGrantRule) { r.UpdatedBy, r.UpdatedAt = nil, nil }
	grant := func(g *commonv1.SetupGrant) { g.IssuedAt, g.RevokedAt, g.RevokedBy = nil, nil, nil }
	switch m := m.(type) {
	case *commonv1.EnableSetupGrantsResponse:
		for _, r := range m.Rules {
			rule(r)
		}
	case *commonv1.DisableSetupGrantsResponse:
		for _, r := range m.Rules {
			rule(r)
		}
	case *commonv1.ListSetupGrantRulesResponse:
		m.Operations = nil
		for _, r := range m.Rules {
			rule(r)
		}
	case *commonv1.ListSetupGrantsResponse:
		for _, g := range m.Grants {
			grant(g)
		}
	case *commonv1.RevokeSetupGrantResponse:
		grant(m.Grant)
	}
	return m
}

func (r *receiver) run(steps []optInStep) {
	r.t.Helper()
	outerReads, outerCommit, outerFails := r.reads, r.beforeCommit, r.commitFails
	defer func() { r.reads, r.beforeCommit, r.commitFails = outerReads, outerCommit, outerFails }()
	for i, s := range steps {
		where := fmt.Sprintf("step %d (%s %s)", i+1, s.Do, s.TeamID)
		r.reads, r.beforeCommit, r.commitFails = s.Hive, s.BeforeCommit, s.CommitFails
		admin := optInAdmin
		if s.PolicyAdmin != nil && !*s.PolicyAdmin {
			admin = delegatedAdmin
		}
		ctx := r.t.Context()
		var (
			body proto.Message
			err  error
		)
		read := func(req proto.Message) {
			if err := wire.Unmarshal(s.Request, req); err != nil {
				r.t.Fatal(err)
			}
		}
		keep := func(m proto.Message, e error) {
			if err = e; e == nil {
				body = plain(m)
			}
		}
		switch s.Do {
		case "enable":
			req := &commonv1.EnableSetupGrantsRequest{}
			read(req)
			m, e := r.admin.Enable(ctx, admin, req)
			keep(m, e)
		case "disable":
			req := &commonv1.DisableSetupGrantsRequest{}
			read(req)
			m, e := r.admin.Disable(ctx, admin, req)
			keep(m, e)
		case "revoke":
			req := &commonv1.RevokeSetupGrantRequest{}
			read(req)
			m, e := r.admin.Revoke(ctx, admin, req)
			keep(m, e)
		case "bulk_revoke":
			req := &commonv1.BulkRevokeSetupGrantsRequest{}
			read(req)
			m, e := r.admin.BulkRevoke(ctx, admin, req)
			keep(m, e)
		case "list_grants":
			req := &commonv1.ListSetupGrantsRequest{}
			read(req)
			m, e := r.admin.ListGrants(ctx, admin, req)
			keep(m, e)
		case "list_rules":
			m, e := r.admin.ListRules(ctx, admin)
			keep(m, e)
			s.Answer.Status = 200
			s.Answer.Body = json.RawMessage(fmt.Sprintf(`{"rules":%s,"revision":%q}`, s.Answer.Rules, s.Answer.Revision))
			if string(s.Answer.Rules) == "[]" {
				s.Answer.Body = json.RawMessage(fmt.Sprintf(`{"revision":%q}`, s.Answer.Revision))
			}
		case "call":
			if refused := r.call(s.Caller, s.Operation, s.TeamID, s.ProjectID, s.ActorAllowed == nil || *s.ActorAllowed); refused != nil {
				err = refused
			}
		case "grant_by_hand":
			r.manual = append(r.manual, s.manualGrant)
			r.savePolicy()
			continue
		case "restart":
			r.restart()
			continue
		default:
			r.t.Fatalf("%s: unknown step", where)
		}
		if status, code := answerOf(err); status != s.Answer.Status || code != s.Answer.Code {
			r.t.Errorf("%s: answer %d %s (%v), want %d %s", where, status, code, err, s.Answer.Status, s.Answer.Code)
		}
		if len(r.reads) != 0 || len(r.beforeCommit) != 0 {
			r.t.Errorf("%s: %d reads of Hive and %d changes didn't happen", where, len(r.reads), len(r.beforeCommit))
		}
		if (body != nil) != (s.Answer.Body != nil) {
			r.t.Errorf("%s: body %v, want %s", where, body, s.Answer.Body)
		} else if body != nil {
			raw, err := wire.Marshal(body)
			if err != nil {
				r.t.Fatal(err)
			}
			var got, want any
			if err := errors.Join(json.Unmarshal(raw, &got), json.Unmarshal(s.Answer.Body, &want)); err != nil {
				r.t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				r.t.Errorf("%s:\n got %s\nwant %s", where, raw, s.Answer.Body)
			}
		}
	}
}

// TestDelegationOptInScenarios runs the vectors of the contract against the real gate,
// administration and store.
func TestDelegationOptInScenarios(t *testing.T) {
	t.Parallel()
	v := loadOptIn(t)
	ran := map[string]bool{}
	for _, s := range v.Scenarios {
		if s.Receiver != "combine" {
			continue
		}
		ran[s.ID] = true
		t.Run(s.ID, func(t *testing.T) {
			t.Parallel()
			newReceiver(t, v, s.Cache, s.Manual...).run(s.Steps)
		})
	}
	// A vector that is dropped or renamed must fail here.
	for _, id := range []string{
		"off-by-default", "late-pre-opt-in-team", "team-created-before-commit", "cutoff-per-operation", "enable-again-takes-new-cutoff",
		"disable-keeps-issued-grants", "disable-keeps-issued-grants-until-bulk-revoke", "permission-by-hand-next-to-revoked-grant",
		"revoke-wins-over-replay", "disable-wins-over-issue", "same-watermark-other-teams", "other-epoch", "watermark-below-cutoff",
		"deleted-boundary-matches", "insert-before-checkpoint-once", "insert-before-checkpoint-twice", "second-directory-behind-checkpoint",
		"second-directory-other-tip-than-checkpoint", "unseen-team-or-project", "fast-refusal", "empty-fort", "enable-fails-closed",
		"enable-needs-policy-admin-and-exact-names",
	} {
		if !ran[id] {
			t.Errorf("the scenario %s is missing", id)
		}
	}
}

const repoCreate = "combine:delegate:repo-create"

func (r *receiver) enable(key string, base int64, directory string, operations ...string) {
	r.t.Helper()
	r.reads = []hiveRead{{Directory: directory}}
	if _, err := r.admin.Enable(r.t.Context(), optInAdmin, &commonv1.EnableSetupGrantsRequest{
		IdempotencyKey: key, ServicePrincipal: "service-flow", Operations: operations, BaseRevision: &base,
	}); err != nil {
		r.t.Fatal(err)
	}
}

// expect makes a call for which Hive gives these answers.
func (r *receiver) expect(what, teamID string, status int, reads ...hiveRead) {
	r.t.Helper()
	r.reads = reads
	var err error
	if refused := r.call("service-flow", repoCreate, teamID, "", true); refused != nil {
		err = refused
	}
	if got, _ := answerOf(err); got != status || len(r.reads) != 0 {
		r.t.Errorf("%s: answer %d (%v), want %d; %d reads are left", what, got, err, status, len(r.reads))
	}
}

func (r *receiver) rule() *domain.SetupGrantRule {
	r.t.Helper()
	rule, err := r.st.GetSetupGrantRule(r.t.Context(), "service-flow", repoCreate)
	if err != nil {
		r.t.Fatal(err)
	}
	return rule
}

// issued returns the teams that have a grant, revoked ones included.
func (r *receiver) issued() (out []string) {
	r.t.Helper()
	grants, err := r.st.ListSetupGrants(r.t.Context(), domain.SetupGrantFilter{IncludeRevoked: true})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, g := range grants {
		out = append(out, g.TeamID)
	}
	return out
}

func point(seq uint64, name string) hiveRead { return hiveRead{Seq: &seq, Checkpoint: name} }

// TestDisableAutoSetupKeepsIssuedGrants: turning automatic setup off stops new grants
// only. Those that were issued work until they are revoked, also after a restart, and
// nothing brings a revoked one back. Permissions given by hand never change.
func TestDisableAutoSetupKeepsIssuedGrants(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3", manualGrant{"service-flow", repoCreate, "team_1"})
	ctx := t.Context()
	r.enable("on-1", 0, "at-3", repoCreate)
	r.expect("a new team", "team_4", 200, hiveRead{Directory: "at-4"})
	r.expect("another new team", "team_5", 200, hiveRead{Directory: "at-5"})

	if _, err := r.admin.Disable(ctx, optInAdmin, &commonv1.DisableSetupGrantsRequest{IdempotencyKey: "off-1", ServicePrincipal: "service-flow", Operations: []string{repoCreate}}); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.expect("an issued grant after disabling", "team_4", 200)
	r.expect("a new team after disabling", "team_6", 403, hiveRead{Directory: "at-6"})
	r.expect("by hand after disabling", "team_1", 200)
	if got := r.rule(); got.State != domain.SetupRuleDisabled || got.ActiveGrants != 2 {
		t.Errorf("rule = %+v", got)
	}

	if _, err := r.admin.Revoke(ctx, optInAdmin, &commonv1.RevokeSetupGrantRequest{ServicePrincipal: "service-flow", Operation: repoCreate, TeamId: "team_4"}); err != nil {
		t.Fatal(err)
	}
	r.expect("a revoked grant", "team_4", 403)
	r.expect("the other grant", "team_5", 200)
	// Not even a new opt-in from before the team brings it back.
	r.enable("on-2", 2, "at-3", repoCreate)
	r.expect("a revoked grant after enabling again", "team_4", 403, hiveRead{Directory: "at-6"})
	r.restart()
	r.expect("a revoked grant after a restart", "team_4", 403)

	out, err := r.admin.BulkRevoke(ctx, optInAdmin, &commonv1.BulkRevokeSetupGrantsRequest{ServicePrincipal: "service-flow", Operations: domain.SetupOperations(), AllTeams: true})
	if err != nil || out.GetRevokedCount() != 1 {
		t.Fatalf("bulk revocation = %v, %v", out, err)
	}
	r.expect("a grant that was revoked in bulk", "team_5", 403)
	r.expect("by hand after the bulk revocation", "team_1", 200)

	events, err := r.st.ListSetupGrantEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	if want := []string{"bulk-revoke", "enable", "revoke", "disable", "enable"}; !slices.Equal(actions, want) {
		t.Errorf("events = %q, want %q", actions, want)
	}
}

// TestTeamMissingOnGrantRetry: a team that is missing when the directory has to be read
// again gets no grant, whatever the first answer said, and that suspends nothing.
func TestTeamMissingOnGrantRetry(t *testing.T) {
	v := loadOptIn(t)
	for name, second := range map[string]string{
		"later history": "at-5-boundary-deleted",
		// Even if this answer would suspend the rule for a team that it has.
		"history that went back": "at-4-boundary-deleted",
		"other database":         "other-epoch-at-4",
	} {
		t.Run(name, func(t *testing.T) {
			// The second answer lacks the team that the first one has.
			var doc hivev1.TeamDirectory
			if err := wire.Unmarshal(v.Directories[second], &doc); err != nil {
				t.Fatal(err)
			}
			doc.Teams = slices.DeleteFunc(doc.Teams, func(d *hivev1.DirectoryTeam) bool { return d.GetId() == "team_4" })
			raw, err := wire.Marshal(&doc)
			if err != nil {
				t.Fatal(err)
			}
			changed := *v
			changed.Directories = map[string]json.RawMessage{"second": raw}
			for id, d := range v.Directories {
				changed.Directories[id] = d
			}

			r := newReceiver(t, &changed, "at-3")
			r.enable("on-1", 0, "at-3", repoCreate)
			r.expect("missing on the second read", "team_4", 503, hiveRead{Directory: "at-4-boundary-deleted"}, point(3, "3-of-5"), hiveRead{Directory: "second"})
			if got := r.issued(); len(got) != 0 {
				t.Errorf("grants for %q", got)
			}
			if got := r.rule(); got.State != domain.SetupRuleEnabled || got.Revision != 1 {
				t.Errorf("rule = %+v", got)
			}
		})
	}
	t.Run("missing on the only read", func(t *testing.T) {
		r := newReceiver(t, v, "at-3")
		r.enable("on-1", 0, "at-3", repoCreate)
		r.expect("unknown team", "team_9", 503, hiveRead{Directory: "at-4"})
		if got := r.rule(); got.State != domain.SetupRuleEnabled || len(r.issued()) != 0 {
			t.Errorf("rule = %+v", got)
		}
	})
}

// The newest tip that was seen is kept, also of a call that got no grant and after a
// restart. As the contract says, it doesn't count for the next call.
func TestObservedHistoryIsKept(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3")
	r.enable("on-1", 0, "at-3", repoCreate)
	r.expect("teams are being created", "team_4", 503,
		hiveRead{Directory: "at-4-boundary-deleted"}, point(3, "3-of-5"), hiveRead{Directory: "at-5-boundary-deleted"}, point(3, "3-of-6"))
	r.restart()
	if got := r.rule(); got.State != domain.SetupRuleEnabled || got.Observed.Seq != 6 || got.Observed.Digest == "" || got.Revision != 1 {
		t.Fatalf("rule = %+v", got)
	}
	r.expect("an earlier history", "team_4", 200, hiveRead{Directory: "at-5"})
	if got := r.rule(); got.State != domain.SetupRuleEnabled || got.Observed.Seq != 6 || got.Cutoff.Seq != 3 {
		t.Errorf("rule = %+v", got)
	}
}

// Exactly the setup operations can be opted in to, and a rule for one gives no other.
func TestSetupOperations(t *testing.T) {
	v := loadOptIn(t)
	if got := domain.SetupOperations(); !slices.Equal(got, v.Operations["combine"]) || len(got) != 9 {
		t.Errorf("operations = %q", got)
	}
	r := newReceiver(t, v, "at-3")
	never := append([]string{
		"combine:" + domain.CapDelegateWorkflowPublish, "combine:" + domain.CapDelegateWorkflowOpenPR, "combine:" + domain.CapDelegateWorkflowUpdatePR,
		"combine:" + domain.CapDelegateWorkflowMerge, "combine:" + domain.CapDelegateWorkflowStatus, "combine:" + domain.CapDelegateWorkflowRevoke,
		domain.CapDelegateRepoCreate,
	}, v.NeverOperations...)
	for _, op := range never {
		_, err := r.admin.Enable(t.Context(), optInAdmin, &commonv1.EnableSetupGrantsRequest{
			IdempotencyKey: "k", ServicePrincipal: "service-flow", Operations: []string{repoCreate, op}, BaseRevision: proto.Int64(0),
		})
		if !errors.Is(err, delegation.ErrSetupGrantRequest) {
			t.Errorf("%q: %v", op, err)
		}
	}
	r.enable("on-1", 0, "at-3", domain.SetupOperations()...)
	r.reads = nil
	if refused := r.call("service-flow", "combine:"+domain.CapDelegateWorkflowMerge, "team_4", "", true); refused == nil || refused.Code != denied {
		t.Errorf("a workflow operation: %v", refused)
	}
}

// Only a service whose key covers the operation can use a grant.
func TestSetupGrantNeedsTheKeysScope(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3")
	r.enable("on-1", 0, "at-3", repoCreate)
	r.expect("a new team", "team_4", 200, hiveRead{Directory: "at-4"})
	claim, refused := delegation.Preview(&commonv1.DelegatedPreviewContext{ActorIssuer: issuer, ActorSubject: "person-1", TeamId: "team_4"})
	if refused != nil {
		t.Fatal(refused)
	}
	req := delegation.Request{Claim: claim, Target: "orbit", Operation: delegation.Operation{
		Permission: domain.CapDelegateRepoCreate, Context: delegation.PreviewContext, May: func(*delegation.Grant) bool { return true },
	}}
	service := domain.Caller{Subject: "service-flow", AuthMethod: "apikey", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "service-flow"}}
	limited, person := service, service
	limited.Scopes = []string{"repo:read"}
	person.Principal.Kind = domain.PrincipalUser
	for name, c := range map[string]struct {
		who  domain.Caller
		want bool
	}{"service": {service, true}, "limited key": {limited, false}, "person": {person, false}} {
		if _, refused := r.gate.Authorize(t.Context(), c.who, req); (refused == nil) != c.want {
			t.Errorf("%s: %v", name, refused)
		}
	}
}

// Administering setup grants needs policy:admin for every method.
func TestSetupGrantsNeedPolicyAdmin(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3")
	ctx := t.Context()
	for _, who := range []domain.Caller{delegatedAdmin, {Subject: "service-flow", AuthMethod: "mtls"}, {}} {
		_, e1 := r.admin.ListRules(ctx, who)
		_, e2 := r.admin.Enable(ctx, who, &commonv1.EnableSetupGrantsRequest{})
		_, e3 := r.admin.Disable(ctx, who, &commonv1.DisableSetupGrantsRequest{})
		_, e4 := r.admin.ListGrants(ctx, who, &commonv1.ListSetupGrantsRequest{})
		_, e5 := r.admin.Revoke(ctx, who, &commonv1.RevokeSetupGrantRequest{})
		_, e6 := r.admin.BulkRevoke(ctx, who, &commonv1.BulkRevokeSetupGrantsRequest{})
		for i, err := range []error{e1, e2, e3, e4, e5, e6} {
			if !errors.Is(err, delegation.ErrNotPolicyAdmin) {
				t.Errorf("%q, method %d: %v", who.Subject, i+1, err)
			}
		}
	}
}

// Pages of grants fit together.
func TestListSetupGrantsPages(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3")
	r.enable("on-1", 0, "at-3", repoCreate)
	r.expect("team 4", "team_4", 200, hiveRead{Directory: "at-5"})
	r.expect("team 5", "team_5", 200, hiveRead{Directory: "at-5"})
	var got []string
	token := ""
	for range 3 {
		page, err := r.admin.ListGrants(t.Context(), optInAdmin, &commonv1.ListSetupGrantsRequest{Limit: 1, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range page.GetGrants() {
			got = append(got, g.GetTeamId())
		}
		if token = page.GetNextPageToken(); token == "" {
			break
		}
	}
	if !slices.Equal(got, []string{"team_4", "team_5"}) || token != "" {
		t.Errorf("grants = %q, token %q", got, token)
	}
}

// The last check, in the transaction that makes a repository visible, takes an issued
// grant too. It issues none itself, because it can't ask Hive.
func TestConfirmAudienceWithSetupGrant(t *testing.T) {
	r := newReceiver(t, loadOptIn(t), "at-3")
	ctx := t.Context()
	r.enable("on-1", 0, "at-3", repoCreate)
	claim, refused := delegation.Preview(&commonv1.DelegatedPreviewContext{ActorIssuer: issuer, ActorSubject: "person-1", TeamId: "team_4"})
	if refused != nil {
		t.Fatal(refused)
	}
	req := delegation.Request{Claim: claim, Target: "orbit", Operation: delegation.Operation{
		Permission: domain.CapDelegateRepoCreate, Context: delegation.PreviewContext, May: func(*delegation.Grant) bool { return true },
	}}
	flow := domain.Caller{Subject: "service-flow", AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "service-flow"}}
	const scope = commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM
	digest := ""
	confirm := func() (code commonv1.ProvisioningErrorCode) {
		t.Helper()
		if err := r.st.Transaction(ctx, func(tx domain.Store) error {
			if refused := r.gate.ConfirmAudienceIn(ctx, tx, flow, req, scope, digest); refused != nil {
				code = refused.Code
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return code
	}

	r.store(r.directory("at-4"))
	if got := confirm(); got != gone || len(r.issued()) != 0 {
		t.Errorf("without a grant: %s, grants for %q", got, r.issued())
	}
	r.reads = []hiveRead{{Directory: "at-4"}}
	grant, refused := r.gate.Authorize(ctx, flow, req)
	if refused != nil {
		t.Fatal(refused)
	}
	audience, _, refused := r.gate.Audience(ctx, grant, scope, nil)
	if refused != nil {
		t.Fatal(refused)
	}
	digest = audience.GetDigest()
	if got := confirm(); got != 0 {
		t.Errorf("with a grant: %s", got)
	}
	if _, err := r.admin.Revoke(ctx, optInAdmin, &commonv1.RevokeSetupGrantRequest{ServicePrincipal: "service-flow", Operation: repoCreate, TeamId: "team_4"}); err != nil {
		t.Fatal(err)
	}
	if got := confirm(); got != denied {
		t.Errorf("with a revoked grant: %s", got)
	}
}
