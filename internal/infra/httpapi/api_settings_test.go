package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSettingsAPI(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body, contains string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, got, want, contains, resp)
		}
		return resp
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]},
		{"repo": "*", "principals": ["ops"], "capabilities": ["policy:read", "policy:onboard", "repo:admin"]}
	]}`, "")

	// The web UI shows the settings to those who may use them.
	for user, admin := range map[string]bool{"root": true, "kazw": true, "ops": false, "bot": false, "scoped": false} {
		expect(200, user, "GET", "/user", "", fmt.Sprintf(`"policy_admin":%t`, admin))
	}

	// Only policy:admin may read or change, whatever else the caller holds.
	const workers = "/settings/git_maintenance_workers"
	for _, user := range []string{"ops", "bot", "scoped"} {
		for _, c := range [][3]string{
			{"GET", "/settings", ""}, {"GET", "/settings/changes", ""}, {"GET", workers, ""}, {"PUT", workers, `{"value":"9"}`},
		} {
			expect(403, user, c[0], c[1], c[2], "forbidden")
		}
	}

	expect(200, "kazw", "GET", workers, "", `"value":"2","source":"default"`)
	expect(200, "kazw", "PUT", workers, `{"value":"4"}`, `"value":"4","source":"database"`)
	for _, bad := range []string{`{"value":"0"}`, `{"value":"65"}`, `{"value":4}`, `{}`, `{"value":null}`, `{"value":"4","x":1}`, `nope`, ""} {
		expect(400, "kazw", "PUT", workers, bad, "error")
	}
	expect(400, "kazw", "PUT", "/settings/upstream_token_files", `{"value":"acme=/etc/passwd"}`, "upstream_token_files: token file")
	expect(400, "kazw", "PUT", "/settings/git_maintenance_schedule", `{"value":"every hour"}`, "git_maintenance_schedule")
	expect(200, "kazw", "GET", workers, "", `"value":"4","source":"database"`)

	// Access control stays out of this API.
	for _, key := range []string{"allow_keyless", "anon_access", "unknown"} {
		expect(404, "root", "GET", "/settings/"+key, "", "not found")
		expect(404, "root", "PUT", "/settings/"+key, `{"value":"true"}`, "not found")
	}
	if list := expect(200, "root", "GET", "/settings", "", "hive_team_stale_after"); strings.Contains(list, "anon_access") || strings.Contains(list, "allow_keyless") {
		t.Errorf("list exposes access control: %s", list)
	}

	var changes []map[string]any
	if err := json.Unmarshal([]byte(expect(200, "root", "GET", "/settings/changes", "", "")), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0]["actor_id"] != "sub-kazw" || changes[0]["actor_name"] != "kazw" || changes[0]["auth_method"] != "oidc" ||
		changes[0]["key"] != "git_maintenance_workers" || changes[0]["old_value"] != "" || changes[0]["new_value"] != "4" {
		t.Errorf("changes = %v", changes)
	}
}

// Without a policy nobody is an admin, as for the policy API.
func TestSettingsAPI_LegacyMode(t *testing.T) {
	call := newPolicyAPI(t, nil)
	if code, body := call("kazw", "GET", "/user", ""); code != 200 || !strings.Contains(body, `"policy_admin":false`) {
		t.Errorf("user = %d: %s", code, body)
	}
	for _, c := range [][2]string{{"GET", "/settings"}, {"PUT", "/settings/git_ref_format"}} {
		if code, body := call("kazw", c[0], c[1], `{"value":"files"}`); code != 403 {
			t.Errorf("%v = %d: %s", c, code, body)
		}
	}
}
