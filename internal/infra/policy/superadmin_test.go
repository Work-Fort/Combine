package policy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func TestSuperAdminEvaluation(t *testing.T) {
	ctx := context.Background()
	const listed = `"groups":{"super_admin":["kazw","sub-second"]}`
	policies := map[string]string{
		"no rules":       `{` + listed + `}`,
		"denying rules":  `{` + listed + `,"combine":[{"repo":"other","principals":["bob"],"capabilities":["repo:read"]}]}`,
		"broken rules":   `{` + listed + `,"combine":[{"repo":"*","principals":["bob"],"capabilities":["from:the-future"]}]}`,
		"broken groups":  `{"groups":{"super_admin":["kazw","sub-second"],"x":"not a list"}}`,
		"bootstrap only": `{}`,
		"unreadable":     `not json`,
	}
	for name, doc := range policies {
		st, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreatePolicyRevision(ctx, &domain.PolicyRevision{Revision: 1, PolicyJSON: doc, SHA256: "x", CreatedBy: "t"}); err != nil {
			t.Fatal(err)
		}
		var boot policy.Bootstrap
		if name == "bootstrap only" || name == "unreadable" {
			boot.SuperAdmins = []string{"kazw", "sub-second"}
		}
		snap, err := policy.Resolve(ctx, st, nil, boot)
		_ = st.Close()
		if err != nil {
			t.Fatal(err)
		}

		for who, c := range map[string]struct {
			id   auth.Identity
			want bool
		}{
			"person by username":  {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "oidc", Type: "user"}, true},
			"person by subject":   {auth.Identity{Subject: "sub-second", Username: "x", AuthMethod: "oidc", Type: "user"}, true},
			"unlisted person":     {auth.Identity{Subject: "s", Username: "bobby", AuthMethod: "oidc", Type: "user"}, false},
			"token group claim":   {auth.Identity{Subject: "s", Username: "bobby", Groups: []string{"super_admin"}, AuthMethod: "oidc", Type: "user"}, false},
			"oidc agent":          {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "oidc", Type: "agent"}, false},
			"oidc service":        {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "oidc", Type: "service"}, false},
			"unknown type":        {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "oidc"}, false},
			"client certificate":  {auth.Identity{Subject: "kazw", Username: "kazw", AuthMethod: "mtls", Type: "agent"}, false},
			"mislabelled cert":    {auth.Identity{Subject: "kazw", Username: "kazw", AuthMethod: "mtls", Type: "user"}, false},
			"unscoped api key":    {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "apikey", Type: "user"}, false},
			"scoped api key":      {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "apikey", Type: "user", Scopes: []string{"*"}}, false},
			"scoped person token": {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "oidc", Type: "user", Scopes: []string{"*"}}, false},
			"ssh":                 {auth.Identity{Subject: "s", Username: "kazw", AuthMethod: "ssh", Type: "user"}, false},
			"anonymous":           {auth.Identity{}, false},
		} {
			caller := policy.CallerOf(c.id)
			if got := snap.Policy.IsSuperAdmin(caller); got != c.want {
				t.Errorf("%s: %s: super admin = %v, want %v", name, who, got, c.want)
			}
			for capability := range policy.KnownCapabilities {
				if got := snap.Policy.Allows(caller, capability, "any/repo", "main"); got != c.want {
					t.Errorf("%s: %s: %s = %v, want %v", name, who, capability, got, c.want)
				}
			}
		}
	}
}

func TestCheckSuperAdmins(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for name, typ := range map[string]string{"kazw": "user", "bot": "agent", "ci": "service"} {
		if _, err := st.UpsertIdentity(ctx, "sub-"+name, name, name, typ); err != nil {
			t.Fatal(err)
		}
	}
	super := policy.Caller{Username: "kazw", Human: true}
	admin := policy.Caller{Username: "infra"}
	member := func(names ...string) func(*policy.Policy) {
		return func(p *policy.Policy) { p.Groups["super_admin"] = names }
	}
	drop := func(p *policy.Policy) { delete(p.Groups, "super_admin") }
	rule := func(p *policy.Policy) {
		p.Combine = append(p.Combine, policy.Rule{Repo: "*", Principals: []string{"group:super_admin"}, Capabilities: []string{"repo:read"}})
	}

	for name, c := range map[string]struct {
		caller policy.Caller
		old    []string
		change func(*policy.Policy)
		boot   []string
		want   error
	}{
		"admin ordinary change":       {admin, []string{"kazw"}, func(p *policy.Policy) { p.Groups["x"] = []string{"y"} }, nil, nil},
		"admin reorders members":      {admin, []string{"kazw", "ann"}, member("ann", "kazw"), nil, nil},
		"admin adds":                  {admin, []string{"kazw"}, member("kazw", "infra"), nil, policy.ErrSuperAdminRequired},
		"admin removes":               {admin, []string{"kazw", "ann"}, member("ann"), nil, policy.ErrSuperAdminRequired},
		"admin replaces":              {admin, []string{"kazw"}, member("infra"), nil, policy.ErrSuperAdminRequired},
		"admin deletes group":         {admin, []string{"kazw"}, drop, nil, policy.ErrSuperAdminRequired},
		"admin creates group":         {admin, nil, member(), nil, policy.ErrSuperAdminRequired},
		"admin adds rule for group":   {admin, []string{"kazw"}, rule, nil, policy.ErrSuperAdminRequired},
		"super without human proof":   {policy.Caller{Username: "kazw"}, []string{"kazw"}, member("kazw", "ann"), nil, policy.ErrSuperAdminRequired},
		"super adds person":           {super, []string{"kazw"}, member("kazw", "ann"), nil, nil},
		"super adds rule":             {super, []string{"kazw"}, rule, nil, nil},
		"super adds agent":            {super, []string{"kazw"}, member("kazw", "bot"), nil, policy.ErrInvalidSuperAdmins},
		"super adds agent by subject": {super, []string{"kazw"}, member("kazw", "sub-bot"), nil, policy.ErrInvalidSuperAdmins},
		"super adds service":          {super, []string{"kazw"}, member("kazw", "ci"), nil, policy.ErrInvalidSuperAdmins},
		"super adds wildcard":         {super, []string{"kazw"}, member("kazw", "*"), nil, policy.ErrInvalidSuperAdmins},
		"super adds group":            {super, []string{"kazw"}, member("kazw", "group:x"), nil, policy.ErrInvalidSuperAdmins},
		"super removes other":         {super, []string{"kazw", "ann"}, member("kazw"), nil, nil},
		"super removes last":          {super, []string{"kazw"}, member(), nil, policy.ErrInvalidSuperAdmins},
		"super deletes group":         {super, []string{"kazw"}, drop, nil, policy.ErrInvalidSuperAdmins},
		"super leaves only an agent":  {super, []string{"kazw", "bot"}, member("bot"), nil, policy.ErrInvalidSuperAdmins},
		"last with bootstrap":         {super, []string{"kazw"}, drop, []string{"kazw"}, nil},
		"last with agent bootstrap":   {super, []string{"kazw"}, drop, []string{"bot"}, policy.ErrInvalidSuperAdmins},
	} {
		base := &policy.Policy{Groups: map[string][]string{}}
		if c.old != nil {
			base.Groups["super_admin"] = c.old
		}
		next := base.Clone()
		c.change(next)
		err := policy.CheckSuperAdmins(ctx, st, base.WithBootstrap(policy.Bootstrap{Admins: []string{"infra"}, SuperAdmins: c.boot}), next, c.caller)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
}
