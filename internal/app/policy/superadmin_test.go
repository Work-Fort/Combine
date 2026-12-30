package policy_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func TestSuperAdminEvaluation(t *testing.T) {
	ctx := context.Background()
	const listed = `"groups":{"super_admin":["sub-kazw","sub-second"]}`
	policies := map[string]string{
		"no rules":       `{` + listed + `}`,
		"denying rules":  `{` + listed + `,"combine":[{"repo":"other","principals":["bob"],"capabilities":["repo:read"]}]}`,
		"broken rules":   `{` + listed + `,"combine":[{"repo":"*","principals":["bob"],"capabilities":["from:the-future"]}]}`,
		"broken groups":  `{"groups":{"super_admin":["sub-kazw","sub-second"],"x":"not a list"}}`,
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
			boot.SuperAdmins = []string{"sub-kazw", "sub-second"}
		}
		snap, err := policy.Resolve(ctx, st, nil, boot)
		_ = st.Close()
		if err != nil {
			t.Fatal(err)
		}

		for who, c := range map[string]struct {
			id   domain.Caller
			want bool
		}{
			"person by subject":   {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "oidc", Type: "user"}, true},
			"borrowed username":   {domain.Caller{Subject: "s", Username: "sub-kazw", AuthMethod: "oidc", Type: "user"}, false},
			"assigned username":   {domain.Caller{Subject: "s", Username: "sub-kazw", AuthMethod: "oidc", Type: "user", NameTrust: domain.NameVouched}, false},
			"renamed person":      {domain.Caller{Subject: "sub-second", Username: "x", AuthMethod: "oidc", Type: "user"}, true},
			"unlisted person":     {domain.Caller{Subject: "s", Username: "bobby", AuthMethod: "oidc", Type: "user"}, false},
			"token group claim":   {domain.Caller{Subject: "s", Username: "bobby", Groups: []string{"super_admin"}, AuthMethod: "oidc", Type: "user"}, false},
			"oidc agent":          {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "oidc", Type: "agent"}, false},
			"oidc service":        {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "oidc", Type: "service"}, false},
			"unknown type":        {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "oidc"}, false},
			"client certificate":  {domain.Caller{Subject: "sub-kazw", Username: "sub-kazw", AuthMethod: "mtls", Type: "agent"}, false},
			"mislabelled cert":    {domain.Caller{Subject: "sub-kazw", Username: "sub-kazw", AuthMethod: "mtls", Type: "user"}, false},
			"unscoped api key":    {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "apikey", Type: "user"}, false},
			"scoped api key":      {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "apikey", Type: "user", Scopes: []string{"*"}}, false},
			"scoped person token": {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "oidc", Type: "user", Scopes: []string{"*"}}, false},
			"ssh":                 {domain.Caller{Subject: "sub-kazw", Username: "kazw", AuthMethod: "ssh", Type: "user"}, false},
			"anonymous":           {domain.Caller{}, false},
		} {
			caller := policy.CallerOf(c.id)
			if got := snap.Policy.IsSuperAdmin(caller); got != c.want {
				t.Errorf("%s: %s: super admin = %v, want %v", name, who, got, c.want)
			}
			for capability := range policy.KnownCapabilities {
				// Even super admins cannot act for someone else, or transfer revisions
				// without a rule that says so.
				want := c.want && capability != policy.CapActForUser && capability != policy.CapBundleUploadForOwner && !strings.HasPrefix(capability, "delegate:") && !strings.HasPrefix(capability, "revision_transfer:")
				if got := snap.Policy.Allows(caller, capability, "any/repo", "main"); got != want {
					t.Errorf("%s: %s: %s = %v, want %v", name, who, capability, got, want)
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
	for name, typ := range map[string]string{"kazw": "user", "bot": "agent", "old": "service"} {
		if _, err := st.UpsertIdentity(ctx, "sub-"+name, name, name, typ); err != nil {
			t.Fatal(err)
		}
	}
	// Services that Combine creates have their name as their ID.
	if _, err := st.UpsertIdentity(ctx, "ci", "ci", "ci", "service"); err != nil {
		t.Fatal(err)
	}
	super := policy.Caller{Subject: "sub-kazw", Username: "kazw", Human: true}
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
		"admin ordinary change":       {admin, []string{"sub-kazw"}, func(p *policy.Policy) { p.Groups["x"] = []string{"y"} }, nil, nil},
		"admin reorders members":      {admin, []string{"sub-kazw", "ann"}, member("ann", "sub-kazw"), nil, nil},
		"admin adds":                  {admin, []string{"sub-kazw"}, member("sub-kazw", "infra"), nil, policy.ErrSuperAdminRequired},
		"admin removes":               {admin, []string{"sub-kazw", "ann"}, member("ann"), nil, policy.ErrSuperAdminRequired},
		"admin replaces":              {admin, []string{"sub-kazw"}, member("infra"), nil, policy.ErrSuperAdminRequired},
		"admin deletes group":         {admin, []string{"sub-kazw"}, drop, nil, policy.ErrSuperAdminRequired},
		"admin creates group":         {admin, nil, member(), nil, policy.ErrSuperAdminRequired},
		"admin adds rule for group":   {admin, []string{"sub-kazw"}, rule, nil, policy.ErrSuperAdminRequired},
		"super without human proof":   {policy.Caller{Subject: "sub-kazw", Username: "kazw"}, []string{"sub-kazw"}, member("sub-kazw", "ann"), nil, policy.ErrSuperAdminRequired},
		"super adds person":           {super, []string{"sub-kazw"}, member("sub-kazw", "ann"), nil, nil},
		"super adds rule":             {super, []string{"sub-kazw"}, rule, nil, nil},
		"super adds agent":            {super, []string{"sub-kazw"}, member("sub-kazw", "bot"), nil, policy.ErrInvalidSuperAdmins},
		"super adds agent by subject": {super, []string{"sub-kazw"}, member("sub-kazw", "sub-bot"), nil, policy.ErrInvalidSuperAdmins},
		"super adds service":          {super, []string{"sub-kazw"}, member("sub-kazw", "ci"), nil, policy.ErrInvalidSuperAdmins},
		"super adds wildcard":         {super, []string{"sub-kazw"}, member("sub-kazw", "*"), nil, policy.ErrInvalidSuperAdmins},
		"super adds group":            {super, []string{"sub-kazw"}, member("sub-kazw", "group:x"), nil, policy.ErrInvalidSuperAdmins},
		"super adds old service row":  {super, []string{"sub-kazw"}, member("sub-kazw", "sub-old"), nil, nil},
		"super adds a username":       {super, []string{"sub-kazw"}, member("sub-kazw", "old"), nil, nil},
		"super leaves a username":     {super, []string{"sub-kazw"}, member("kazw"), nil, policy.ErrInvalidSuperAdmins},
		"super leaves old service":    {super, []string{"sub-kazw"}, member("sub-old"), nil, nil},
		"last with username boot":     {super, []string{"sub-kazw"}, drop, []string{"kazw"}, policy.ErrInvalidSuperAdmins},
		"listed by username only":     {super, []string{"kazw"}, member("kazw", "ann"), nil, policy.ErrSuperAdminRequired},
		"super removes other":         {super, []string{"sub-kazw", "ann"}, member("sub-kazw"), nil, nil},
		"super removes last":          {super, []string{"sub-kazw"}, member(), nil, policy.ErrInvalidSuperAdmins},
		"super deletes group":         {super, []string{"sub-kazw"}, drop, nil, policy.ErrInvalidSuperAdmins},
		"super leaves only an agent":  {super, []string{"sub-kazw", "bot"}, member("bot"), nil, policy.ErrInvalidSuperAdmins},
		"last with bootstrap":         {super, []string{"sub-kazw"}, drop, []string{"sub-kazw"}, nil},
		"last with agent bootstrap":   {super, []string{"sub-kazw"}, drop, []string{"bot"}, policy.ErrInvalidSuperAdmins},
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

func TestSuperAdminWarnings(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for sub, typ := range map[string]string{"sub-kazw": "user", "sub-old": "service", "bot": "agent"} {
		if _, err := st.UpsertIdentity(ctx, sub, strings.TrimPrefix(sub, "sub-"), "", typ); err != nil {
			t.Fatal(err)
		}
	}
	p := mustParse(t, `{"groups":{"super_admin":["old","sub-old","new"]}}`).WithBootstrap(policy.Bootstrap{SuperAdmins: []string{"kazw", "sub-kazw"}})
	warnings, unknown, err := p.SuperAdminWarnings(ctx, st)
	if err != nil || len(warnings) != 2 || !slices.Equal(unknown, []string{"new"}) {
		t.Fatalf("got %q, %q, %v", warnings, unknown, err)
	}
	for i, want := range [][]string{{"--bootstrap-super-admin", `"kazw"`, `"sub-kazw"`}, {`"super_admin"`, `"old"`, `"sub-old"`}} {
		for _, s := range want {
			if !strings.Contains(warnings[i], s) {
				t.Errorf("warning %q lacks %s", warnings[i], s)
			}
		}
	}
}
