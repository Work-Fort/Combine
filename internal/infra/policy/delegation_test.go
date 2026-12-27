package policy_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func delegateRule(principal, capability, team string) string {
	return fmt.Sprintf(`{"principals": [%q], "grants": [{"permission": "combine:%s", "scope": {"team": %q}}]}`, principal, capability, team)
}

// Only a grant that names the service, the operation and the team lets it act for
// others.
func TestMayDelegate(t *testing.T) {
	const preview, create = policy.CapDelegateRepoPreview, policy.CapDelegateRepoCreate
	teams := teamsAged(time.Minute, team("a", agent("flow"), person("sub-1")), team("b"))
	renamed := mtls("other")
	renamed.Username = "flow"
	limited := mtls("flow")
	limited.Scopes = []string{"repo:read"}
	for name, c := range map[string]struct {
		rule       string
		who        auth.Identity
		capability string
		team       string
		want       bool
	}{
		"named":            {delegateRule("flow", preview, "tm_a"), mtls("flow"), preview, "tm_a", true},
		"other operation":  {delegateRule("flow", preview, "tm_a"), mtls("flow"), create, "tm_a", false},
		"other team":       {delegateRule("flow", preview, "tm_a"), mtls("flow"), preview, "tm_b", false},
		"other service":    {delegateRule("flow", preview, "tm_a"), mtls("other"), preview, "tm_a", false},
		"picked name":      {delegateRule("flow", preview, "tm_a"), renamed, preview, "tm_a", false},
		"limited key":      {delegateRule("flow", preview, "tm_a"), limited, preview, "tm_a", false},
		"person":           {delegateRule("sub-1", preview, "tm_a"), oidc("sub-1", "x"), preview, "tm_a", false},
		"star":             {`{"repo": "*", "principals": ["flow"], "capabilities": ["*"]}`, mtls("flow"), preview, "tm_a", false},
		"act for user":     {`{"repo": "*", "principals": ["flow"], "capabilities": ["bundle:act-for-user"]}`, mtls("flow"), preview, "tm_a", false},
		"other capability": {delegateRule("flow", preview, "tm_a"), mtls("flow"), "bundle:act-for-user", "tm_a", false},
	} {
		t.Run(name, func(t *testing.T) {
			p := mustParse(t, `{"combine": [`+c.rule+`]}`).WithTeams(teams)
			if got := p.MayDelegate(policy.CallerOf(c.who), c.capability, c.team); got != c.want {
				t.Errorf("MayDelegate = %t, want %t", got, c.want)
			}
		})
	}

	admin := mustParse(t, `{"groups": {"super_admin": ["sub-1", "flow"], "admin": ["flow"]}, "combine": [
		{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]}]}`).WithTeams(teams)
	for _, id := range []auth.Identity{mtls("flow"), oidc("sub-1", "x")} {
		if admin.MayDelegate(policy.CallerOf(id), create, "tm_a") {
			t.Errorf("%s: admin status let it act for others", id.Subject)
		}
	}
	if (*policy.Policy)(nil).MayDelegate(policy.CallerOf(mtls("flow")), create, "tm_a") {
		t.Error("no policy let a service act for others")
	}
}

func TestDelegationGrantsMustBeExact(t *testing.T) {
	const c = policy.CapDelegateRepoCreate
	for name, doc := range map[string]string{
		"everyone":         `{"combine": [` + delegateRule("*", c, "tm_a") + `]}`,
		"name pattern":     `{"combine": [` + delegateRule("flow*", c, "tm_a") + `]}`,
		"group":            `{"groups": {"g": ["flow"]}, "combine": [` + delegateRule("group:g", c, "tm_a") + `]}`,
		"Hive team":        `{"combine": [` + delegateRule("team:a", c, "tm_a") + `]}`,
		"every team":       `{"combine": [` + delegateRule("flow", c, "*") + `]}`,
		"team pattern":     `{"combine": [` + delegateRule("flow", c, "tm_*") + `]}`,
		"no team":          `{"combine": [{"principals": ["flow"], "grants": [{"permission": "combine:` + c + `"}]}]}`,
		"repository rule":  `{"combine": [{"repo": "*", "principals": ["flow"], "capabilities": ["` + c + `"]}]}`,
		"unknown sibling":  `{"combine": [` + delegateRule("flow", "delegate:everything", "tm_a") + `]}`,
		"operation prefix": `{"combine": [` + delegateRule("flow", "delegate:*", "tm_a") + `]}`,
	} {
		_, err := policy.Parse([]byte(doc))
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "invalid character") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
