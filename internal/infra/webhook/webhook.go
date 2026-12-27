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

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/version"
)

// Settings are what webhooks need from the settings of the server.
type Settings struct {
	// HTTPURL and SSHURL are the public URLs of Combine, for payloads.
	HTTPURL, SSHURL string
	// ReposDir is where the Git repositories are.
	ReposDir string
	// InternalHosts may have private addresses, but need https.
	InternalHosts []string
	// CertFile, KeyFile and CACertFile are for connections to InternalHosts.
	CertFile, KeyFile, CACertFile string
}

// Webhooks implements domain.Webhooks over HTTP. It records every delivery in
// Store.
type Webhooks struct {
	Settings
	Store domain.Store
}

var _ domain.Webhooks = Webhooks{}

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
func (h Webhooks) clientFor(u *url.URL) (*http.Client, error) {
	if !h.isInternalHost(u.Hostname()) {
		return secureHTTPClient, nil
	}
	if u.Scheme != "https" {
		return nil, ErrInternalScheme
	}
	tlsConfig, err := auth.ClientTLSConfig(h.CertFile, h.KeyFile, h.CACertFile)
	if err != nil {
		return nil, fmt.Errorf("internal webhook: %w", err)
	}
	hc := newHTTPClient(checkInternalDialAddress, tlsConfig)
	hc.Transport.(*http.Transport).DisableKeepAlives = true
	return hc, nil
}

// checkDialAddress refuses connections to private and internal addresses.
func checkDialAddress(_, address string, _ syscall.RawConn) error {
	return checkAddress(address, domain.IsInternalIP)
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
func (h Webhooks) do(ctx context.Context, url, method string, headers http.Header, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}

	req.Header = headers
	client, err := h.clientFor(req.URL)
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
	contentType := domain.WebhookContentType(w.ContentType) //nolint:gosec
	if err := domain.ValidateWebhookFormat(w.Format, contentType); err != nil {
		return nil, false, err
	}
	if w.Format == domain.WebhookFormatStandard {
		event, ok := payload.(domain.WebhookMessage)
		if !ok {
			return nil, false, fmt.Errorf("%w: no Standard Webhooks payload for %T", domain.ErrInvalidWebhookEvent, payload)
		}
		body, err := MarshalStandardWebhook(event, at)
		return body, true, err
	}

	var buf bytes.Buffer
	switch contentType {
	case domain.WebhookContentTypeJSON:
		if err := json.NewEncoder(&buf).Encode(payload); err != nil {
			return nil, false, err
		}
	case domain.WebhookContentTypeForm:
		v, err := query.Values(payload)
		if err != nil {
			return nil, false, err
		}
		buf.WriteString(v.Encode()) //nolint: errcheck
	default:
		return nil, false, domain.ErrInvalidWebhookContentType
	}
	return buf.Bytes(), false, nil
}

// SendWebhook sends a webhook event.
func (h Webhooks) SendWebhook(ctx context.Context, w domain.Webhook, event domain.WebhookEventType, payload interface{}) error {
	now := time.Now()
	body, standard, err := encodeBody(w, payload, now)
	if err != nil {
		return err
	}
	_, err = h.send(ctx, w, event, request{
		contentType: domain.WebhookContentType(w.ContentType).String(), //nolint:gosec
		body:        body,
		standard:    standard,
		at:          now,
	})
	return err
}

// Redeliver sends the stored body of d again, byte for byte, to the current
// URL of w. It gets a new delivery ID and timestamp. An error means that the
// new delivery was not recorded; a failed one is in the result.
func (h Webhooks) Redeliver(ctx context.Context, w domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
	r := request{
		// The webhook may have changed its content type and format since.
		contentType:     storedContentType(d.RequestHeaders),
		body:            []byte(d.RequestBody),
		at:              time.Now(),
		redeliveredFrom: &d.ID,
	}
	if r.contentType == "" {
		r.contentType = domain.WebhookContentType(w.ContentType).String() //nolint:gosec
	}
	_, _, err := wire.PeekStandardWebhook(r.body)
	r.standard = err == nil
	return h.send(ctx, w, domain.WebhookEventType(d.Event), r)
}

// storedContentType returns the content type in the stored request headers.
func storedContentType(headers string) string {
	for line := range strings.Lines(headers) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Type") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// request is what send posts to a webhook.
type request struct {
	contentType string
	body        []byte
	standard    bool // a Standard Webhooks body
	at          time.Time
	// redeliveredFrom is the delivery sent again, if any.
	redeliveredFrom *uuid.UUID
}

// send posts r to w and records the delivery, also if it fails.
func (h Webhooks) send(ctx context.Context, w domain.Webhook, event domain.WebhookEventType, r request) (domain.Redelivery, error) {
	headers := http.Header{}
	headers.Add("Content-Type", r.contentType)
	headers.Add("User-Agent", "SoftServe/"+version.Version)
	headers.Add("X-SoftServe-Event", event.String())

	id, err := uuid.NewUUID()
	if err != nil {
		return domain.Redelivery{}, err
	}

	headers.Add("X-SoftServe-Delivery", id.String())
	if r.standard {
		headers.Add(wire.HeaderWebhookID, id.String())
		headers.Add(wire.HeaderWebhookTimestamp, strconv.FormatInt(r.at.Unix(), 10))
	}

	res, reqErr := h.do(ctx, w.URL, http.MethodPost, headers, bytes.NewReader(r.body))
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
				// Recorded as failed, so that it can be sent again.
				reqErr = fmt.Errorf("read the answer: %w", err)
			}

			resBody = string(b)
		}
	}

	err = h.Store.CreateWebhookDelivery(ctx, id, w.ID, int(event), w.URL, http.MethodPost, reqErr, reqHeaders, string(r.body), resStatus, resHeaders, resBody, r.redeliveredFrom)
	return domain.Redelivery{ID: id, ResponseStatus: resStatus, RequestError: reqErr}, err
}

// Send implements domain.Webhooks. It sends an event to the active webhooks that subscribe to it.
func (h Webhooks) Send(ctx context.Context, payload domain.WebhookMessage) error {
	webhooks, err := h.Store.ListWebhooksByRepoIDWhereEvent(ctx, payload.RepositoryID(), []int{int(payload.Event())})
	if err != nil {
		return err
	}

	for _, w := range webhooks {
		if err := h.SendWebhook(ctx, *w, payload.Event(), payload); err != nil {
			return err
		}
	}

	return nil
}

func repoURL(publicURL, repo string) string {
	return fmt.Sprintf("%s/%s.git", publicURL, domain.SanitizeRepo(repo))
}

// openRepo opens a git repository by its name.
func (h Webhooks) openRepo(name string) (*git.Repository, error) {
	rn := strings.ReplaceAll(name, "/", string(filepath.Separator))
	rp := filepath.Join(h.ReposDir, rn+".git")
	return git.Open(rp)
}

func (h Webhooks) getDefaultBranch(repo *domain.Repo) (string, error) {
	r, err := h.openRepo(repo.Name)
	if err != nil {
		return "", err
	}
	ref, err := r.HEAD()
	// XXX: we check for ErrReferenceNotExist here because we don't want to
	// return an error if the repo is an empty repo.
	if err != nil && !errors.Is(err, domain.ErrReferenceNotExist) {
		return "", err
	}

	if ref == nil {
		return "", nil
	}

	return ref.Name().Short(), nil
}
