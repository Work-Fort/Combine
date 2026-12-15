package hook

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// The hook runs in its own process, so it must apply the stale limit itself.
func TestPreReceiveTeamGrants(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := domain.WithStoreContext(context.Background(), st)
	pol, err := policy.Parse([]byte(`{"combine":[
		{"repo":"app","principals":["team:eng"],"capabilities":["repo:write"]},
		{"repo":"app","principals":["direct","local-worker-*"],"capabilities":["repo:write"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	teams := []domain.Team{{ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: "agent", ID: "bot"}, Username: "bot"}}}}

	for name, c := range map[string]struct {
		age            time.Duration
		url            string
		user, kind, id string
		groups         string
		want           bool
	}{
		"member":              {time.Minute, "https://hive.example", "bot", "agent", "bot", "", true},
		"stale":               {25 * time.Hour, "https://hive.example", "bot", "agent", "bot", "", false},
		"hive not configured": {time.Minute, "", "bot", "agent", "bot", "", false},
		"other kind":          {time.Minute, "https://hive.example", "bot", "user", "bot", "", false},
		"no proof":            {time.Minute, "https://hive.example", "bot", "", "", "", false},
		"claimed group":       {time.Minute, "https://hive.example", "eve", "user", "eve", "team:eng,eng", false},
		"wildcard":            {time.Minute, "", "local-worker-1", "", "", "", true},
		"wildcard prefix":     {time.Minute, "", "local-worker-", "", "", "", false},
		"direct while stale":  {25 * time.Hour, "https://hive.example", "direct", "agent", "direct", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := st.ReplaceTeamDirectory(ctx, "e", teams, time.Now().Add(-c.age)); err != nil {
				t.Fatal(err)
			}
			t.Setenv("COMBINE_USERNAME", c.user)
			t.Setenv("COMBINE_AUTH_SUBJECT", c.user)
			t.Setenv("COMBINE_AUTH_GROUPS", c.groups)
			t.Setenv("COMBINE_AUTH_SCOPES", "")
			t.Setenv("COMBINE_AUTH_HUMAN", "")
			t.Setenv("COMBINE_AUTH_PRINCIPAL_KIND", c.kind)
			t.Setenv("COMBINE_AUTH_PRINCIPAL_ID", c.id)
			cfg := &config.Config{Hive: config.HiveConfig{URL: c.url}}
			err := enforcePreReceivePolicy(ctx, cfg, "app", []hooks.HookArg{{RefName: "refs/heads/main"}}, io.Discard)
			if (err == nil) != c.want {
				t.Errorf("push: %v, want allowed = %v", err, c.want)
			}
		})
	}
}

// The hook must judge a username as the server did.
func TestPreReceiveNameTrust(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := domain.WithStoreContext(context.Background(), st)
	pol, err := policy.Parse([]byte(`{"groups":{"super_admin":["boss"]},"combine":[{"repo":"app","principals":["named","local-worker-*"],"capabilities":["repo:write"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		subject, user, trust, human string
		want                        bool
	}{
		{"s", "named", "", "", true},
		{"s", "named", "vouched", "", true},
		{"s", "named", "foreign", "", false},
		{"s", "local-worker-1", "", "", false},
		{"s", "local-worker-1", "bogus", "", false},
		{"s", "local-worker-1", "vouched", "", true},
		{"local-worker-1", "local-worker-1", "", "", true},
		{"s", "boss", "vouched", "true", false},
		{"boss", "s", "", "true", true},
		{"boss", "s", "", "", false},
	} {
		t.Setenv("COMBINE_USERNAME", c.user)
		t.Setenv("COMBINE_AUTH_SUBJECT", c.subject)
		t.Setenv("COMBINE_AUTH_NAME_TRUST", c.trust)
		t.Setenv("COMBINE_AUTH_HUMAN", c.human)
		err := enforcePreReceivePolicy(ctx, &config.Config{}, "app", []hooks.HookArg{{RefName: "refs/heads/main"}}, io.Discard)
		if (err == nil) != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
