package cmd

import (
	"bytes"
	"testing"

	"github.com/spf13/cobra"
)

func TestRefuseUnknownSubcommandsSkipsHooksForBareGroup(t *testing.T) {
	hookRuns := 0
	root := &cobra.Command{Use: "root", SilenceUsage: true, RunE: func(*cobra.Command, []string) error { return nil }}
	group := &cobra.Command{
		Use: "group",
		PersistentPreRunE: func(*cobra.Command, []string) error {
			hookRuns++
			return nil
		},
	}
	leafRuns := 0
	leaf := &cobra.Command{Use: "leaf", RunE: func(*cobra.Command, []string) error { leafRuns++; return nil }}
	group.AddCommand(leaf)
	root.AddCommand(group)

	RefuseUnknownSubcommands(root)
	RefuseUnknownSubcommands(root) // idempotent: hooks are wrapped once

	run := func(args ...string) error {
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(args)
		return root.Execute()
	}

	if err := run("group"); err != nil {
		t.Fatalf("bare group: %v", err)
	}
	if hookRuns != 0 {
		t.Errorf("bare group ran the persistent hook %d times", hookRuns)
	}
	if err := run("group", "nosuch"); err == nil {
		t.Error("unknown subcommand: expected an error")
	}
	if hookRuns != 0 {
		t.Errorf("unknown subcommand ran the persistent hook %d times", hookRuns)
	}
	if err := run("group", "leaf"); err != nil {
		t.Fatalf("leaf: %v", err)
	}
	if hookRuns != 1 || leafRuns != 1 {
		t.Errorf("leaf: hook ran %d times, leaf ran %d times; want 1 and 1", hookRuns, leafRuns)
	}
}
