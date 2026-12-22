package bundles

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	defaultPageSize = 50
	maxPageSize     = 500
)

// BuildList is a checked request for one page of the builds of an app.
type BuildList struct {
	ProjectID, AppID string

	after *domain.WebBundleReceiptPosition
	size  int
}

// CheckBuildList verifies a request and returns it with the project and app
// that the caller needs permission for.
func CheckBuildList(req *combinev1.ListWebBundleBuildsRequest) (BuildList, error) {
	l := BuildList{ProjectID: req.GetProjectId(), size: int(req.GetPageSize())}
	var err error
	if l.AppID, err = checkAppID(req); err != nil {
		return l, err
	}
	switch {
	case !idPattern.MatchString(l.ProjectID):
		return l, refuse(CodeInvalidRequest, "project_id must be 1 to 128 letters, digits, dots, dashes or underscores")
	case l.size < 0:
		return l, refuse(CodeInvalidRequest, "page_size must not be negative")
	case l.size == 0:
		l.size = defaultPageSize
	}
	l.size = min(l.size, maxPageSize)
	if l.after, err = parsePageToken(req.GetPageToken()); err != nil {
		return l, refuse(CodeInvalidRequest, "page_token is not valid")
	}
	return l, nil
}

// Builds returns one page of the stored builds of an app, one per receipt and
// the newest upload first. It returns ErrNotFound for an app without any.
func (s *Service) Builds(ctx context.Context, l BuildList) (*combinev1.ListWebBundleBuildsResponse, error) {
	// One more than the page tells whether there is another.
	receipts, err := s.store.ListWebBundleReceipts(ctx, l.ProjectID, l.AppID, l.after, l.size+1)
	if err != nil {
		return nil, err
	}
	if len(receipts) == 0 && l.after == nil {
		return nil, ErrNotFound
	}
	promotions, err := s.store.ListLiveWebBundles(ctx, l.ProjectID, l.AppID)
	if err != nil {
		return nil, err
	}
	type build struct{ sourceSHA, digest string }
	channels := map[build][]string{}
	for _, p := range promotions {
		b := build{p.SourceSHA, p.Digest}
		channels[b] = append(channels[b], p.Channel)
	}

	resp := &combinev1.ListWebBundleBuildsResponse{}
	if len(receipts) > l.size {
		receipts = receipts[:l.size]
		resp.NextPageToken = pageToken(&receipts[l.size-1])
	}
	for i := range receipts {
		r := &receipts[i]
		resp.Builds = append(resp.Builds, &combinev1.WebBundleBuild{
			Receipt: toProto(r), LiveChannels: channels[build{r.SourceSHA, r.Digest}],
		})
	}
	return resp, nil
}

// pageToken names the last receipt of a page. It stays usable if that build is
// removed.
func pageToken(r *domain.WebBundleReceipt) string {
	return base64.RawURLEncoding.EncodeToString([]byte(
		strconv.FormatInt(r.UploadedAt.Unix(), 10) + " " + r.Digest + " " + r.JobID))
}

// parsePageToken returns nil for the first page.
func parsePageToken(token string) (*domain.WebBundleReceiptPosition, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(raw), " ")
	if len(parts) != 3 || !sha256Pattern.MatchString(parts[1]) || !jobPattern.MatchString(parts[2]) {
		return nil, errors.New("malformed page token")
	}
	at, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, err
	}
	return &domain.WebBundleReceiptPosition{UploadedAt: time.Unix(at, 0).UTC(), Digest: parts[1], JobID: parts[2]}, nil
}
