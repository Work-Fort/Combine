package mcpbridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/server"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Combine/internal/infra/auth"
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

	cmd.Flags().String("server-url", "http://localhost:23232", "Combine HTTP or mTLS base URL")
	cmd.Flags().String("token-file", "", "Path to file containing Bearer token (OIDC JWT or cbk_ key)")
	cmd.Flags().String("credentials-file", "", "Path to credentials file (JSON {\"token\":\"...\"} or raw token)")
	cmd.Flags().String("client-cert", "", "Client TLS certificate PEM path for mTLS")
	cmd.Flags().String("client-key", "", "Client TLS private key PEM path for mTLS")
	cmd.Flags().String("ca-cert", "", "CA certificate PEM bundle path for TLS verification")
	_ = viper.BindPFlag("server-url", cmd.Flags().Lookup("server-url"))
	_ = viper.BindPFlag("token-file", cmd.Flags().Lookup("token-file"))
	_ = viper.BindPFlag("credentials-file", cmd.Flags().Lookup("credentials-file"))
	_ = viper.BindPFlag("client-cert", cmd.Flags().Lookup("client-cert"))
	_ = viper.BindPFlag("client-key", cmd.Flags().Lookup("client-key"))
	_ = viper.BindPFlag("ca-cert", cmd.Flags().Lookup("ca-cert"))

	return cmd
}

func firstConfigured(flagKey, envKey string) string {
	if v := strings.TrimSpace(viper.GetString(flagKey)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(envKey))
}

func readCredentialsFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read credentials file %s: %w", path, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return "", fmt.Errorf("credentials file %s is empty", path)
	}
	if strings.HasPrefix(trimmed, "{") {
		var creds struct {
			Token  string `json:"token"`
			APIKey string `json:"api_key"`
		}
		if err := json.Unmarshal([]byte(trimmed), &creds); err != nil {
			return "", fmt.Errorf("parse credentials file %s: %w", path, err)
		}
		if tok := strings.TrimSpace(creds.Token); tok != "" {
			return tok, nil
		}
		if tok := strings.TrimSpace(creds.APIKey); tok != "" {
			return tok, nil
		}
		return "", fmt.Errorf("credentials file %s missing token/api_key", path)
	}
	return trimmed, nil
}

func resolveToken() (string, error) {
	if credFile := firstConfigured("credentials-file", "COMBINE_CREDENTIALS_FILE"); credFile != "" {
		return readCredentialsFile(credFile)
	}

	if tokenFile := firstConfigured("token-file", "COMBINE_TOKEN_FILE"); tokenFile != "" {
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

	return "", fmt.Errorf("authentication required: set --client-cert/--client-key, --credentials-file, --token-file, COMBINE_TOKEN_FILE, or COMBINE_TOKEN")
}

func runBridge(_ *cobra.Command, _ []string) error {
	serverURL := viper.GetString("server-url")
	clientCert := firstConfigured("client-cert", "COMBINE_CLIENT_CERT")
	clientKey := firstConfigured("client-key", "COMBINE_CLIENT_KEY")
	caCert := firstConfigured("ca-cert", "COMBINE_CA_CERT")

	var (
		httpClient *http.Client
		token      string
		err        error
	)

	if clientCert != "" || clientKey != "" {
		httpClient, err = auth.NewMTLSHTTPClient(clientCert, clientKey, caCert, 30*time.Second)
		if err != nil {
			return fmt.Errorf("init mTLS client: %w", err)
		}
	} else {
		token, err = resolveToken()
		if err != nil {
			return err
		}
		httpClient, err = auth.NewHTTPClient(caCert, 30*time.Second)
		if err != nil {
			return fmt.Errorf("init HTTP client: %w", err)
		}
	}

	client := newAPIClient(serverURL, token, httpClient)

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
