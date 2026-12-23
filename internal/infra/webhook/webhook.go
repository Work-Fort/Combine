package webhook

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Work-Fort/Proto/wire"
	"github.com/google/go-querystring/query"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/utils"
	"github.com/Work-Fort/Combine/internal/infra/version"
)

// Hook is a repository webhook.
type Hook struct {
	domain.Webhook
	ContentType ContentType
	Events      []Event
}

// Delivery is a webhook delivery.
type Delivery struct {
	domain.WebhookDelivery
	Event Event
}

// secureHTTPClient sends webhooks to external hosts. It trusts the system's
// certificates and presents none.
var secureHTTPClient = newHTTPClient(checkDialAddress, nil)

// newHTTPClient creates an HTTP client with SSRF protection by check.
func newHTTPClient(check func(network, address string, _ syscall.RawConn) error, tlsConfig *tls.Config) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
				// Control runs for every address a hostname resolves to, right
				// before the connection, so DNS changes can't get around the check.
				Control: check,
			}).DialContext,
			TLSClientConfig:       tlsConfig,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
		// Don't follow redirects to prevent bypassing IP validation
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// clientFor returns the client for a webhook to u. The one for an allowed
// internal host presents Combine's client certificate and also trusts the
// internal CA. Like the Hive client, it reads both for every request, so that
// rotated files are picked up.
func clientFor(ctx context.Context, u *url.URL) (*http.Client, error) {
	if !isInternalHost(ctx, u.Hostname()) {
		return secureHTTPClient, nil
	}
	if u.Scheme != "https" {
		return nil, ErrInternalScheme
	}
	hive := config.FromContext(ctx).Hive
	tlsConfig, err := auth.ClientTLSConfig(hive.Cert, hive.Key, hive.CACert)
	if err != nil {
		return nil, fmt.Errorf("internal webhook: %w", err)
	}
	hc := newHTTPClient(checkInternalDialAddress, tlsConfig)
	hc.Transport.(*http.Transport).DisableKeepAlives = true
	return hc, nil
}

// checkDialAddress refuses connections to private and internal addresses.
func checkDialAddress(_, address string, _ syscall.RawConn) error {
	return checkAddress(address, isPrivateOrInternalIP)
}

// checkInternalDialAddress is checkDialAddress for allowed internal hosts.
func checkInternalDialAddress(_, address string, _ syscall.RawConn) error {
	return checkAddress(address, isBlockedForInternalHost)
}

func checkAddress(address string, blocked func(net.IP) bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err //nolint:wrapcheck
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("blocked connection to unknown address: %w", err)
	}
	if blocked(addr.WithZone("").AsSlice()) {
		return fmt.Errorf("blocked connection to private IP: %w", ErrPrivateIP)
	}
	return nil
}

// do sends a webhook.
// Caller must close the returned body.
func do(ctx context.Context, url, method string, headers http.Header, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}

	req.Header = headers
	client, err := clientFor(ctx, req.URL)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}

	return res, nil
}

// encodeBody encodes payload as the request body of w. standard reports
// whether the body is a Standard Webhooks body.
func encodeBody(w domain.Webhook, payload any, at time.Time) (body []byte, standard bool, err error) {
	contentType := ContentType(w.ContentType) //nolint:gosec
	if err := ValidateFormat(w.Format, contentType); err != nil {
		return nil, false, err
	}
	// A redelivery sends the stored body again, in the format it was stored in.
	raw, stored := payload.(json.RawMessage)
	if stored {
		_, _, err := wire.PeekStandardWebhook(raw)
		standard = err == nil
	} else if w.Format == domain.WebhookFormatStandard {
		event, ok := payload.(EventPayload)
		if !ok {
			return nil, false, fmt.Errorf("%w: no Standard Webhooks payload for %T", ErrInvalidEvent, payload)
		}
		body, err := MarshalStandardWebhook(event, at)
		return body, true, err
	}

	var buf bytes.Buffer
	switch contentType {
	case ContentTypeJSON:
		if err := json.NewEncoder(&buf).Encode(payload); err != nil {
			return nil, false, err
		}
	case ContentTypeForm:
		v, err := query.Values(payload)
		if err != nil {
			return nil, false, err
		}
		buf.WriteString(v.Encode()) //nolint: errcheck
	default:
		return nil, false, ErrInvalidContentType
	}
	return buf.Bytes(), standard, nil
}

// SendWebhook sends a webhook event.
func SendWebhook(ctx context.Context, w domain.Webhook, event Event, payload interface{}) error {
	datastore := domain.StoreFromContext(ctx)

	now := time.Now()
	body, standard, err := encodeBody(w, payload, now)
	if err != nil {
		return err
	}

	headers := http.Header{}
	headers.Add("Content-Type", ContentType(w.ContentType).String()) //nolint:gosec
	headers.Add("User-Agent", "SoftServe/"+version.Version)
	headers.Add("X-SoftServe-Event", event.String())

	id, err := uuid.NewUUID()
	if err != nil {
		return err
	}

	headers.Add("X-SoftServe-Delivery", id.String())
	if standard {
		headers.Add(wire.HeaderWebhookID, id.String())
		headers.Add(wire.HeaderWebhookTimestamp, strconv.FormatInt(now.Unix(), 10))
	}

	reqBody := string(body)
	res, reqErr := do(ctx, w.URL, http.MethodPost, headers, bytes.NewReader(body))
	var reqHeaders string
	for k, v := range headers {
		reqHeaders += k + ": " + v[0] + "\n"
	}

	resStatus := 0
	resHeaders := ""
	resBody := ""

	if res != nil {
		resStatus = res.StatusCode
		for k, v := range res.Header {
			resHeaders += k + ": " + v[0] + "\n"
		}

		if res.Body != nil {
			defer res.Body.Close() //nolint: errcheck
			b, err := io.ReadAll(res.Body)
			if err != nil {
				return err
			}

			resBody = string(b)
		}
	}

	return datastore.CreateWebhookDelivery(ctx, id, w.ID, int(event), w.URL, http.MethodPost, reqErr, reqHeaders, reqBody, resStatus, resHeaders, resBody)
}

// SendEvent sends a webhook event.
func SendEvent(ctx context.Context, payload EventPayload) error {
	datastore := domain.StoreFromContext(ctx)
	webhooks, err := datastore.ListWebhooksByRepoIDWhereEvent(ctx, payload.RepositoryID(), []int{int(payload.Event())})
	if err != nil {
		return err
	}

	for _, w := range webhooks {
		if err := SendWebhook(ctx, *w, payload.Event(), payload); err != nil {
			return err
		}
	}

	return nil
}

func repoURL(publicURL, repo string) string {
	return fmt.Sprintf("%s/%s.git", publicURL, utils.SanitizeRepo(repo))
}

// openRepoFromContext opens a git repository using config from context.
func openRepoFromContext(ctx context.Context, name string) (*git.Repository, error) {
	cfg := config.FromContext(ctx)
	rn := strings.ReplaceAll(name, "/", string(filepath.Separator))
	rp := filepath.Join(cfg.DataPath, "repos", rn+".git")
	return git.Open(rp)
}

func getDefaultBranch(ctx context.Context, repo *domain.Repo) (string, error) {
	r, err := openRepoFromContext(ctx, repo.Name)
	if err != nil {
		return "", err
	}
	ref, err := r.HEAD()
	// XXX: we check for ErrReferenceNotExist here because we don't want to
	// return an error if the repo is an empty repo.
	if err != nil && !errors.Is(err, git.ErrReferenceNotExist) {
		return "", err
	}

	if ref == nil {
		return "", nil
	}

	return ref.Name().Short(), nil
}
