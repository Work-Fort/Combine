// Package hive keeps local copies of the team directory and the shared permission
// bundles owned by Hive.
package hive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

const (
	directoryPath  = "/v1/directory/teams"
	checkpointPath = "/v1/directory/teams/history-checkpoint"
	bundlesPath    = "/v1/policy/shared/bundles"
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

// Client fetches the team directory and permission bundles over mTLS.
type Client struct {
	cfg Config
	// url is the base URL without a slash at the end.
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
	return &Client{cfg: cfg, url: strings.TrimRight(cfg.URL, "/")}, nil
}

// directory is a validated response.
type directory struct {
	etag  string
	teams []domain.Team
	// repeated describes the projects that one team lists more than once.
	// teams has each of them once.
	repeated []string
	// tip is nil unless Hive sent all of it.
	tip *domain.TeamHistoryTip
}

// fetch returns the current directory, or nil if it still has the given ETag.
// An empty etag always fetches it.
func (c *Client) fetch(ctx context.Context, etag string) (*directory, error) {
	body, err := c.get(ctx, directoryPath, etag, "teams")
	if err != nil || body == nil {
		return nil, err
	}
	return parseDirectory(body)
}

// checkpoint returns the digest of the team history at seq.
func (c *Client) checkpoint(ctx context.Context, seq uint64) (*domain.TeamHistoryCheckpoint, error) {
	body, err := c.get(ctx, checkpointPath+"?seq="+strconv.FormatUint(seq, 10), "", "team history")
	if err != nil {
		return nil, err
	}
	var doc hivev1.TeamCreationCheckpoint
	if err := wire.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("malformed hive response: %w", err)
	}
	// Whoever asked decides what an empty or wrong field means.
	return &domain.TeamHistoryCheckpoint{
		Tip: domain.TeamHistoryTip{Epoch: doc.GetDirectoryEpoch(), Seq: doc.GetTeamCreationWatermark(), Digest: doc.GetTeamCreationDigest()},
		Seq: doc.GetSeq(), Digest: doc.GetHistoryDigest(),
	}, nil
}

// historyTip returns nil if a part is missing, as from an older Hive, or if the number
// can't be stored. The teams are still good then.
func historyTip(doc *hivev1.TeamDirectory) *domain.TeamHistoryTip {
	if doc.GetDirectoryEpoch() == "" || doc.TeamCreationWatermark == nil || doc.GetTeamCreationDigest() == "" || doc.GetTeamCreationWatermark() > math.MaxInt64 {
		return nil
	}
	return &domain.TeamHistoryTip{Epoch: doc.GetDirectoryEpoch(), Seq: doc.GetTeamCreationWatermark(), Digest: doc.GetTeamCreationDigest()}
}

// get returns the body at path, or nil if it still has the given ETag. what
// names it in errors. A 304 that names another ETag is an error.
func (c *Client) get(ctx context.Context, path, etag, what string) ([]byte, error) {
	hc, err := clienttls.NewMTLSHTTPClient(c.cfg.CertFile, c.cfg.KeyFile, c.cfg.CACertFile, requestTimeout)
	if err != nil {
		return nil, err
	}
	defer hc.CloseIdleConnections()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+path, nil)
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
		return nil, fmt.Errorf("request hive %s: %w", what, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotModified && etag != "":
		if tag := strings.Trim(strings.TrimPrefix(resp.Header.Get("ETag"), "W/"), `"`); tag != "" && tag != etag {
			return nil, errors.New("hive answered 304 for another ETag")
		}
		return nil, nil
	case resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("hive returned 403: grant Combine team:read in Hive")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("hive returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read hive %s: %w", what, err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("hive response exceeds %d bytes", maxBody)
	}
	return body, nil
}

// parseDirectory validates a whole response. Unknown fields are ignored. Proto's
// JSON leaves out empty lists, so a team's missing or null members mean an empty
// team. A missing teams list is only an empty directory if team_count is 0:
// without a count it must not read as "no teams". A Hive that does not send
// projects yet looks like one whose teams own none, and without lead_agent_ids a
// project has no Leads. A project that several teams
// list is no reason to stop every team update: policy.NewTeams gives it no owner.
// Neither is one that a team lists more than once: only its first entry is kept.
func parseDirectory(body []byte) (*directory, error) {
	var doc hivev1.TeamDirectory
	if err := wire.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("malformed hive response: %w", err)
	}
	if doc.GetEtag() == "" || strings.ContainsFunc(doc.GetEtag(), func(r rune) bool { return r <= ' ' || r == '"' || r >= 0x7f }) {
		return nil, errors.New("malformed hive response: missing or invalid etag")
	}
	if doc.TeamCount != nil {
		if int(doc.GetTeamCount()) != len(doc.GetTeams()) {
			return nil, fmt.Errorf("malformed hive response: team_count is %d, but it has %d teams", doc.GetTeamCount(), len(doc.GetTeams()))
		}
	} else if len(doc.GetTeams()) == 0 && !hasTeams(body) {
		return nil, errors.New("malformed hive response: missing teams")
	}
	out := &directory{etag: doc.GetEtag(), teams: make([]domain.Team, 0, len(doc.GetTeams())), tip: historyTip(&doc)}
	slugs, ids := map[string]bool{}, map[string]bool{}
	for i, t := range doc.GetTeams() {
		switch {
		case t.GetId() == "":
			return nil, fmt.Errorf("malformed hive response: teams[%d]: missing id", i)
		case !slugRe.MatchString(t.GetSlug()):
			return nil, fmt.Errorf("malformed hive response: teams[%d]: invalid slug %q", i, t.GetSlug())
		case slugs[t.GetSlug()] || ids[t.GetId()]:
			return nil, fmt.Errorf("malformed hive response: teams[%d]: duplicate team %q", i, t.GetSlug())
		}
		slugs[t.GetSlug()], ids[t.GetId()] = true, true
		team := domain.Team{
			ID: t.GetId(), Slug: t.GetSlug(), DisplayName: t.GetDisplayName(),
			Members:  make([]domain.TeamMember, 0, len(t.GetMembers())),
			Projects: make([]domain.TeamProject, 0, len(t.GetProjects())),

			CreatedSeq: t.GetCreatedSeq(), CreationHistoryDigest: t.GetCreationHistoryDigest(),
		}
		projects := map[string]int{} // project ID to number of entries
		for j, m := range t.GetMembers() {
			p := domain.Principal{Kind: m.GetKind(), ID: m.GetPrincipal()}
			if !p.Valid() || strings.TrimSpace(p.ID) != p.ID {
				return nil, fmt.Errorf("malformed hive response: team %q: members[%d]: invalid kind or principal", t.GetSlug(), j)
			}
			team.Members = append(team.Members, domain.TeamMember{Principal: p, Username: m.GetUsername()})
		}
		for j, p := range t.GetProjects() {
			id := p.GetId()
			if id == "" || strings.TrimSpace(id) != id {
				return nil, fmt.Errorf("malformed hive response: team %q: projects[%d]: missing or invalid id", t.GetSlug(), j)
			}
			projects[id]++
			switch projects[id] {
			case 1:
				team.Projects = append(team.Projects, domain.TeamProject{ID: id, Name: p.GetName(), LeadAgentIDs: leadIDs(p.GetLeadAgentIds())})
			case 2:
				// Which entry has the right Leads is unknown.
				i := slices.IndexFunc(team.Projects, func(p domain.TeamProject) bool { return p.ID == id })
				team.Projects[i].LeadAgentIDs = []string{}
				out.repeated = append(out.repeated, fmt.Sprintf("%s (team %s)", id, t.GetSlug()))
			}
		}
		out.teams = append(out.teams, team)
	}
	return out, nil
}

// leadIDs returns the usable IDs among ids. It is never nil, which would mean that
// Combine did not look for them.
func leadIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && strings.TrimSpace(id) == id {
			out = append(out, id)
		}
	}
	return out
}

// hasTeams reports whether body has a teams list. The decoded type can't tell
// an empty list from a missing or null one.
func hasTeams(body []byte) bool {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return false
	}
	raw, ok := doc["teams"]
	return ok && string(raw) != "null"
}
