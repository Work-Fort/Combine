package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
)

// commandGroups returns the path (without the root name) of every command
// with subcommands in the combine command tree.
func commandGroups(root *cobra.Command) [][]string {
	var groups [][]string
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		if c.HasSubCommands() {
			groups = append(groups, append([]string(nil), path...))
		}
		for _, sub := range c.Commands() {
			walk(sub, append(path, sub.Name()))
		}
	}
	walk(root, nil)
	return groups
}

func execute(t *testing.T, root *cobra.Command, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	t.Cleanup(func() {
		root.SetOut(nil)
		root.SetErr(nil)
		root.SetArgs(nil)
	})
	err := root.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}

func TestCommandGroupsRefuseUnknownSubcommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir+"/config")
	t.Setenv("XDG_STATE_HOME", dir+"/state")
	t.Setenv("COMBINE_DATA_PATH", dir+"/data")

	root := cmd.RootCmd()
	cmd.RefuseUnknownSubcommands(root)

	groups := commandGroups(root)
	// The groups named in the bug report must be among those walked.
	want := map[string]bool{
		"admin": false, "policy": false, "repos": false, "prs": false,
		"issues": false, "reviews": false, "settings": false, "skills": false,
	}
	nested := 0
	for _, g := range groups {
		if len(g) == 1 {
			if _, ok := want[g[0]]; ok {
				want[g[0]] = true
			}
		}
		if len(g) > 1 {
			nested++
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("command group %q not found in the command tree", name)
		}
	}
	if nested == 0 {
		t.Error("expected nested command groups in the command tree")
	}

	for _, g := range groups {
		path := "combine " + strings.Join(g, " ")
		t.Run(strings.TrimSpace(path)+"/unknown", func(t *testing.T) {
			stdout, stderr, err := execute(t, root, append(g, "nosuch")...)
			if err == nil {
				t.Fatalf("%s nosuch: expected an error, got none (stdout %q)", path, stdout)
			}
			if !strings.Contains(err.Error(), `"nosuch"`) {
				t.Errorf("error %q does not name the unknown subcommand", err)
			}
			if !strings.Contains(stderr, "nosuch") {
				t.Errorf("stderr %q does not name the unknown subcommand", stderr)
			}
			if strings.Contains(stdout, "Available Commands") {
				t.Errorf("help printed on stdout for an unknown subcommand: %q", stdout)
			}
		})
		if len(g) == 0 {
			// The bare root command loads its config before printing help;
			// it is covered by the unknown-subcommand case above.
			continue
		}
		t.Run(path+"/bare", func(t *testing.T) {
			stdout, stderr, err := execute(t, root, g...)
			if err != nil {
				t.Fatalf("%s: expected help and no error, got %v (stderr %q)", path, err, stderr)
			}
			if !strings.Contains(stdout, "Available Commands") {
				t.Errorf("%s: help not printed on stdout: %q", path, stdout)
			}
		})
	}
}
