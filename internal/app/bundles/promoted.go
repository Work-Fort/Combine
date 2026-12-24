package bundles

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ProjectNames names a project and the team that owns it, for display.
type ProjectNames struct {
	Project, TeamID, Team string
}

// Viewer is the user that a list is for, by their access at that moment.
type Viewer interface {
	// MaySee reports whether the user may see an app on a channel that has this
	// visibility.
	MaySee(c domain.WebBundleChannel, visibility string) bool
	// Names returns empty names if the project has no team.
	Names(projectID string) ProjectNames
}

// PromotedList is a checked request for one page of the promoted apps.
type PromotedList struct {
	// all is set to list every project instead of projects.
	all             bool
	projects, teams map[string]bool
	query, channel  string

	after *promotedPosition
	size  int
}

// promotedPosition is the place of an entry in the list: by title without
// regard to case, then project, app and channel.
type promotedPosition [4]string

func (p promotedPosition) compare(o promotedPosition) int { return slices.Compare(p[:], o[:]) }

// CheckPromotedList verifies a request.
func CheckPromotedList(req *combinev1.ListPromotedWebBundlesRequest) (PromotedList, error) {
	l := PromotedList{
		all: req.GetAllProjects(), projects: setOf(req.GetProjectIds()), teams: setOf(req.GetTeamIds()),
		query: fold(req.GetTitleQuery()), channel: req.GetChannel(), size: int(req.GetPageSize()),
	}
	switch {
	case l.all && len(l.projects) > 0:
		return l, refuse(CodeInvalidRequest, "all_projects and project_ids cannot be used together")
	case l.channel != "" && !channelPattern.MatchString(l.channel):
		return l, refuse(CodeInvalidRequest, "channel must be 1 to 64 lowercase letters, digits, dots, dashes or underscores")
	case l.size < 0:
		return l, refuse(CodeInvalidRequest, "page_size must not be negative")
	case l.size == 0:
		l.size = defaultPageSize
	}
	l.size = min(l.size, maxPageSize)
	var err error
	if l.after, err = parsePromotedToken(req.GetPageToken()); err != nil {
		return l, refuse(CodeInvalidRequest, "page_token is not valid")
	}
	return l, nil
}

// Promoted returns one page of what is live, one entry per app and channel.
// Everything that narrows the list applies before paging.
func (s *Service) Promoted(ctx context.Context, l PromotedList, viewer Viewer) (*combinev1.ListPromotedWebBundlesResponse, error) {
	resp := &combinev1.ListPromotedWebBundlesResponse{}
	if !l.all && len(l.projects) == 0 {
		return resp, nil
	}
	live, err := s.store.ListLiveWebBundlesOfAll(ctx, l.channel)
	if err != nil {
		return nil, err
	}
	type entry struct {
		at     promotedPosition
		bundle *domain.LiveWebBundle
		launch *combinev1.WebBundleLaunch
		names  ProjectNames
	}
	var entries []entry
	for i := range live {
		b := &live[i]
		if !l.all && !l.projects[b.ProjectID] || !viewer.MaySee(b.WebBundleChannel, b.Visibility) {
			continue
		}
		names := viewer.Names(b.ProjectID)
		if len(l.teams) > 0 && (names.TeamID == "" || !l.teams[names.TeamID]) {
			continue
		}
		launch := &combinev1.WebBundleLaunch{}
		if err := wire.Unmarshal([]byte(b.Launch), launch); err != nil {
			return nil, fmt.Errorf("decode stored launch metadata: %w", err)
		}
		title := fold(launch.GetTitle())
		if !strings.Contains(title, l.query) && !strings.Contains(fold(names.Team), l.query) {
			continue
		}
		at := promotedPosition{title, b.ProjectID, b.AppID, b.Channel}
		if l.after == nil || at.compare(*l.after) > 0 {
			entries = append(entries, entry{at, b, launch, names})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return a.at.compare(b.at) })
	if len(entries) > l.size {
		entries = entries[:l.size]
		if resp.NextPageToken, err = promotedToken(entries[l.size-1].at); err != nil {
			return nil, err
		}
	}
	for _, e := range entries {
		visibility := domain.VisibilityTeam
		if e.bundle.Visibility == domain.VisibilitySignedIn {
			visibility = domain.VisibilitySignedIn
		}
		resp.Bundles = append(resp.Bundles, &combinev1.PromotedWebBundle{
			Promotion: promotionToProto(&e.bundle.WebBundlePromotion, e.bundle.KindOr(e.bundle.Kind)), Launch: e.launch, Visibility: visibility,
			ProjectName: e.names.Project, TeamId: e.names.TeamID, TeamDisplayName: e.names.Team,
		})
	}
	return resp, nil
}

// fold makes texts that differ only in case or Unicode form equal.
func fold(s string) string { return norm.NFC.String(cases.Fold().String(s)) }

func setOf(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// promotedToken names the last entry of a page. It stays usable if that entry
// goes away.
func promotedToken(at promotedPosition) (string, error) {
	raw, err := json.Marshal(at)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

// parsePromotedToken returns nil for the first page.
func parsePromotedToken(token string) (*promotedPosition, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, err
	}
	var parts []string
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, err
	}
	if len(parts) != len(promotedPosition{}) || !idPattern.MatchString(parts[1]) || !idPattern.MatchString(parts[2]) || !channelPattern.MatchString(parts[3]) {
		return nil, errors.New("malformed page token")
	}
	return (*promotedPosition)(parts), nil
}
