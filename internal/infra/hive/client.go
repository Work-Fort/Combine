// Package hive keeps a local copy of the team directory owned by Hive.
package hive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

const (
	directoryPath  = "/v1/directory/teams"
	requestTimeout = 10 * time.Second
	maxBody        = 16 << 20
)

// slugRe is Hive's rule for team slugs.
var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Config locates Hive and the client certificate Combine presents to it.
type Config struct {
	URL      string
	CertFile string
	KeyFile  string
	// CACertFile is optional and adds to the system roots.
	CACertFile string
}

// Client fetches the team directory over mTLS.
type Client struct {
	cfg Config
	url string
}

// NewClient validates cfg. Certificates are read for every request, so rotated
// ones are picked up and a missing one only fails that request.
func NewClient(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("hive URL must be a plain https:// URL")
	}
	if cfg.CertFile == "" || cfg.KeyFile == "" {
		return nil, errors.New("hive client certificate and key are required")
	}
	return &Client{cfg: cfg, url: strings.TrimRight(cfg.URL, "/") + directoryPath}, nil
}

// directory is a validated response.
type directory struct {
	etag  string
	teams []domain.Team
}

// fetch returns the current directory, or nil if it still has the given ETag.
// An empty etag always fetches it.
func (c *Client) fetch(ctx context.Context, etag string) (*directory, error) {
	hc, err := auth.NewMTLSHTTPClient(c.cfg.CertFile, c.cfg.KeyFile, c.cfg.CACertFile, requestTimeout)
	if err != nil {
		return nil, err
	}
	defer hc.CloseIdleConnections()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, errors.New("build hive request")
	}
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", `"`+etag+`"`)
	}
	resp, err := hc.Do(req)
	if err != nil {
		// The status API shows this error, so leave the URL out.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("request hive teams: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotModified && etag != "":
		return nil, nil
	case resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("hive returned 403: grant Combine team:read in Hive")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("hive returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read hive teams: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("hive response exceeds %d bytes", maxBody)
	}
	return parseDirectory(body)
}

// parseDirectory validates a whole response. Unknown fields are ignored;
// missing ones are errors, because an absent list must not read as "no teams".
func parseDirectory(body []byte) (*directory, error) {
	var doc struct {
		ETag  string `json:"etag"`
		Teams *[]struct {
			ID          string `json:"id"`
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Members     *[]struct {
				Kind      string `json:"kind"`
				Principal string `json:"principal"`
				Username  string `json:"username"`
			} `json:"members"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("malformed hive response: %w", err)
	}
	if doc.ETag == "" || strings.ContainsFunc(doc.ETag, func(r rune) bool { return r <= ' ' || r == '"' || r >= 0x7f }) {
		return nil, errors.New("malformed hive response: missing or invalid etag")
	}
	if doc.Teams == nil {
		return nil, errors.New("malformed hive response: missing teams")
	}
	out := &directory{etag: doc.ETag, teams: make([]domain.Team, 0, len(*doc.Teams))}
	slugs, ids := map[string]bool{}, map[string]bool{}
	for i, t := range *doc.Teams {
		switch {
		case t.ID == "":
			return nil, fmt.Errorf("malformed hive response: teams[%d]: missing id", i)
		case !slugRe.MatchString(t.Slug):
			return nil, fmt.Errorf("malformed hive response: teams[%d]: invalid slug %q", i, t.Slug)
		case slugs[t.Slug] || ids[t.ID]:
			return nil, fmt.Errorf("malformed hive response: teams[%d]: duplicate team %q", i, t.Slug)
		case t.Members == nil:
			return nil, fmt.Errorf("malformed hive response: team %q: missing members", t.Slug)
		}
		slugs[t.Slug], ids[t.ID] = true, true
		team := domain.Team{ID: t.ID, Slug: t.Slug, DisplayName: t.DisplayName, Members: make([]domain.TeamMember, 0, len(*t.Members))}
		for j, m := range *t.Members {
			p := domain.Principal{Kind: m.Kind, ID: m.Principal}
			if !p.Valid() || strings.TrimSpace(p.ID) != p.ID {
				return nil, fmt.Errorf("malformed hive response: team %q: members[%d]: invalid kind or principal", t.Slug, j)
			}
			team.Members = append(team.Members, domain.TeamMember{Principal: p, Username: m.Username})
		}
		out.teams = append(out.teams, team)
	}
	return out, nil
}
