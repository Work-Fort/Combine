// Package github is a small client for GitHub's REST API. It is
// pinned to one host, uses conditional requests and respects rate limits.
package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	displayName = "GitHub"

	// DefaultBaseURL is the REST API of github.com.
	DefaultBaseURL = "https://api.github.com"

	maxBodyBytes = 32 << 20
	maxRedirects = 3

	// secondaryWait is GitHub's documented minimum wait after a secondary
	// rate limit that carries no Retry-After header. It doubles per strike.
	secondaryWait = time.Minute
	maxWait       = time.Hour
	maxRetryAfter = 24 * time.Hour

	// readRetryWait is the pause before retrying a failed read without a
	// Retry-After header. Reads that GitHub wants retried later than
	// maxReadRetryWait are not retried.
	readRetryWait    = time.Second
	maxReadRetryWait = 3 * time.Second
)

// ErrCrossHostRedirect is returned instead of following a redirect off the API host.
var ErrCrossHostRedirect = errors.New("refusing to follow redirect to another host")

// StatusError is an unexpected HTTP status.
type StatusError struct {
	Status  int
	Message string

	// retryAfter is the wait GitHub asked for, if hasRetryAfter.
	retryAfter    time.Duration
	hasRetryAfter bool
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("GitHub API returned %d", e.Status)
	}
	return fmt.Sprintf("GitHub API returned %d: %s", e.Status, e.Message)
}

// Unwrap makes every 5xx answer a *domain.ForgeUnavailableError and a refusal
// a *domain.ForgeRefusedError.
func (e *StatusError) Unwrap() error {
	refused := func(reason domain.ForgeRefusal) error {
		return &domain.ForgeRefusedError{Forge: displayName, Reason: reason}
	}
	switch e.Status {
	case http.StatusUnauthorized:
		return refused(domain.ForgeRefusedToken)
	case http.StatusForbidden:
		return refused(domain.ForgeRefusedAccess)
	case http.StatusNotFound, http.StatusGone:
		return refused(domain.ForgeRefusedMissing)
	case http.StatusUnprocessableEntity:
		return refused(domain.ForgeRefusedInvalid)
	}
	if e.Status < http.StatusInternalServerError {
		return nil
	}
	return &domain.ForgeUnavailableError{Forge: displayName, Status: e.Status}
}

func rateLimited(until time.Time) error {
	return &domain.ForgeRateLimitError{Forge: displayName, Until: until}
}

// Config configures a Client.
type Config struct {
	// BaseURL is the API root. Only https is accepted.
	BaseURL string
	// Transport makes the connections; nil means http.DefaultTransport.
	Transport http.RoundTripper
	// DownloadTransport makes the connections of downloads from other
	// hosts, such as job logs; nil means Transport.
	DownloadTransport http.RoundTripper
	// RetryReads retries a GET that GitHub answers with 502, 503 or 504
	// once, after a short wait. Writes are never retried.
	RetryReads bool
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Client calls the GitHub REST API. It is safe for concurrent use.
type Client struct {
	base string
	http *http.Client
	now  func() time.Time

	retryReads bool

	// noFollow is http without following redirects; download fetches
	// redirect targets on any https host, without credentials.
	noFollow *http.Client
	download *http.Client

	mu      sync.Mutex
	budgets map[[sha256.Size]byte]*budget
}

// budget is the last known rate limit of one token. Tokens of one GitHub user
// share a limit, which each token learns from its own response headers.
type budget struct {
	limit, remaining int
	reset            time.Time
	blockedUntil     time.Time
	strikes          int
}

// New returns a Client pinned to cfg.BaseURL's host.
func New(cfg Config) (*Client, error) {
	base := cfg.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid GitHub API base URL %q (expected https://host[/path])", base)
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	download := cfg.DownloadTransport
	if download == nil {
		download = cfg.Transport
	}

	return &Client{
		base: strings.TrimRight(base, "/"),
		now:  now,

		retryReads: cfg.RetryReads,

		noFollow: &http.Client{
			Timeout:   30 * time.Second,
			Transport: cfg.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		download: &http.Client{
			Timeout:   5 * time.Minute,
			Transport: download,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" {
					return errors.New("refusing to follow redirect off https")
				}
				if len(via) > maxRedirects {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: cfg.Transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					return ErrCrossHostRedirect
				}
				if len(via) > maxRedirects {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
		budgets: make(map[[sha256.Size]byte]*budget),
	}, nil
}

// Request is a request to the API. Path must already be escaped.
type Request struct {
	Path  string
	Query url.Values
	Token string
	ETag  string
	// Body, if not nil, is sent as JSON.
	Body any
}

// Response carries the metadata of a successful or 304 response.
type Response struct {
	NotModified bool
	ETag        string
	// Date is GitHub's clock at the time of the response.
	Date time.Time
	// HasNext reports whether the Link header announces another page.
	HasNext bool
}

// Get performs r and decodes a 200 body into out.
func (c *Client) Get(ctx context.Context, r Request, out any) (*Response, error) {
	res, _, err := c.read(ctx, c.http, r, out, http.StatusOK)
	return res, err
}

// Post performs r as a POST, with r.Body as JSON if set, and decodes a successful (2xx)
// body into out, if any.
func (c *Client) Post(ctx context.Context, r Request, out any) (*Response, error) {
	res, _, err := c.do(ctx, c.http, http.MethodPost, r, out, http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent)
	return res, err
}

// Put performs r as a PUT, with r.Body as JSON if set, and decodes a
// successful (2xx) body into out, if any.
func (c *Client) Put(ctx context.Context, r Request, out any) (*Response, error) {
	res, _, err := c.do(ctx, c.http, http.MethodPut, r, out, http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent)
	return res, err
}

// Patch performs r as a PATCH, with r.Body as JSON if set, and decodes a
// successful (2xx) body into out, if any.
func (c *Client) Patch(ctx context.Context, r Request, out any) (*Response, error) {
	res, _, err := c.do(ctx, c.http, http.MethodPatch, r, out, http.StatusOK, http.StatusNoContent)
	return res, err
}

// Delete performs r as a DELETE.
func (c *Client) Delete(ctx context.Context, r Request) (*Response, error) {
	res, _, err := c.do(ctx, c.http, http.MethodDelete, r, nil, http.StatusOK, http.StatusNoContent)
	return res, err
}

// Redirect performs r as a GET that GitHub answers with a redirect to a
// download URL, e.g. of a job log, and returns that URL without following it.
// The token is only sent to the API host.
func (c *Client) Redirect(ctx context.Context, r Request) (string, error) {
	_, location, err := c.read(ctx, c.noFollow, r, nil, http.StatusFound, http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusSeeOther)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", errors.New("GitHub redirected to an invalid download URL")
	}
	return u.String(), nil
}

// Download fetches a download URL that Redirect returned, without
// credentials. Bodies longer than maxBytes are cut to their last maxBytes
// bytes and truncated is true.
func (c *Client) Download(ctx context.Context, rawURL string, maxBytes int64) (data []byte, truncated bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false, fmt.Errorf("create download request: %w", err)
	}
	req.Header.Set("User-Agent", "combine")
	resp, err := c.download.Do(req)
	if err != nil {
		// The URL is signed; keep it out of errors and logs.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, false, fmt.Errorf("download from GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false, &StatusError{Status: resp.StatusCode, Message: "download failed"}
	}
	return readTail(resp.Body, maxBytes)
}

// readTail reads r to the end, keeping its last maxBytes bytes.
func readTail(r io.Reader, maxBytes int64) ([]byte, bool, error) {
	if maxBytes <= 0 {
		return nil, false, errors.New("invalid download limit")
	}
	buf := make([]byte, 0, min(maxBytes, 1<<20))
	chunk := make([]byte, 64<<10)
	truncated := false
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			if int64(len(buf)) > maxBytes {
				// Shift down only once the buffer is well over the limit,
				// so long bodies cost amortized linear time.
				if int64(len(buf)) > 2*maxBytes {
					buf = append(buf[:0], buf[int64(len(buf))-maxBytes:]...)
				}
				truncated = true
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, fmt.Errorf("read download: %w", err)
		}
	}
	if int64(len(buf)) > maxBytes {
		buf = buf[int64(len(buf))-maxBytes:]
	}
	return buf, truncated, nil
}

// read performs r as a GET, retrying it once if the client retries reads and
// GitHub failed in a way that usually passes quickly.
func (c *Client) read(ctx context.Context, hc *http.Client, r Request, out any, ok ...int) (*Response, string, error) {
	res, location, err := c.do(ctx, hc, http.MethodGet, r, out, ok...)
	if err == nil || !c.retryReads {
		return res, location, err
	}
	wait, retry := readRetryDelay(err)
	if deadline, ok := ctx.Deadline(); !retry || ok && time.Until(deadline) <= wait {
		return res, location, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-timer.C:
	}
	return c.do(ctx, hc, http.MethodGet, r, out, ok...)
}

// readRetryDelay returns how long to wait before retrying a read that failed
// with err, and whether to retry it at all.
func readRetryDelay(err error) (time.Duration, bool) {
	var status *StatusError
	if !errors.As(err, &status) {
		return 0, false
	}
	switch status.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0, false
	}
	if !status.hasRetryAfter {
		return readRetryWait, true
	}
	return status.retryAfter, status.retryAfter <= maxReadRetryWait
}

func (c *Client) do(ctx context.Context, hc *http.Client, method string, r Request, out any, ok ...int) (*Response, string, error) {
	key := sha256.Sum256([]byte(r.Token))
	if err := c.admit(key); err != nil {
		return nil, "", err
	}

	target := c.base + r.Path
	if len(r.Query) > 0 {
		target += "?" + r.Query.Encode()
	}
	var reqBody io.Reader
	if r.Body != nil {
		data, err := json.Marshal(r.Body)
		if err != nil {
			return nil, "", fmt.Errorf("encode request body: %w", err)
		}
		reqBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reqBody)
	if err != nil {
		return nil, "", fmt.Errorf("create request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "combine")
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	if r.ETag != "" {
		req.Header.Set("If-None-Match", r.ETag)
	}

	resp, err := hc.Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return nil, "", fmt.Errorf("GitHub API request: %w", err)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read GitHub API response: %w", err)
	}
	if len(body) > maxBodyBytes {
		return nil, "", errors.New("GitHub API response too large")
	}

	message := ""
	failed := !slices.Contains(ok, resp.StatusCode) && resp.StatusCode != http.StatusNotModified
	if failed {
		message = errorMessage(body)
	}
	if err := c.record(key, resp, message); err != nil {
		return nil, "", err
	}
	if failed {
		serr := &StatusError{Status: resp.StatusCode, Message: message}
		serr.retryAfter, serr.hasRetryAfter = retryAfter(resp.Header.Get("Retry-After"), c.now())
		return nil, "", serr
	}

	res := &Response{
		NotModified: resp.StatusCode == http.StatusNotModified,
		ETag:        resp.Header.Get("ETag"),
		HasNext:     strings.Contains(resp.Header.Get("Link"), `rel="next"`),
		Date:        c.now(),
	}
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		res.Date = d
	}
	if !res.NotModified && out != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return nil, "", fmt.Errorf("decode GitHub API response: %w", err)
		}
	}
	return res, resp.Header.Get("Location"), nil
}

// errorMessage returns GitHub's error message, followed by the messages of
// its validation errors (422), which say e.g. "name already exists on this
// account".
func errorMessage(body []byte) string {
	var apiErr struct {
		Message string            `json:"message"`
		Errors  []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &apiErr) != nil {
		return ""
	}
	parts := []string{}
	if apiErr.Message != "" {
		parts = append(parts, apiErr.Message)
	}
	for _, raw := range apiErr.Errors {
		// Most endpoints give objects; some, e.g. reviews, plain strings.
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if text != "" {
				parts = append(parts, text)
			}
			continue
		}
		var e struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Field   string `json:"field"`
		}
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		switch {
		case e.Message != "":
			parts = append(parts, e.Message)
		case e.Code != "" && e.Field != "":
			parts = append(parts, e.Field+" "+e.Code)
		}
	}
	return strings.Join(parts, ": ")
}

// admit refuses a request while the token is paused, or when so little of its
// budget is left that the rest is reserved for the token's other users.
func (c *Client) admit(key [sha256.Size]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.budgets[key]
	if b == nil {
		return nil
	}
	now := c.now()
	if now.Before(b.blockedUntil) {
		return rateLimited(b.blockedUntil)
	}
	if b.limit > 0 && now.Before(b.reset) && b.remaining <= b.limit/20 {
		return rateLimited(b.reset)
	}
	return nil
}

// record updates the token's budget and detects rate limit responses.
func (c *Client) record(key [sha256.Size]byte, resp *http.Response, message string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.budgets[key]
	if b == nil {
		b = &budget{}
		c.budgets[key] = b
	}
	now := c.now()

	h := resp.Header
	limit, errLimit := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errRemaining := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, errReset := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if errLimit == nil && errRemaining == nil && errReset == nil {
		b.limit, b.remaining = limit, remaining
		// Windows last an hour; do not trust a reset further away.
		b.reset = minTime(time.Unix(reset, 0), now.Add(maxWait+time.Minute))
	}

	limited := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden &&
			(h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0" ||
				strings.Contains(strings.ToLower(message), "rate limit"))
	if !limited {
		if resp.StatusCode < http.StatusBadRequest {
			b.strikes = 0
		}
		return nil
	}

	until := now.Add(min(secondaryWait<<min(b.strikes, 6), maxWait))
	b.strikes++
	if wait, ok := retryAfter(h.Get("Retry-After"), now); ok {
		until = now.Add(min(wait, maxRetryAfter))
	} else if h.Get("X-RateLimit-Remaining") == "0" && b.reset.After(now) {
		until = b.reset
	}
	b.blockedUntil = until
	return rateLimited(until)
}

// Slowdown returns how many times slower than normal to poll with token,
// given how much of its shared budget is left.
func (c *Client) Slowdown(token string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.budgets[sha256.Sum256([]byte(token))]
	if b == nil || b.limit <= 0 || !c.now().Before(b.reset) {
		return 1
	}
	switch percent := b.remaining * 100 / b.limit; {
	case percent < 10:
		return 10
	case percent < 25:
		return 4
	case percent < 50:
		return 2
	default:
		return 1
	}
}

func retryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(min(secs, int(maxRetryAfter/time.Second))) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
