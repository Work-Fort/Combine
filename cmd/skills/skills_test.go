package skills

import (
	"bytes"
	"strings"
	"testing"
)

func TestSkillsListAndShow(t *testing.T) {
	cmd := NewCmd()
	var listOut bytes.Buffer
	cmd.SetOut(&listOut)
	cmd.SetArgs([]string{"list"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("skills list: %v", err)
	}

	for _, expected := range []string{"combine-auth", "combine-cli", "combine-prs"} {
		if !strings.Contains(listOut.String(), expected) {
			t.Fatalf("skills list missing %q:\n%s", expected, listOut.String())
		}

		showCmd := NewCmd()
		var showOut bytes.Buffer
		showCmd.SetOut(&showOut)
		showCmd.SetArgs([]string{"show", expected})
		if err := showCmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("skills show %s: %v", expected, err)
		}
		if !strings.Contains(showOut.String(), "name: "+expected) {
			t.Fatalf("skills show %s missing frontmatter name:\n%s", expected, showOut.String())
		}
	}

	errCmd := NewCmd()
	errCmd.SetArgs([]string{"show", "does-not-exist"})
	if err := errCmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "available:") {
		t.Fatalf("expected unknown skill error listing available skills, got %v", err)
	}
}
