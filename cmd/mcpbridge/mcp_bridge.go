package mcpbridge

import (
	"github.com/mark3labs/mcp-go/server"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// NewCmd creates the mcp-bridge command.
func NewCmd() *cobra.Command {
	var cfg apiclient.Config

	cmd := &cobra.Command{
		Use:   "mcp-bridge",
		Short: "MCP stdio bridge to Combine REST API",
		Long:  "Runs an MCP server on stdio that exposes Combine's REST API as MCP tools.",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runBridge(cfg)
		},
	}

	apiclient.AddClientFlags(cmd.Flags(), &cfg)
	return cmd
}

func runBridge(cfg apiclient.Config) error {
	c, err := apiclient.New(cfg)
	if err != nil {
		return err
	}
	client := &apiClient{Client: c}

	s := server.NewMCPServer(
		"combine",
		"1.0.0",
		server.WithToolCapabilities(true),
	)

	registerRepoTools(s, client)
	registerForgeTools(s, client)
	registerCITools(s, client)
	registerUpstreamPRTools(s, client)
	registerUpstreamIssueTools(s, client)
	registerIssueTools(s, client)
	registerPullRequestTools(s, client)
	registerWebhookTools(s, client)
	registerKeyTools(s, client)
	registerSettingTools(s, client)

	return server.ServeStdio(s)
}
