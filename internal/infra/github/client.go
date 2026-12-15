// Package github is a small read-only client for GitHub's REST API. It is
// pinned to one host, uses conditional requests and respects rate limits.
package github

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultBaseURL is the REST API of github.com.
	DefaultBaseURL = "https://api.github.com"

	maxBodyBytes = 32 << 20
	maxRedirects = 3

	// secondaryWait is GitHub's documented minimum wait after a secondary
	// rate limit that carries no Retry-After header. It doubles per strike.
	secondaryWait = time.Minute
	maxWait       = time.Hour
	maxRetryAfter = 24 * time.Hour
)

// ErrCrossHostRedirect is returned instead of following a redirect off the API host.
var ErrCrossHostRedirect = errors.New("refusing to follow redirect to another host")

// StatusError is an unexpected HTTP status.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("GitHub API returned %d", e.Status)
	}
	return fmt.Sprintf("GitHub API returned %d: %s", e.Status, e.Message)
}

// RateLimitError means no request may be made with this token before Until.
type RateLimitError struct {
	Until time.Time
}

func (e *RateLimitError) Error() string {
	return "GitHub API rate limit: paused until " + e.Until.UTC().Format(time.RFC3339)
}

// Config configures a Client.
type Config struct {
	// BaseURL is the API root. Only https is accepted.
	BaseURL string
	// RootCAs overrides the system roots when set.
	RootCAs *x509.CertPool
	// AllowAddr vets every address before it is dialed; nil allows all.
	AllowAddr func(netip.Addr) bool
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Client calls the GitHub REST API. It is safe for concurrent use.
type Client struct {
	base string
	http *http.Client
	now  func() time.Time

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

	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if cfg.AllowAddr != nil {
		// Checked on the resolved address, so DNS rebinding cannot bypass it.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("parse dial address: %w", err)
			}
			if !cfg.AllowAddr(ap.Addr()) {
				return fmt.Errorf("blocked connection to address %s", ap.Addr())
			}
			return nil
		}
	}
	return &Client{
		base: strings.TrimRight(base, "/"),
		now:  now,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				DialContext:           dialer.DialContext,
				TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.RootCAs},
				ForceAttemptHTTP2:     true,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 20 * time.Second,
			},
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

// Request is a GET request. Path must already be escaped.
type Request struct {
	Path  string
	Query url.Values
	Token string
	ETag  string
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
	key := sha256.Sum256([]byte(r.Token))
	if err := c.admit(key); err != nil {
		return nil, err
	}

	target := c.base + r.Path
	if len(r.Query) > 0 {
		target += "?" + r.Query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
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

	resp, err := c.http.Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("GitHub API request: %w", err)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read GitHub API response: %w", err)
	}
	if len(body) > maxBodyBytes {
		return nil, errors.New("GitHub API response too large")
	}

	var apiErr struct {
		Message string `json:"message"`
	}
	failed := resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotModified
	if failed {
		_ = json.Unmarshal(body, &apiErr)
	}
	if err := c.record(key, resp, apiErr.Message); err != nil {
		return nil, err
	}
	if failed {
		return nil, &StatusError{Status: resp.StatusCode, Message: apiErr.Message}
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
	if !res.NotModified && out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return nil, fmt.Errorf("decode GitHub API response: %w", err)
		}
	}
	return res, nil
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
		return &RateLimitError{Until: b.blockedUntil}
	}
	if b.limit > 0 && now.Before(b.reset) && b.remaining <= b.limit/20 {
		return &RateLimitError{Until: b.reset}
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
	return &RateLimitError{Until: until}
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
