package policy

import "testing"

func TestActForPlayerMustBeNamed(t *testing.T) {
	pol, err := Parse([]byte(`{
		"groups": {"super_admin": ["sub-super"]},
		"combine": [
			{"repo": "*", "principals": ["pylon"], "capabilities": ["arcade:act-for-player"]},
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
		{Caller{Username: "pylon"}, true},
		{Caller{Username: "pylon", Scopes: []string{"repo:read"}}, false},
		{Caller{Username: "admin"}, false},
		{Caller{Username: "root"}, false},
		{Caller{Subject: "sub-super", Human: true}, false},
	} {
		if got := pol.Allows(c.caller, CapActForPlayer, "", ""); got != c.want {
			t.Errorf("%+v = %t, want %t", c.caller, got, c.want)
		}
	}
	if _, err := Parse([]byte(`{"combine": [{"repo": "prj_1/*", "principals": ["pylon"], "capabilities": ["arcade:act-for-player"]}]}`)); err == nil {
		t.Error("accepted for some repositories only")
	}
}
