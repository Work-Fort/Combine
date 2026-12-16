package web

import (
	"encoding/json"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestForgeAPI(t *testing.T) {
	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
	call := newPolicyAPIWith(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true}, log.Default())
	expect := func(want int, user, method, path, body, contains string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, got, want, contains, resp)
		}
		return resp
	}

	// bot is a Lead with every capability on org/*, ops may manage the forge
	// settings of org/app only.
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["*"]},
		{"repo": "org/app", "principals": ["ops"], "capabilities": ["repo:read", "repo:forge_admin"]},
	]}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/local"}`, "")
	expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app","allow_trunk_push":true}`, "")

	// Live settings need repo:read and a GitHub upstream.
	expect(200, "bot", "GET", "/repos/org/app/forge", "", `"name":"protect-trunk"`)
	expect(403, "kazw", "GET", "/repos/org/app/forge", "", "")
	expect(400, "bot", "GET", "/repos/org/local/forge", "", "no GitHub upstream_url")
	expect(404, "bot", "GET", "/repos/org/none/forge", "", "")
	expect(404, "bot", "GET", "/repos/org/app/forge/desired", "", "no desired forge settings")
	expect(404, "bot", "GET", "/repos/org/app/forge/diff", "", "no desired forge settings")

	desired := `{"settings": {"settings": {"description": "Managed by Combine", "merge_methods": ["rebase", "merge"]},
		"branch_rules": [{"name": "releases", "targets": ["release/*"], "block_force_push": true}]}, "note": "first"}`

	// Setting desired state needs repo:forge_admin, which "*" on org/* lacks.
	expect(403, "bot", "PUT", "/repos/org/app/forge/desired", desired, "repo:forge_admin")
	expect(403, "ops", "PUT", "/repos/org/local/forge/desired", desired, "")
	expect(400, "ops", "PUT", "/repos/org/app/forge/desired", `{"settings": {"bogus": 1}}`, "unknown field")
	expect(400, "ops", "PUT", "/repos/org/app/forge/desired", `{"settings": {"branch_rules": [{"name": "x", "targets": []}]}}`, "targets")
	expect(200, "ops", "PUT", "/repos/org/app/forge/desired", desired, `"revision":1`)
	expect(200, "bot", "GET", "/repos/org/app/forge/desired", "", `"created_by":"ops"`)

	resp := expect(200, "bot", "GET", "/repos/org/app/forge/diff", "", `"drifted":`)
	var diff struct {
		Drifted, Unknown int
		Entries          []domain.ForgeDiffEntry
	}
	if err := json.Unmarshal([]byte(resp), &diff); err != nil {
		t.Fatal(err)
	}
	// description differs, merge_methods match; the releases rule's targets
	// differ, block_force_push matches; protect-trunk is extra.
	statuses := map[string]string{}
	for _, e := range diff.Entries {
		statuses[e.Path] = e.Status
	}
	want := map[string]string{
		"settings.description":                    domain.ForgeDiffDiffers,
		"settings.merge_methods":                  domain.ForgeDiffMatch,
		"branch_rules[releases].targets":          domain.ForgeDiffDiffers,
		"branch_rules[releases].block_force_push": domain.ForgeDiffMatch,
		"branch_rules[protect-trunk]":             domain.ForgeDiffExtra,
	}
	if diff.Drifted != 3 || len(statuses) != len(want) {
		t.Errorf("diff = %s", resp)
	}
	for path, status := range want {
		if statuses[path] != status {
			t.Errorf("%s = %q, want %q", path, statuses[path], status)
		}
	}

	// The lockout guard: requiring pull requests on the trunk Combine
	// publishes to needs Combine's identity in the bypass list.
	trunkRule := func(bypass string) string {
		return `{"settings": {"branch_rules": [{"name": "trunk", "targets": ["~DEFAULT_BRANCH"], "require_pull_request": true, "bypass_actors": [` + bypass + `]}]}}`
	}
	expect(422, "ops", "PUT", "/repos/org/app/forge/desired", trunkRule(""), "set forge_publish_identity")
	expect(200, "root", "PUT", "/settings/forge_publish_identity", `{"value": "acme=app:12345, app:999"}`, "")
	expect(422, "ops", "PUT", "/repos/org/app/forge/desired", trunkRule(`{"type": "app", "id": "999"}`), "app:12345")
	expect(422, "ops", "PUT", "/repos/org/app/forge/desired", trunkRule(`{"type": "app", "id": "12345", "mode": "pull_request"}`), "lock Combine out")
	expect(200, "ops", "PUT", "/repos/org/app/forge/desired", trunkRule(`{"type": "app", "id": "12345"}`), `"revision":2`)

	// Without trunk pushes, Combine never publishes to the trunk.
	expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"allow_trunk_push":false}`, "")
	expect(200, "ops", "PUT", "/repos/org/app/forge/desired", trunkRule(""), `"revision":3`)
	// Feature branches are always published.
	expect(422, "ops", "PUT", "/repos/org/app/forge/desired",
		`{"settings": {"branch_rules": [{"name": "all", "targets": ["~ALL"], "block_force_push": true}]}}`, "feature branches")

	resp = expect(200, "bot", "GET", "/repos/org/app/forge/history", "", `"revisions"`)
	var history struct{ Revisions []backend.ForgeDesired }
	if err := json.Unmarshal([]byte(resp), &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Revisions) != 3 || history.Revisions[0].Revision != 3 || history.Revisions[2].Note != "first" {
		t.Errorf("history = %s", resp)
	}
	if f.Calls() == 0 {
		t.Error("the forge was never called")
	}
}
