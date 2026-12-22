package policy

import "testing"

func TestBundleUploadMustBeNamed(t *testing.T) {
	pol, err := Parse([]byte(`{"combine": [
		{"repo": "*", "principals": ["admin"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["writer"], "capabilities": ["repo:admin", "repo:write"]},
		// A pattern for repositories that also matches the target, and a "*".
		{"repo": "*/game_1", "principals": ["lead"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["branchy"], "capabilities": ["*"], "branches": ["feat/*"]},
		{"repo": "bundle:prj_1/*", "principals": ["nexus"], "capabilities": ["bundle:upload"]},
		{"repo": "prj_1/*", "principals": ["mistaken"], "capabilities": ["bundle:upload"]},
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user, project string
		want          bool
	}{
		{"admin", "prj_1", true},
		{"writer", "prj_1", false},
		{"lead", "prj_1", false},
		{"branchy", "prj_1", false},
		{"nexus", "prj_1", true},
		{"nexus", "prj_10", false},
		{"nexus", "prj_2", false},
		{"mistaken", "prj_1", false},
	} {
		if got := pol.Allows(Caller{Username: c.user}, CapBundleUpload, BundleTarget(c.project, "game_1"), ""); got != c.want {
			t.Errorf("%s on %s = %t, want %t", c.user, c.project, got, c.want)
		}
	}
	if pol.Allows(Caller{Username: "nexus", Scopes: []string{"repo:write"}}, CapBundleUpload, BundleTarget("prj_1", "game_1"), "") {
		t.Error("a key without the scope may upload")
	}
	if pol.Allows(Caller{Username: "nexus"}, "repo:read", "prj_1/app", "") {
		t.Error("bundle:upload gives access to repositories")
	}
}
