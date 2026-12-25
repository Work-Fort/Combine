package web

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestPolicyAPI_TeamRightsWarnings(t *testing.T) {
	st := openTestStore(t)
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{{ID: "eng", Slug: "eng"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	c := &sharedPolicyClient{t, newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"kazw"}, HiveTeams: true}, log.New(&logged))}
	const doc = `{"combine": [
		{"repo": "*", "principals": ["group:readers"], "capabilities": ["repo:read"]},
		{"repo": "flow", "principals": ["team:eng"], "capabilities": ["pr:merge"]}
	]}`
	const want = `combine[1] gives team "eng" strong rights: pr:merge;`

	issue := func(report *policyv1.ValidationReport) {
		t.Helper()
		n := 0
		for _, i := range report.GetIssues() {
			if strings.Contains(i.GetMessage(), want) {
				n++
				if i.GetCode() != "team_strong_rights" || i.GetSeverity() != "warning" || i.GetPath() != "rules[1]" {
					t.Errorf("issue = %v", i)
				}
			}
		}
		if n != 1 || !report.GetValid() {
			t.Errorf("%d warnings, want 1 in a valid report: %v", n, report)
		}
	}
	var checked policyv1.ValidatePolicyResponse
	c.send(200, "kazw", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: hujsonDraft(doc)}, &checked)
	issue(checked.GetReport())
	if strings.Contains(logged.String(), "strong rights") {
		t.Error("validating logs the warning")
	}

	var saved policyv1.ReplacePolicyResponse
	c.send(200, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(doc), BaseRevision: proto.Int64(0)}, &saved)
	issue(saved.GetReport())
	if !saved.GetSaved() || !strings.Contains(logged.String(), "strong rights") {
		t.Errorf("saved = %t, log:\n%s", saved.GetSaved(), &logged)
	}

	for _, x := range []struct{ method, path, body string }{
		{"GET", "/policy", ""}, {"GET", "/policy/rules", ""}, {"PUT", "/policy", doc},
	} {
		code, body := c.call("kazw", x.method, x.path, x.body)
		var resp struct {
			Warnings []string `json:"warnings"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil || code != 200 || strings.Count(strings.Join(resp.Warnings, "\n"), want) != 1 {
			t.Errorf("%s %s = %d, %v: %s", x.method, x.path, code, err, body)
		}
	}
}
