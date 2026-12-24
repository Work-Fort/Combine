package web

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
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
	// refuse expects an ApiError with a code.
	refuse := func(want int, user, method, path, body, code, contains string) {
		t.Helper()
		var refused combinev1.ApiError
		if err := wire.Unmarshal([]byte(expect(want, user, method, path, body, "")), &refused); err != nil {
			t.Fatal(err)
		}
		if refused.GetCode() != code || !strings.Contains(refused.GetError(), contains) {
			t.Errorf("%s %s %s refused with %v, want %s containing %q", method, path, body, &refused, code, contains)
		}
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
			refuse(403, user, c[0], c[1], c[2], "forbidden", "forbidden")
		}
	}

	expect(200, "kazw", "GET", workers, "", `"value":"2","source":"default"`)
	expect(200, "kazw", "PUT", workers, `{"value":"4"}`, `"value":"4","source":"database"`)
	for _, bad := range []string{`{"value":"0"}`, `{"value":"65"}`, `{"value":""}`} {
		refuse(400, "kazw", "PUT", workers, bad, "invalid_setting", "git_maintenance_workers: must be")
	}
	refuse(400, "kazw", "PUT", "/settings/upstream_token_files", `{"value":"acme=/etc/passwd"}`, "invalid_setting", "upstream_token_files: token file")
	refuse(400, "kazw", "PUT", "/settings/git_maintenance_schedule", `{"value":"every hour"}`, "invalid_setting", "git_maintenance_schedule")
	// A missing value is no value, also for a setting that may be empty.
	for _, path := range []string{workers, "/settings/upstream_token_files"} {
		for _, bad := range []string{`{}`, `{"value":null}`, `{"value":4}`, `{"value":"4","x":1}`, `{"value":"4"} x`, `null`, `nope`, "", `{"value":"` + strings.Repeat("a", 5000) + `"}`} {
			refuse(400, "kazw", "PUT", path, bad, "invalid_request", "value is required")
		}
	}
	expect(200, "kazw", "GET", workers, "", `"value":"4","source":"database"`)

	// Access control stays out of this API.
	for _, key := range []string{"allow_keyless", "anon_access", "unknown"} {
		refuse(404, "root", "GET", "/settings/"+key, "", "setting_not_found", "not found")
		refuse(404, "root", "PUT", "/settings/"+key, `{"value":"true"}`, "setting_not_found", "not found")
	}
	var list combinev1.ListSettingsResponse
	if err := wire.Unmarshal([]byte(expect(200, "root", "GET", "/settings", "", `{"settings":[`)), &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]*combinev1.Setting{}
	for _, s := range list.GetSettings() {
		got[s.GetKey()] = s
		if s.Value == nil || s.Default == nil || s.GetSource() == "" || s.GetDescription() == "" || s.GetValueType() == combinev1.SettingValueType_SETTING_VALUE_TYPE_UNSPECIFIED {
			t.Errorf("incomplete setting %v", s)
		}
	}
	if got["anon_access"] != nil || got["allow_keyless"] != nil {
		t.Errorf("list exposes access control: %v", got)
	}
	for key, want := range map[string]combinev1.SettingValueType{
		"git_maintenance_schedule": combinev1.SettingValueType_SETTING_VALUE_TYPE_SCHEDULE,
		"git_maintenance_workers":  combinev1.SettingValueType_SETTING_VALUE_TYPE_INTEGER,
		"hive_team_stale_after":    combinev1.SettingValueType_SETTING_VALUE_TYPE_DURATION,
		"web_bundle_budget":        combinev1.SettingValueType_SETTING_VALUE_TYPE_SIZE,
		"upstream_token_files":     combinev1.SettingValueType_SETTING_VALUE_TYPE_TEXT,
		"git_ref_format":           combinev1.SettingValueType_SETTING_VALUE_TYPE_CHOICE,
	} {
		if got[key].GetValueType() != want {
			t.Errorf("type of %s = %s, want %s", key, got[key].GetValueType(), want)
		}
	}
	if v := got["git_ref_format"].GetAllowedValues(); !slices.Equal(v, []string{"files", "reftable"}) {
		t.Errorf("ref formats = %v", v)
	}

	var changes combinev1.ListSettingChangesResponse
	if err := wire.Unmarshal([]byte(expect(200, "root", "GET", "/settings/changes", "", `{"changes":[`)), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes.GetChanges()) != 1 {
		t.Fatalf("changes = %v", &changes)
	}
	if c := changes.GetChanges()[0]; c.GetId() == "" || c.GetActorId() != "sub-kazw" || c.GetActorName() != "kazw" || c.GetAuthMethod() != "oidc" ||
		c.GetKey() != "git_maintenance_workers" || c.GetOldValue() != "" || c.GetNewValue() != "4" || time.Since(c.GetCreatedAt().AsTime()).Abs() > time.Minute {
		t.Errorf("change = %v", c)
	}

	// An empty value is a value: it clears a list, and is sent as "".
	expect(200, "kazw", "PUT", "/settings/forge_publish_identity", `{"value":"app:1"}`, `"value":"app:1"`)
	expect(200, "kazw", "PUT", "/settings/forge_publish_identity", `{"value":""}`, `"value":"","source":"database","default":""`)
}

// Settings that can't be read answer with the code internal, without the cause.
func TestSettingsAPI_Internal(t *testing.T) {
	w := httptest.NewRecorder()
	writeSettingError(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), errors.New("disk on fire"))
	var refused combinev1.ApiError
	if err := wire.Unmarshal(w.Body.Bytes(), &refused); err != nil {
		t.Fatal(err)
	}
	if w.Code != 500 || refused.GetCode() != "internal" || refused.GetError() != "failed to access settings" {
		t.Errorf("answer = %d %v", w.Code, &refused)
	}
}

// Without a policy nobody is an admin, as for the policy API.
func TestSettingsAPI_LegacyMode(t *testing.T) {
	call := newPolicyAPI(t, nil)
	if code, body := call("kazw", "GET", "/user", ""); code != 200 || !strings.Contains(body, `"policy_admin":false`) {
		t.Errorf("user = %d: %s", code, body)
	}
	for _, c := range [][2]string{{"GET", "/settings"}, {"PUT", "/settings/git_ref_format"}} {
		if code, body := call("kazw", c[0], c[1], `{"value":"files"}`); code != 403 || !strings.Contains(body, `"code":"forbidden"`) {
			t.Errorf("%v = %d: %s", c, code, body)
		}
	}
}
