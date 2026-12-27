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
	if w.Format == domain.WebhookFormatStandard {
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
	return buf.Bytes(), false, nil
}

// SendWebhook sends a webhook event.
func SendWebhook(ctx context.Context, w domain.Webhook, event Event, payload interface{}) error {
	now := time.Now()
	body, standard, err := encodeBody(w, payload, now)
	if err != nil {
		return err
	}
	_, err = send(ctx, w, event, request{
		contentType: ContentType(w.ContentType).String(), //nolint:gosec
		body:        body,
		standard:    standard,
		at:          now,
	})
	return err
}

// Redelivery is the outcome of sending a stored delivery again.
type Redelivery struct {
	// ID is the ID of the new delivery.
	ID uuid.UUID
	// ResponseStatus is 0 without an answer.
	ResponseStatus int
	// RequestError says why there was no complete answer.
	RequestError error
}

// Succeeded reports whether the receiver accepted the delivery.
func (r Redelivery) Succeeded() bool {
	return r.RequestError == nil && r.ResponseStatus >= 200 && r.ResponseStatus <= 299
}

// Redeliver sends the stored body of d again, byte for byte, to the current
// URL of w. It gets a new delivery ID and timestamp. An error means that the
// new delivery was not recorded; a failed one is in the result.
func Redeliver(ctx context.Context, w domain.Webhook, d domain.WebhookDelivery) (Redelivery, error) {
	r := request{
		// The webhook may have changed its content type and format since.
		contentType:     storedContentType(d.RequestHeaders),
		body:            []byte(d.RequestBody),
		at:              time.Now(),
		redeliveredFrom: &d.ID,
	}
	if r.contentType == "" {
		r.contentType = ContentType(w.ContentType).String() //nolint:gosec
	}
	_, _, err := wire.PeekStandardWebhook(r.body)
	r.standard = err == nil
	return send(ctx, w, Event(d.Event), r)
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
func send(ctx context.Context, w domain.Webhook, event Event, r request) (Redelivery, error) {
	datastore := domain.StoreFromContext(ctx)

	headers := http.Header{}
	headers.Add("Content-Type", r.contentType)
	headers.Add("User-Agent", "SoftServe/"+version.Version)
	headers.Add("X-SoftServe-Event", event.String())

	id, err := uuid.NewUUID()
	if err != nil {
		return Redelivery{}, err
	}

	headers.Add("X-SoftServe-Delivery", id.String())
	if r.standard {
		headers.Add(wire.HeaderWebhookID, id.String())
		headers.Add(wire.HeaderWebhookTimestamp, strconv.FormatInt(r.at.Unix(), 10))
	}

	res, reqErr := do(ctx, w.URL, http.MethodPost, headers, bytes.NewReader(r.body))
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

	err = datastore.CreateWebhookDelivery(ctx, id, w.ID, int(event), w.URL, http.MethodPost, reqErr, reqHeaders, string(r.body), resStatus, resHeaders, resBody, r.redeliveredFrom)
	return Redelivery{ID: id, ResponseStatus: resStatus, RequestError: reqErr}, err
}

// SendEvent sends a webhook event to the active webhooks that subscribe to it.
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
	if err != nil && !errors.Is(err, domain.ErrReferenceNotExist) {
		return "", err
	}

	if ref == nil {
		return "", nil
	}

	return ref.Name().Short(), nil
}
