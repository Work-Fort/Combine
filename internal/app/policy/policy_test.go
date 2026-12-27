package policy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/infra/policyfile"
)

const samplePolicyHuJSON = `{
  // Shared sibling service sections must be ignored.
  "hive": [{"team": "*", "principals": ["group:admin"], "capabilities": ["*"]}],
  "channels": {"general": {"read": ["*"]}},
  "groups": {
    "admin": ["alice"],
    "agent-build": ["agent-alpha"],
  },
  "combine": [
    {"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
    {
      "repo": "workfort/*",
      "principals": ["group:agent-build"],
      "capabilities": ["repo:read", "repo:write", "pr:read", "pr:write", "issue:read", "issue:write"],
      "branches": ["agent/*", "feat/*", "fix/*"],
    },
    {
      "repo": "docs/*",
      "principals": ["bob"],
      "capabilities": ["repo:read", "repo:write"],
    },
  ],
}`

func TestParseAndEvaluate(t *testing.T) {
	pol, err := Parse([]byte(samplePolicyHuJSON))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if !pol.Can(Caller{Subject: "sub-1", Username: "alice"}, "repo:admin", "workfort/combine", "") {
		t.Error("admin should be allowed repo:admin")
	}
	if !pol.Can(Caller{Username: "agent-alpha"}, "repo:write", "workfort/combine", "feat/oidc") {
		t.Error("agent-alpha should be allowed repo:write on feat/oidc")
	}
	if pol.Can(Caller{Username: "agent-alpha"}, "repo:write", "workfort/combine", "master") {
		t.Error("agent-alpha should be denied repo:write on master")
	}
	if !pol.Can(Caller{Username: "agent-alpha"}, "repo:write", "workfort/combine", "") {
		t.Error("agent-alpha should pass repo-level / tag check (branch == \"\")")
	}
	if !pol.Can(Caller{Username: "bob"}, "repo:write", "docs/handbook", "main") {
		t.Error("omitted branches should allow any branch")
	}
	if pol.Can(Caller{Username: "unknown"}, "repo:read", "workfort/combine", "") {
		t.Error("unlisted caller should be denied")
	}
	if pol.Can(Caller{Username: "alice"}, "unknown:cap", "workfort/combine", "") {
		t.Error("unknown capability should be denied")
	}

	// Scope narrowing.
	if pol.Allows(Caller{Username: "alice", Scopes: []string{"repo:read"}}, "repo:write", "workfort/combine", "main") {
		t.Error("scoped token repo:read should deny repo:write even for admin")
	}
	if !pol.Allows(Caller{Username: "alice", Scopes: []string{"repo:read"}}, "repo:read", "workfort/combine", "") {
		t.Error("scoped token repo:read should allow repo:read")
	}
}

func TestParseValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"unknown combine field", `{"combine": [{"repo": "*", "principals": ["*"], "capabilities": ["*"], "extra": true}]}`},
		{"unknown capability", `{"combine": [{"repo": "*", "principals": ["*"], "capabilities": ["repo:nuke"]}]}`},
		{"empty repo", `{"combine": [{"repo": "", "principals": ["*"], "capabilities": ["*"]}]}`},
		{"empty principals", `{"combine": [{"repo": "*", "principals": [], "capabilities": ["*"]}]}`},
		{"empty branch", `{"combine": [{"repo": "*", "principals": ["*"], "capabilities": ["*"], "branches": [""]}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.body)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRunTests(t *testing.T) {
	pol, err := Parse([]byte(samplePolicyHuJSON))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	testsHuJSON := `{
	  // Policy assertions
	  "tests": [
	    {"name": "admin wildcard", "username": "alice", "repo": "workfort/combine", "capability": "repo:admin", "expect": "allow"},
	    {"name": "agent push feat", "username": "agent-alpha", "repo": "workfort/combine", "branch": "feat/oidc", "capability": "repo:write", "expect": "allow"},
	    {"name": "agent push master denied", "username": "agent-alpha", "repo": "workfort/combine", "branch": "master", "capability": "repo:write", "expect": "deny"},
	    {"name": "unknown denied", "username": "mallory", "repo": "workfort/combine", "capability": "repo:read", "expect": "deny"},
	  ],
	}`
	results, err := RunTests(pol, []byte(testsHuJSON))
	if err != nil {
		t.Fatalf("RunTests: %v", err)
	}
	for _, r := range results {
		if !r.Passed {
			t.Errorf("test %q failed: got=%s want=%s", r.Name, r.Got, r.Want)
		}
	}
}

func TestReloader_AtomicRenameAndInvalidFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(path, []byte(`{"combine": [{"repo": "*", "principals": ["alice"], "capabilities": ["repo:read"]}]}`), 0o644); err != nil {
		t.Fatalf("write initial policy: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rel, err := NewReloader(ctx, watchPolicyFile(t, path, 20*time.Millisecond))
	if err != nil {
		t.Fatalf("NewReloader: %v", err)
	}
	defer rel.Close()

	if !rel.Current().Can(Caller{Username: "alice"}, "repo:read", "r1", "") {
		t.Fatal("expected initial policy to allow alice repo:read")
	}

	// Write invalid policy via atomic rename; previous policy must stay active.
	tmpBad := filepath.Join(dir, ".tmp-bad")
	if err := os.WriteFile(tmpBad, []byte(`{invalid`), 0o644); err != nil {
		t.Fatalf("write tmpBad: %v", err)
	}
	if err := os.Rename(tmpBad, path); err != nil {
		t.Fatalf("rename bad: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if !rel.Current().Can(Caller{Username: "alice"}, "repo:read", "r1", "") {
		t.Fatal("expected previous policy to remain active after invalid reload")
	}

	// Atomic rename with valid updated policy allowing bob.
	tmpGood := filepath.Join(dir, ".tmp-good")
	if err := os.WriteFile(tmpGood, []byte(`{"combine": [{"repo": "*", "principals": ["bob"], "capabilities": ["repo:write"]}]}`), 0o644); err != nil {
		t.Fatalf("write tmpGood: %v", err)
	}
	if err := os.Rename(tmpGood, path); err != nil {
		t.Fatalf("rename good: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rel.Current().Can(Caller{Username: "bob"}, "repo:write", "r1", "") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !rel.Current().Can(Caller{Username: "bob"}, "repo:write", "r1", "") {
		t.Fatal("expected policy reload to allow bob repo:write")
	}
	if rel.Current().Can(Caller{Username: "alice"}, "repo:read", "r1", "") {
		t.Fatal("expected reloaded policy to deny alice")
	}
}

func watchPolicyFile(t *testing.T, path string, debounce time.Duration) *policyfile.File {
	t.Helper()
	file, err := policyfile.Watch(path, debounce)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	return file
}
