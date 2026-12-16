package cmd

import (
	"github.com/spf13/cobra"
)

const (
	// helpOnlyGroupAnnotation marks a command group that has no action of its
	// own: without arguments it prints its help.
	helpOnlyGroupAnnotation = "combine.help-only-group"
	// groupsGuardedAnnotation marks a tree whose groups already refuse
	// unknown subcommands, so the walk runs once per tree.
	groupsGuardedAnnotation = "combine.groups-guarded"
)

// RefuseUnknownSubcommands walks the command tree under root and makes every
// command group (a command with subcommands and no action of its own) refuse
// an unknown subcommand: it returns an error naming it, so the process exits
// non-zero. A group called without arguments still prints its help and
// succeeds, without running the persistent pre-run hooks (such as opening the
// backend) that its subcommands need.
//
// Cobra otherwise prints a group's help and exits 0 for any argument it does
// not recognise. Call this once the tree is complete; Execute does.
func RefuseUnknownSubcommands(root *cobra.Command) {
	if root.Annotations[groupsGuardedAnnotation] == "true" {
		return
	}
	annotate(root, groupsGuardedAnnotation)

	walk(root, func(c *cobra.Command) {
		if c.HasSubCommands() && !c.Runnable() {
			annotate(c, helpOnlyGroupAnnotation)
			if c.Args == nil {
				c.Args = cobra.NoArgs
			}
			c.RunE = func(c *cobra.Command, _ []string) error {
				return c.Help()
			}
		}
	})

	// Persistent hooks prepare the subcommands' work (config, backend). A
	// group that only prints its help must not depend on them.
	walk(root, skipHooksForHelpOnlyGroups)
}

func skipHooksForHelpOnlyGroups(c *cobra.Command) {
	if pre := c.PersistentPreRunE; pre != nil {
		c.PersistentPreRunE = func(cc *cobra.Command, args []string) error {
			if isHelpOnlyGroup(cc) {
				return nil
			}
			return pre(cc, args)
		}
	}
	if pre := c.PersistentPreRun; pre != nil {
		c.PersistentPreRun = func(cc *cobra.Command, args []string) {
			if !isHelpOnlyGroup(cc) {
				pre(cc, args)
			}
		}
	}
	if post := c.PersistentPostRunE; post != nil {
		c.PersistentPostRunE = func(cc *cobra.Command, args []string) error {
			if isHelpOnlyGroup(cc) {
				return nil
			}
			return post(cc, args)
		}
	}
	if post := c.PersistentPostRun; post != nil {
		c.PersistentPostRun = func(cc *cobra.Command, args []string) {
			if !isHelpOnlyGroup(cc) {
				post(cc, args)
			}
		}
	}
}

func isHelpOnlyGroup(c *cobra.Command) bool {
	return c.Annotations[helpOnlyGroupAnnotation] == "true"
}

func annotate(c *cobra.Command, key string) {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[key] = "true"
}

func walk(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)
	for _, sub := range c.Commands() {
		walk(sub, fn)
	}
}
