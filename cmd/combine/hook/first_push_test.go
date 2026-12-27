package hook

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

type anyoneMayStart struct{}

func (anyoneMayStart) MayStartRepo(context.Context, domain.Caller, string, string) bool { return true }

// Only the server's own proof that a person pushes allows the first push. The
// creator's principal, which an SSH key has too, does not.
func TestPreReceiveFirstPush(t *testing.T) {
	const issuer = "https://id.example.test"
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := domain.WithStoreContext(t.Context(), st)
	pol, err := policy.Parse([]byte(`{"combine": [{"repo": "*", "principals": ["person-1"], "capabilities": ["repo:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	repo := &domain.Repo{Name: "app", ProjectID: "prj_1"}
	if err := errors.Join(st.CreateRepo(ctx, repo),
		st.SetRepoOrigin(ctx, repo.ID, domain.RepoOrigin{Issuer: issuer, Subject: "person-1", Run: "r"})); err != nil {
		t.Fatal(err)
	}
	ctx = provisioning.WithPushes(ctx, provisioning.NewPushes(st, nil, anyoneMayStart{}, issuer))
	branch := []hooks.HookArg{{RefName: "refs/heads/trunk", OldSha: strings.Repeat("0", 40), NewSha: strings.Repeat("a", 40)}}

	for name, c := range map[string]struct {
		subject, kind, person, agent, human string
		first, told                         bool
	}{
		"signed in":                 {"person-1", domain.PrincipalUser, "true", "", "true", true, false},
		"SSH key":                   {"person-1", domain.PrincipalUser, "", "", "false", false, true},
		"only the policy's marker":  {"person-1", domain.PrincipalUser, "", "", "true", false, true},
		"both markers":              {"person-1", domain.PrincipalUser, "true", "lead", "true", false, true},
		"another person":            {"person-2", domain.PrincipalUser, "true", "", "true", false, false},
		"another person's SSH key":  {"person-2", domain.PrincipalUser, "", "", "false", false, false},
		"an agent with that ID":     {"person-1", domain.PrincipalAgent, "", "person-1", "false", false, false},
		"an agent marked as person": {"person-1", domain.PrincipalAgent, "true", "", "true", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range map[string]string{
				domain.PushRepoIDEnv: strconv.FormatInt(repo.ID, 10), domain.HookPersonEnv: c.person, domain.HookAgentEnv: c.agent,
				"COMBINE_USERNAME": c.subject, "COMBINE_AUTH_SUBJECT": c.subject, "COMBINE_AUTH_HUMAN": c.human,
				"COMBINE_AUTH_SCOPES": "", "COMBINE_AUTH_GROUPS": "", "COMBINE_AUTH_NAME_TRUST": "",
				"COMBINE_AUTH_PRINCIPAL_KIND": c.kind, "COMBINE_AUTH_PRINCIPAL_ID": c.subject,
			} {
				t.Setenv(k, v)
			}
			var out bytes.Buffer
			first, err := checkPreReceivePolicy(ctx, &config.Config{}, "app", branch, &out)
			if first != c.first || (err == nil) != c.first {
				t.Errorf("first = %t, %v", first, err)
			}
			if told := strings.Contains(out.String(), "over HTTPS with your OIDC token"); told != c.told {
				t.Errorf("the pusher is told %q", &out)
			}
		})
	}
}
