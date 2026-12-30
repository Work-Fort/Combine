package main

import (
	"fmt"

	mcobra "github.com/muesli/mango-cobra"
	"github.com/muesli/roff"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/cmd/cli"
	"github.com/Work-Fort/Combine/cmd/combine/admin"
	"github.com/Work-Fort/Combine/cmd/combine/hook"
	"github.com/Work-Fort/Combine/cmd/mcpbridge"
	policycmd "github.com/Work-Fort/Combine/cmd/policy"
	"github.com/Work-Fort/Combine/cmd/skills"

	"github.com/spf13/cobra"
)

func init() {
	rootCmd := cmd.RootCmd()

	manCmd := &cobra.Command{
		Use:    "man",
		Short:  "Generate man pages",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			manPage, err := mcobra.NewManPage(1, rootCmd)
			if err != nil {
				return err
			}
			manPage = manPage.WithSection("Copyright", "(C) 2026 WorkFort — Licensed under Apache License 2.0 (see LICENSE.md).\n"+
				"Forked from Soft Serve, (C) 2021-2023 Charmbracelet, Inc. (MIT License, see NOTICE).")
			fmt.Println(manPage.Build(roff.NewDocument()))
			return nil
		},
	}

	rootCmd.AddCommand(
		manCmd,
		hook.Command,
		admin.Command,
		cli.NewWhoamiCmd(),
		cli.NewSettingsCmd(),
		cli.NewBundlesCmd(),
		cli.NewReposCmd(),
		cli.NewTransferCmd(),
		cli.NewCICmd(),
		cli.NewWebhooksCmd(),
		cli.NewUpstreamCmd(),
		cli.NewIssuesCmd(),
		cli.NewPRsCmd(),
		cli.NewReviewsCmd(),
		skills.NewCmd(),
		mcpbridge.NewCmd(),
		policycmd.NewCmd(),
	)
}

func main() {
	cmd.Execute()
}
