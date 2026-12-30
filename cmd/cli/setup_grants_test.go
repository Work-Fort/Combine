package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

// wireCall is one request that a wireServer got.
type wireCall struct {
	method, path, query string
	body                []byte
}

// wireServer answers every request with status and body, and records it.
type wireServer struct {
	*httptest.Server
	status int
	body   string
	calls  []wireCall
}

func newWireServer(t *testing.T) *wireServer {
	t.Helper()
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	s := &wireServer{status: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.calls = append(s.calls, wireCall{r.Method, r.URL.Path, r.URL.Query().Encode(), body})
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, s.body)
	}))
	t.Cleanup(s.Close)
	return s
}

// run runs a command against the server and returns its calls, stdout and stderr.
func (s *wireServer) run(t *testing.T, root *cobra.Command, args ...string) ([]wireCall, string, string, error) {
	t.Helper()
	s.calls = nil
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SilenceUsage = true
	root.SetArgs(append(args, "--server-url", s.URL))
	err := root.ExecuteContext(t.Context())
	return s.calls, out.String(), errOut.String(), err
}

func wireText(t *testing.T, m proto.Message) string {
	t.Helper()
	raw, err := wire.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func squeeze(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestSetupGrantsCLI(t *testing.T) {
	const (
		base    = "/api/v1/policy/setup-grants"
		preview = "combine:delegate:repo-preview"
		create  = "combine:delegate:repo-create"
	)
	srv := newWireServer(t)
	rule := &commonv1.SetupGrantRule{
		ServicePrincipal: "service-flow", Operation: preview, State: commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_ENABLED, Revision: 4, ActiveGrantCount: 2,
	}
	grant := &commonv1.SetupGrant{ServicePrincipal: "service-flow", Operation: preview, TeamId: "tm_1", State: commonv1.SetupGrantState_SETUP_GRANT_STATE_ACTIVE}

	for _, tc := range []struct {
		name, args   string
		method, path string
		query        string
		req, gotReq  proto.Message // the expected body, and a message to decode it into
		answer       proto.Message
		want         string
	}{
		{
			name: "list rules", args: "rules list", method: "GET", path: "/rules",
			answer: &commonv1.ListSetupGrantRulesResponse{Rules: []*commonv1.SetupGrantRule{rule}, Operations: []string{preview, create}, Revision: proto.Int64(4)},
			want:   "service-flow " + preview + " enabled 2 4 - revision: 4 available operations: " + preview + ", " + create,
		},
		{
			name: "no rules yet", args: "rules list", method: "GET", path: "/rules",
			answer: &commonv1.ListSetupGrantRulesResponse{Revision: proto.Int64(0)}, want: "revision: 0",
		},
		{
			// Base revision 0 is a value of its own and must be sent.
			name: "enable", args: "rules enable --service service-flow --op " + preview + " --op " + create + " --base-revision 0 --idempotency-key k1 --note why",
			method: "POST", path: "/rules/enable",
			req: &commonv1.EnableSetupGrantsRequest{
				IdempotencyKey: "k1", ServicePrincipal: "service-flow", Operations: []string{preview, create}, BaseRevision: proto.Int64(0), Note: "why",
			},
			gotReq: &commonv1.EnableSetupGrantsRequest{},
			answer: &commonv1.EnableSetupGrantsResponse{Rules: []*commonv1.SetupGrantRule{rule}, Revision: 4}, want: "enabled 2 4 - revision: 4",
		},
		{
			name: "disable", args: "rules disable --service service-flow --op " + preview + " --idempotency-key k2 --note why",
			method: "POST", path: "/rules/disable",
			req:    &commonv1.DisableSetupGrantsRequest{IdempotencyKey: "k2", ServicePrincipal: "service-flow", Operations: []string{preview}, Note: "why"},
			gotReq: &commonv1.DisableSetupGrantsRequest{},
			answer: &commonv1.DisableSetupGrantsResponse{Rules: []*commonv1.SetupGrantRule{rule}, Revision: 5}, want: "revision: 5",
		},
		{
			name: "list grants", args: "grants list", method: "GET", path: "/grants",
			answer: &commonv1.ListSetupGrantsResponse{Grants: []*commonv1.SetupGrant{grant}}, want: "service-flow " + preview + " tm_1 active - -",
		},
		{
			name: "list grants with filters", args: "grants list --service service-flow --op " + preview + " --team tm_1 --include-revoked --limit 5 --page-token p1",
			method: "GET", path: "/grants",
			query:  "include_revoked=true&limit=5&operation=combine%3Adelegate%3Arepo-preview&page_token=p1&service_principal=service-flow&team_id=tm_1",
			answer: &commonv1.ListSetupGrantsResponse{Grants: []*commonv1.SetupGrant{grant}, NextPageToken: "p2"}, want: "more grants: --page-token p2",
		},
		{
			name: "revoke", args: "grants revoke --service service-flow --op " + preview + " --team tm_1 --note why", method: "POST", path: "/grants/revoke",
			req:    &commonv1.RevokeSetupGrantRequest{ServicePrincipal: "service-flow", Operation: preview, TeamId: "tm_1", Note: "why"},
			gotReq: &commonv1.RevokeSetupGrantRequest{},
			answer: &commonv1.RevokeSetupGrantResponse{Grant: grant}, want: "revoked " + preview + " of service-flow for team tm_1",
		},
		{
			name: "bulk revoke in teams", args: "grants bulk-revoke --service service-flow --op " + preview + " --op " + create + " --team tm_1 --team tm_2 --note why",
			method: "POST", path: "/grants/bulk-revoke",
			req: &commonv1.BulkRevokeSetupGrantsRequest{
				ServicePrincipal: "service-flow", Operations: []string{preview, create}, TeamIds: []string{"tm_1", "tm_2"}, Note: "why",
			},
			gotReq: &commonv1.BulkRevokeSetupGrantsRequest{},
			answer: &commonv1.BulkRevokeSetupGrantsResponse{RevokedCount: 3}, want: "revoked 3 grant(s)",
		},
		{
			name: "bulk revoke everywhere", args: "grants bulk-revoke --service service-flow --op " + preview + " --all-teams",
			method: "POST", path: "/grants/bulk-revoke",
			req:    &commonv1.BulkRevokeSetupGrantsRequest{ServicePrincipal: "service-flow", Operations: []string{preview}, AllTeams: true},
			gotReq: &commonv1.BulkRevokeSetupGrantsRequest{},
			answer: &commonv1.BulkRevokeSetupGrantsResponse{}, want: "revoked 0 grant(s)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv.status, srv.body = http.StatusOK, wireText(t, tc.answer)
			calls, out, errOut, err := srv.run(t, NewSetupGrantsCmd(), strings.Fields(tc.args)...)
			if err != nil || !strings.Contains(squeeze(out+errOut), tc.want) {
				t.Errorf("output = %q %q (%v), want %q", out, errOut, err, tc.want)
			}
			if len(calls) != 1 || calls[0].method != tc.method || calls[0].path != base+tc.path || calls[0].query != tc.query {
				t.Fatalf("calls = %+v", calls)
			}
			if tc.req == nil {
				if len(calls[0].body) != 0 {
					t.Errorf("body = %s, want none", calls[0].body)
				}
			} else if err := wire.Unmarshal(calls[0].body, tc.gotReq); err != nil || !proto.Equal(tc.gotReq, tc.req) {
				t.Errorf("body = %s (%v), want %v", calls[0].body, err, tc.req)
			}

			_, out, errOut, err = srv.run(t, NewSetupGrantsCmd(), append(strings.Fields(tc.args), "--json")...)
			got := tc.answer.ProtoReflect().New().Interface()
			if err != nil || errOut != "" {
				t.Errorf("--json = %q (%v)", errOut, err)
			}
			if err := wire.Unmarshal([]byte(out), got); err != nil || !proto.Equal(got, tc.answer) {
				t.Errorf("--json = %s (%v), want %v", out, err, tc.answer)
			}
		})
	}

	enable := []string{"rules", "enable", "--service", "s", "--op", preview, "--base-revision", "1"}
	t.Run("new idempotency keys", func(t *testing.T) {
		srv.status, srv.body = http.StatusOK, "{}"
		seen := map[string]bool{}
		for range 2 {
			calls, _, _, err := srv.run(t, NewSetupGrantsCmd(), enable...)
			var req commonv1.EnableSetupGrantsRequest
			if err != nil || len(calls) != 1 || wire.Unmarshal(calls[0].body, &req) != nil || uuid.Validate(req.GetIdempotencyKey()) != nil {
				t.Fatalf("calls = %+v (%v)", calls, err)
			}
			seen[req.GetIdempotencyKey()] = true
		}
		if len(seen) != 2 {
			t.Errorf("keys = %v, want two", seen)
		}
	})

	stale := wireText(t, &commonv1.ProvisioningError{Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE, Message: "the rules changed"})
	down := wireText(t, &commonv1.ProvisioningError{Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, Message: "Hive gave no answer"})
	for _, tc := range []struct {
		status     int
		body, want string
		retryHint  bool
	}{
		{403, `{"error":"forbidden"}`, "API 403: forbidden", false},
		{409, stale, "API 409: POLICY_REVISION_STALE: the rules changed", false},
		{503, down, "API 503: UNAVAILABLE: Hive gave no answer", true},
	} {
		srv.status, srv.body = tc.status, tc.body
		_, out, errOut, err := srv.run(t, NewSetupGrantsCmd(), enable...)
		if err == nil || err.Error() != tc.want || out != "" {
			t.Errorf("%d: error = %v, output %q, want %q", tc.status, err, out, tc.want)
		}
		if got := strings.Contains(errOut, "--idempotency-key "); got != tc.retryHint {
			t.Errorf("%d: stderr = %q", tc.status, errOut)
		}
	}

	// Incomplete or contradictory commands send nothing.
	for _, args := range []string{
		"rules enable --service s --op o",
		"rules enable --service s --base-revision 1",
		"rules disable --op o",
		"grants revoke --service s --op o",
		"grants bulk-revoke --service s --op o",
		"grants bulk-revoke --service s --op o --all-teams --team tm_1",
	} {
		if calls, _, _, err := srv.run(t, NewSetupGrantsCmd(), strings.Fields(args)...); err == nil || len(calls) != 0 {
			t.Errorf("%s: %d calls, error %v", args, len(calls), err)
		}
	}
}
