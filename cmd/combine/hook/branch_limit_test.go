package hook

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func TestPreReceiveBranchLimitCoversTags(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := domain.WithStoreContext(context.Background(), st)
	pol, err := policy.Parse([]byte(`{"combine":[
		{"repo":"app","principals":["limited"],"capabilities":["repo:write"],"branches":["feat/*"]},
		{"repo":"app","principals":["free"],"capabilities":["repo:write"]},
		{"repo":"app","principals":["star"],"capabilities":["repo:write"],"branches":["*"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	const limit = "limited to branches and do not cover tags"
	zero, a, b := strings.Repeat("0", 40), strings.Repeat("a", 40), strings.Repeat("b", 40)
	push := func(user string, args ...hooks.HookArg) (string, error) {
		t.Setenv("COMBINE_USERNAME", user)
		t.Setenv("COMBINE_AUTH_SUBJECT", user)
		t.Setenv("COMBINE_AUTH_SCOPES", "")
		var out bytes.Buffer
		err := enforcePreReceivePolicy(ctx, &config.Config{}, "app", args, &out)
		return out.String(), err
	}
	for name, sha := range map[string][2]string{"create": {zero, a}, "move": {a, b}, "delete": {a, zero}} {
		for _, ref := range []string{"refs/tags/v1", "refs/tags/feat/x", "refs/notes/commits"} {
			arg := hooks.HookArg{OldSha: sha[0], NewSha: sha[1], RefName: ref}
			if out, err := push("limited", arg); err == nil || !strings.Contains(out, limit) {
				t.Errorf("limited: %s %s = %v, %q", name, ref, err, out)
			}
			for _, user := range []string{"free", "star"} {
				if out, err := push(user, arg); err != nil {
					t.Errorf("%s: %s %s = %v, %q", user, name, ref, err, out)
				}
			}
			if out, err := push("nobody", arg); err == nil || strings.Contains(out, limit) {
				t.Errorf("nobody: %s %s = %v, %q", name, ref, err, out)
			}
		}
		feature := hooks.HookArg{OldSha: sha[0], NewSha: sha[1], RefName: "refs/heads/feat/x"}
		if out, err := push("limited", feature); err != nil {
			t.Errorf("limited: %s a feature branch = %v, %q", name, err, out)
		}
		// One refused ref refuses the push.
		if _, err := push("limited", feature, hooks.HookArg{OldSha: sha[0], NewSha: sha[1], RefName: "refs/tags/v1"}); err == nil {
			t.Errorf("limited: %s a tag beside a branch is allowed", name)
		}
	}
	if out, err := push("limited", hooks.HookArg{OldSha: a, NewSha: b, RefName: "refs/heads/master"}); err == nil || strings.Contains(out, limit) {
		t.Errorf("limited: master = %v, %q", err, out)
	}
}
