package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

const defaultServerURL = "http://localhost:23232"

// Config configures authentication and TLS transport for calling Combine's REST API.
// Leave fields empty to fall back to standard COMBINE_* environment variables, unless
// NoEnv is set.
type Config struct {
	ServerURL       string
	CredentialsFile string
	TokenFile       string
	ClientCert      string
	ClientKey       string
	CACert          string
	Timeout         time.Duration
	// NoEnv ignores the COMBINE_* variables, for a second server that must never get the
	// credential of the first one.
	NoEnv bool
	// NoRedirects returns a redirect as the answer instead of following it.
	NoRedirects bool
}

// AddClientFlags registers shared API connection and file/mTLS authentication flags.
// Secret values are never accepted directly as flags in argv.
func AddClientFlags(flags *pflag.FlagSet, cfg *Config) {
	if flags == nil || cfg == nil {
		return
	}
	flags.StringVar(&cfg.ServerURL, "server-url", "", "Combine HTTP or mTLS base URL (env COMBINE_SERVER_URL or COMBINE_URL, default http://localhost:23232)")
	flags.StringVar(&cfg.CredentialsFile, "credentials-file", "", "Path to credentials file containing JSON {\"token\":\"...\"} or raw token (env COMBINE_CREDENTIALS_FILE)")
	flags.StringVar(&cfg.TokenFile, "token-file", "", "Path to file containing Bearer token (OIDC JWT or cbk_ key) (env COMBINE_TOKEN_FILE)")
	flags.StringVar(&cfg.ClientCert, "client-cert", "", "Client TLS certificate PEM path for mTLS (env COMBINE_CLIENT_CERT)")
	flags.StringVar(&cfg.ClientKey, "client-key", "", "Client TLS private key PEM path for mTLS (env COMBINE_CLIENT_KEY)")
	flags.StringVar(&cfg.CACert, "ca-cert", "", "CA certificate PEM bundle path for TLS verification (env COMBINE_CA_CERT)")
}

// APIError represents an HTTP error returned by the Combine REST API.
type APIError struct {
	StatusCode int
	Message    string
	RawBody    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("API %d: %s", e.StatusCode, e.Message)
	}
	if e.RawBody != "" {
		return fmt.Sprintf("API %d: %s", e.StatusCode, e.RawBody)
	}
	return fmt.Sprintf("API %d", e.StatusCode)
}

// Client calls Combine's REST API over HTTP or TLS 1.3 mTLS.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// New constructs an authenticated Client from cfg and COMBINE_* environment fallbacks.
func New(cfg Config) (*Client, error) {
	getenv := os.Getenv
	if cfg.NoEnv {
		getenv = func(string) string { return "" }
		if strings.TrimSpace(cfg.ServerURL) == "" {
			return nil, fmt.Errorf("the server URL is missing")
		}
	}
	serverURL := firstNonEmpty(cfg.ServerURL, getenv("COMBINE_SERVER_URL"), getenv("COMBINE_URL"), defaultServerURL)
	serverURL = strings.TrimRight(serverURL, "/")

	clientCert := firstNonEmpty(cfg.ClientCert, getenv("COMBINE_CLIENT_CERT"))
	clientKey := firstNonEmpty(cfg.ClientKey, getenv("COMBINE_CLIENT_KEY"))
	caCert := firstNonEmpty(cfg.CACert, getenv("COMBINE_CA_CERT"))

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	var (
		httpClient *http.Client
		token      string
		err        error
	)

	if clientCert != "" || clientKey != "" {
		httpClient, err = clienttls.NewMTLSHTTPClient(clientCert, clientKey, caCert, timeout)
		if err != nil {
			return nil, fmt.Errorf("init mTLS client: %w", err)
		}
	} else {
		token, err = resolveToken(cfg, getenv)
		if err != nil {
			return nil, err
		}
		httpClient, err = clienttls.NewHTTPClient(caCert, timeout)
		if err != nil {
			return nil, fmt.Errorf("init HTTP client: %w", err)
		}
	}

	if cfg.NoRedirects {
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	return &Client{
		baseURL:    serverURL,
		token:      token,
		httpClient: httpClient,
	}, nil
}

// RepoPath returns the URL path prefix `/api/v1/repos/<escaped-repo>` while
// preserving `/` separators in nested `org/repo` names.
func RepoPath(repo string) string {
	cleaned := strings.Trim(strings.TrimSuffix(strings.TrimSpace(repo), ".git"), "/")
	if cleaned == "" {
		return "/api/v1/repos/"
	}
	parts := strings.Split(cleaned, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "/api/v1/repos/" + strings.Join(parts, "/")
}

// Do executes an HTTP request and returns raw response bytes and status code.
// A Proto message as body is encoded with the wire helpers.
func (c *Client) Do(ctx context.Context, method, reqPath string, body any) ([]byte, int, error) {
	return c.DoWithHeaders(ctx, method, reqPath, body, nil)
}

// DoWithHeaders is Do with extra request headers, e.g. Accept.
func (c *Client) DoWithHeaders(ctx context.Context, method, reqPath string, body any, headers http.Header) ([]byte, int, error) {
	var bodyReader io.Reader
	if body != nil {
		var data []byte
		var err error
		if m, ok := body.(proto.Message); ok {
			data, err = wire.Marshal(m)
		} else {
			data, err = json.Marshal(body)
		}
		if err != nil {
			return nil, 0, fmt.Errorf("marshal body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+reqPath, bodyReader)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read response: %w", err)
	}
	return respBody, resp.StatusCode, nil
}

// Send makes a request with a body of any type and size, and returns the answer to read. The
// caller closes its body. size is that of body.
func (c *Client) Send(ctx context.Context, method, reqPath, contentType string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+reqPath, body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	return resp, nil
}

// DoJSON executes a request, returns *APIError on status >= 400, and decodes JSON into out when non-nil.
// A Proto message is decoded with the wire helpers.
func (c *Client) DoJSON(ctx context.Context, method, reqPath string, body, out any) ([]byte, error) {
	respBody, status, err := c.Do(ctx, method, reqPath, body)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		var errPayload struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBody, &errPayload)
		return respBody, &APIError{
			StatusCode: status,
			Message:    strings.TrimSpace(errPayload.Error),
			RawBody:    strings.TrimSpace(string(respBody)),
		}
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if m, ok := out.(proto.Message); ok {
			err = wire.Unmarshal(respBody, m)
		} else {
			err = json.Unmarshal(respBody, out)
		}
		if err != nil {
			return respBody, fmt.Errorf("decode response: %w", err)
		}
	}
	return respBody, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveToken(cfg Config, getenv func(string) string) (string, error) {
	if credFile := firstNonEmpty(cfg.CredentialsFile, getenv("COMBINE_CREDENTIALS_FILE")); credFile != "" {
		return readCredentialsFile(credFile)
	}

	if tokenFile := firstNonEmpty(cfg.TokenFile, getenv("COMBINE_TOKEN_FILE")); tokenFile != "" {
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

	if tok := strings.TrimSpace(getenv("COMBINE_TOKEN")); tok != "" {
		return tok, nil
	}

	return "", fmt.Errorf("authentication required: set --client-cert/--client-key, --credentials-file, --token-file, COMBINE_TOKEN_FILE, or COMBINE_TOKEN")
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
