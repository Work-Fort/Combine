package storageusage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	serviceName = "combine"

	// KindRepository is the kind of the bucket of a Git repository with its LFS
	// objects. Its ID is that of the repository.
	KindRepository = "repository"
	// KindBundle is the kind of the bucket of all web bundles of an app. Its ID is
	// "<project ID>/<app ID>".
	KindBundle = "bundle"
	// KindAppState is the kind of the bucket of what an app stores for the caller.
	// Its ID is "<project ID>/<app ID>".
	KindAppState = "app_state"

	defaultPageSize = 50
	maxPageSize     = 200
)

// ErrInvalid is returned for a request that breaks the contract. The text after it is
// for the caller.
var ErrInvalid = errors.New("invalid request")

// Viewer is what a caller may learn.
type Viewer struct {
	// ID is who the caller is. A page token works only for the same ID.
	ID string
	// ServiceAdmin may read the totals of the service, and may learn what other
	// buckets refer to, also those that they can't read. It must depend on nothing
	// but the caller's permissions.
	ServiceAdmin bool
	ReadsRepo    func(name string) bool
	ReadsApp     func(App) bool
	// AppStateUser is the user whose app state the caller may see, or "" for none. It
	// must be the subject of a person who signed in, and is only ever the caller:
	// administrators don't see the app state of others either.
	AppStateUser string
}

// Report returns the answer for a viewer. It returns ErrInvalid for a request that
// breaks the contract.
func (s *Service) Report(ctx context.Context, v Viewer, req *commonv1.GetStorageUsageRequest) (*commonv1.StorageUsage, error) {
	size := int(req.GetPageSize())
	switch {
	case size < 0:
		return nil, fmt.Errorf("%w: page_size must not be negative", ErrInvalid)
	case size == 0:
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	var after *position
	if token := req.GetPageToken(); token != "" {
		p, ok := s.tokens.open(token, v.ID, req.GetBucketKind())
		if !ok {
			return nil, fmt.Errorf("%w: page_token is not valid", ErrInvalid)
		}
		after = &p
	}

	c, err := s.latest(ctx)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return &commonv1.StorageUsage{
			Service: serviceName, AsOf: timestamppb.New(s.now()), FortTotalsWithheld: !v.ServiceAdmin,
			Incomplete: true, IncompleteReason: commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_COUNTING,
		}, nil
	}
	// Names are read now, because rights depend on them and a repository may have
	// been renamed or deleted since the count.
	repos, err := s.store.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}

	out := &commonv1.StorageUsage{Service: serviceName, AsOf: timestamppb.New(c.asOf)}
	buckets, visible := c.visible(v, repos)
	out.VisibleLiveBytes = visible
	unread := visible == nil
	if v.ServiceAdmin {
		out.FortTotals = c.totals()
		unread = unread || out.FortTotals.LiveBytes == nil || out.FortTotals.PendingGcBytes == nil
	} else {
		out.FortTotalsWithheld = true
	}
	switch {
	case unread:
		out.Incomplete, out.IncompleteReason = true, commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_STORAGE_UNAVAILABLE
	case s.now().Sub(c.asOf) > staleAfter:
		out.Incomplete, out.IncompleteReason = true, commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_STALE
	}

	buckets = slices.DeleteFunc(buckets, func(b *commonv1.StorageBucket) bool {
		return req.GetBucketKind() != "" && b.GetKind() != req.GetBucketKind() ||
			after != nil && comparePositions(positionOf(b), *after) <= 0
	})
	slices.SortFunc(buckets, func(a, b *commonv1.StorageBucket) int { return comparePositions(positionOf(a), positionOf(b)) })
	if len(buckets) > size {
		buckets = buckets[:size]
		out.NextPageToken = s.tokens.seal(positionOf(buckets[size-1]), v.ID, req.GetBucketKind())
	}
	out.Buckets = buckets
	return out, nil
}

// totals returns the counts of the whole service. Backups are made outside of
// Combine, so it doesn't know their size.
func (c *count) totals() *commonv1.StorageTotals {
	live, known := int64(0), true
	for _, r := range c.repos {
		if r.size == nil {
			known = false
			continue
		}
		live += *r.size
	}
	var cleanable int64
	for _, o := range c.objects {
		live += o.size
		if !anyKept(o.users) {
			cleanable += o.size
		}
	}
	pending := &c.pending
	if c.appState != nil {
		size, ok := c.appState.live()
		live, known = live+size, known && ok
		if pending = c.appState.Pending; pending != nil {
			pending = proto.Int64(*pending + c.pending)
		}
	}
	t := &commonv1.StorageTotals{PendingGcBytes: pending}
	// The sum of only a part would pass for the usage.
	if known {
		t.LiveBytes = &live
	}
	if !c.cleanupUnknown {
		t.EstimatedReclaimableBytes = &cleanable
	}
	return t
}

// visible returns the buckets that v may read, in no particular order, and the size
// of what is in them, each file once. The size is nil if one of them is unknown.
func (c *count) visible(v Viewer, repos []*domain.Repo) (buckets []*commonv1.StorageBucket, live *int64) {
	names := make(map[int64]string, len(repos))
	for _, r := range repos {
		names[r.ID] = r.Name
	}
	total, known := int64(0), true
	for _, r := range c.repos {
		name, exists := names[r.id]
		if !exists || !v.ReadsRepo(name) {
			continue
		}
		// Combine has no cleanup for repositories, so nothing says what one would free.
		b := &commonv1.StorageBucket{Kind: KindRepository, Id: strconv.FormatInt(r.id, 10), Name: name}
		if r.size != nil {
			b.LiveBytes = proto.Int64(*r.size)
			total += *r.size
		} else {
			known = false
		}
		buckets = append(buckets, b)
	}

	reads := make(map[App]bool)
	for app, size := range c.apps() {
		if !v.ReadsApp(app) {
			continue
		}
		reads[app] = true
		b := &commonv1.StorageBucket{Kind: KindBundle, Id: app.ProjectID + "/" + app.ID, Name: app.ID, LiveBytes: &size}
		// Files that an app shares with a hidden one don't count here, so the number
		// could give the hidden one away. Only the viewer's rights may decide whether
		// it is sent. They include cleaning up web bundles.
		if v.ServiceAdmin && !c.cleanupUnknown {
			b.EstimatedReclaimableBytes = proto.Int64(c.cleanable(app))
		}
		buckets = append(buckets, b)
	}
	for _, o := range c.objects {
		if slices.ContainsFunc(o.users, func(u user) bool { return reads[u.app] }) {
			total += o.size
		}
	}
	if c.appState != nil && v.AppStateUser != "" {
		own, size, ok := c.appState.visible(v.AppStateUser)
		buckets = append(buckets, own...)
		total, known = total+size, known && ok
	}
	if !known {
		return buckets, nil
	}
	return buckets, &total
}

// position is the place of a bucket in the list. Size is nil if it is unknown.
type position struct {
	Size *int64 `json:"s,omitempty"`
	Kind string `json:"k"`
	ID   string `json:"i"`
}

func positionOf(b *commonv1.StorageBucket) position {
	return position{Size: b.LiveBytes, Kind: b.GetKind(), ID: b.GetId()}
}

// comparePositions sorts the largest first and unknown sizes last.
func comparePositions(a, b position) int {
	bySize := 0
	switch {
	case a.Size != nil && b.Size != nil:
		bySize = cmp.Compare(*b.Size, *a.Size)
	case a.Size != nil:
		bySize = -1
	case b.Size != nil:
		bySize = 1
	}
	return cmp.Or(bySize, cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}
