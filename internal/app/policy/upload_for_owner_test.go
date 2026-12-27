package policy

import (
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestUploadForOwnerMustBeNamed(t *testing.T) {
	pol, err := Parse([]byte(`{
		"groups": {"super_admin": ["sub-super"]},
		"combine": [
			{"repo": "*", "principals": ["nexus"], "capabilities": ["bundle:upload-for-owner"]},
			{"repo": "*", "principals": ["admin"], "capabilities": ["*"]},
		]}`))
	if err != nil {
		t.Fatal(err)
	}
	pol = pol.WithBootstrap(Bootstrap{Admins: []string{"root"}})
	for _, c := range []struct {
		caller Caller
		want   bool
	}{
		{Caller{Username: "nexus"}, true},
		{Caller{Username: "nexus", Scopes: []string{"bundle:upload-for-owner"}}, true},
		{Caller{Username: "nexus", Scopes: []string{"bundle:upload"}}, false},
		{Caller{Username: "admin"}, false},
		{Caller{Username: "root"}, false},
		{Caller{Subject: "sub-super", Human: true}, false},
	} {
		if got := pol.Allows(c.caller, CapBundleUploadForOwner, "", ""); got != c.want {
			t.Errorf("%+v = %t, want %t", c.caller, got, c.want)
		}
	}
	if pol.Allows(Caller{Username: "nexus"}, CapBundleUpload, BundleTarget("prj_1", "app_1"), "") {
		t.Error("bundle:upload-for-owner alone allows uploads")
	}
	if !ScopesExceed([]string{"bundle:upload"}, []string{CapBundleUploadForOwner}) {
		t.Error("a scoped credential may create a token with bundle:upload-for-owner")
	}
	for _, rule := range []string{
		`{"repo": "bundle:prj_1/*", "principals": ["nexus"], "capabilities": ["bundle:upload-for-owner"]}`,
		`{"repo": "*", "branches": ["main"], "principals": ["nexus"], "capabilities": ["bundle:upload-for-owner"]}`,
	} {
		if _, err := Parse([]byte(`{"combine": [` + rule + `]}`)); err == nil {
			t.Errorf("accepted %s", rule)
		}
	}
}

func TestAllowsOwner(t *testing.T) {
	pol, err := Parse([]byte(`{
		"groups": {"super_admin": ["sub-super"], "listed": ["sub-listed"], "wild": ["ci-*"]},
		"combine": [
			{"repo": "bundle:prj_1/*", "principals": ["sub-ann", "builder", "team:web", "group:listed", "group:wild", "group:oidc", "job-*"], "capabilities": ["bundle:upload"]},
			{"repo": "bundle:prj_2/*", "principals": ["*"], "capabilities": ["bundle:upload"]},
		]}`))
	if err != nil {
		t.Fatal(err)
	}
	user := func(id string) domain.Principal { return domain.Principal{Kind: domain.PrincipalUser, ID: id} }
	agent := func(id string) domain.Principal { return domain.Principal{Kind: domain.PrincipalAgent, ID: id} }
	teams := func(checked time.Time) *Teams {
		return NewTeams(true, domain.TeamDirectory{CheckedAt: checked, Teams: []domain.Team{
			{Slug: "web", Members: []domain.TeamMember{{Principal: user("sub-member"), Username: "member"}}},
		}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	}
	pol = pol.WithBootstrap(Bootstrap{Admins: []string{"sub-root"}, SuperAdmins: []string{"sub-boss"}}).WithTeams(teams(time.Now()))
	for name, c := range map[string]struct {
		owner   domain.Principal
		project string
		want    bool
	}{
		"subject":              {user("sub-ann"), "prj_1", true},
		"agent":                {agent("builder"), "prj_1", true},
		"policy group":         {user("sub-listed"), "prj_1", true},
		"team member":          {user("sub-member"), "prj_1", true},
		"team member's name":   {user("member"), "prj_1", false},
		"team, other kind":     {agent("sub-member"), "prj_1", false},
		"other project":        {user("sub-ann"), "prj_3", false},
		"unknown":              {user("sub-x"), "prj_1", false},
		"wildcard":             {agent("job-1"), "prj_1", false},
		"wildcard in a group":  {agent("ci-1"), "prj_1", false},
		"rule for everyone":    {user("sub-ann"), "prj_2", false},
		"super admin":          {user("sub-super"), "prj_1", false},
		"bootstrap super":      {user("sub-boss"), "prj_1", false},
		"bootstrap admin":      {user("sub-root"), "prj_1", false},
		"OIDC group as an ID":  {user("group:oidc"), "prj_1", false},
		"team as an ID":        {user("team:web"), "prj_1", false},
		"other kind":           {domain.Principal{Kind: "service", ID: "sub-ann"}, "prj_1", false},
		"no kind":              {domain.Principal{ID: "sub-ann"}, "prj_1", false},
		"no ID":                {user(""), "prj_1", false},
		"blank ID":             {user(" "), "prj_1", false},
		"ID with white space":  {user("sub-ann "), "prj_1", false},
		"wildcard as an owner": {user("*"), "prj_2", false},
	} {
		if got := pol.AllowsOwner(c.owner, CapBundleUpload, BundleTarget(c.project, "app_1")); got != c.want {
			t.Errorf("%s = %t, want %t", name, got, c.want)
		}
	}
	if pol.WithTeams(teams(time.Now().Add(-2*time.Hour))).AllowsOwner(user("sub-member"), CapBundleUpload, BundleTarget("prj_1", "app_1")) {
		t.Error("a stale team still grants")
	}
	if (*Policy)(nil).AllowsOwner(user("sub-ann"), CapBundleUpload, BundleTarget("prj_1", "app_1")) {
		t.Error("no policy allows an owner")
	}
}
