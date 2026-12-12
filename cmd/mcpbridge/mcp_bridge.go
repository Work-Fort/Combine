package mcpbridge

import (
	"fmt"
	"os"
	"strings"

	"github.com/mark3labs/mcp-go/server"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// NewCmd creates the mcp-bridge command.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp-bridge",
		Short: "MCP stdio bridge to Combine REST API",
		Long:  "Runs an MCP server on stdio that exposes Combine's REST API as MCP tools.",
		Args:  cobra.NoArgs,
		RunE:  runBridge,
	}

	cmd.Flags().String("server-url", "http://localhost:23232", "Combine HTTP base URL")
	cmd.Flags().String("token-file", "", "Path to file containing Bearer token (or set COMBINE_TOKEN_FILE / COMBINE_TOKEN)")
	_ = viper.BindPFlag("server-url", cmd.Flags().Lookup("server-url"))
	_ = viper.BindPFlag("token-file", cmd.Flags().Lookup("token-file"))

	return cmd
}

func resolveToken() (string, error) {
	tokenFile := strings.TrimSpace(viper.GetString("token-file"))
	if tokenFile == "" {
		tokenFile = strings.TrimSpace(os.Getenv("COMBINE_TOKEN_FILE"))
	}
	if tokenFile != "" {
		data, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", fmt.Errorf("read token file %s: %w", tokenFile, err)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			return "", fmt.Errorf("token file %s is empty", tokenFile)
		}
		return tok, nil
	}

	if tok := strings.TrimSpace(os.Getenv("COMBINE_TOKEN")); tok != "" {
		return tok, nil
	}

	return "", fmt.Errorf("authentication token required: set --token-file, COMBINE_TOKEN_FILE, or COMBINE_TOKEN")
}

func runBridge(_ *cobra.Command, _ []string) error {
	serverURL := viper.GetString("server-url")
	token, err := resolveToken()
	if err != nil {
		return err
	}

	client := newAPIClient(serverURL, token)

	s := server.NewMCPServer(
		"combine",
		"1.0.0",
		server.WithToolCapabilities(true),
	)

	registerRepoTools(s, client)
	registerIssueTools(s, client)
	registerPullRequestTools(s, client)
	registerWebhookTools(s, client)
	registerKeyTools(s, client)

	return server.ServeStdio(s)
}
