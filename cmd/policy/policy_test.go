package policy

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckWarnsAboutStrongTeamRights(t *testing.T) {
	file := filepath.Join(t.TempDir(), "policy.json")
	for principal, warns := range map[string]bool{"team:eng": true, "group:eng": false} {
		if err := os.WriteFile(file, []byte(`{"combine": [{"repo": "flow", "principals": ["`+principal+`"], "capabilities": ["pr:merge"]}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		cmd := NewCmd()
		cmd.SetArgs([]string{"check", file})
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		if err := cmd.Execute(); err != nil || !strings.Contains(stdout.String(), "policy OK") {
			t.Errorf("%s: %v\n%s", principal, err, &stdout)
		}
		if got := strings.Contains(stderr.String(), `warning: combine[0] gives team "eng" strong rights: pr:merge`); got != warns {
			t.Errorf("%s: warned = %t\n%s", principal, got, &stderr)
		}
	}
}
