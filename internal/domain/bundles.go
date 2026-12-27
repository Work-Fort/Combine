package domain

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/dustin/go-humanize"
)

// SettingWebBundleBudget is the space that all web bundles together may use,
// counting uploads in progress.
const SettingWebBundleBudget = "web_bundle_budget"

// DefaultWebBundleBudget applies until an administrator sets the budget.
const DefaultWebBundleBudget = "100GiB"

// LocalWebBundleBudget is the default in local mode, which runs on a personal
// computer.
const LocalWebBundleBudget = "20GiB"

const (
	// SettingWebBundleCleanupSchedule says when unneeded web bundles are removed.
	SettingWebBundleCleanupSchedule = "web_bundle_cleanup_schedule"
	// SettingWebBundleKeepUnpromoted is how many builds of each app the cleanup
	// keeps besides those that were ever promoted.
	SettingWebBundleKeepUnpromoted = "web_bundle_keep_unpromoted"
	// DefaultWebBundleKeepUnpromoted applies until an administrator sets it.
	DefaultWebBundleKeepUnpromoted = 20
	// MaxWebBundleKeepUnpromoted is the most that may be set. The least is 1, so
	// that the newest build can still be promoted.
	MaxWebBundleKeepUnpromoted = 10000
)

// ParseWebBundleBudget returns the bytes of a budget such as 100GiB, or of a
// plain number of bytes. 0 refuses every upload that needs space.
func ParseWebBundleBudget(v string) (int64, error) {
	n, err := humanize.ParseBytes(v)
	if err != nil || n > 1<<60 {
		return 0, fmt.Errorf("must be a size from 0 to 1EiB, such as 100GiB")
	}
	return int64(n), nil
}

// FormatWebBundleBudget returns a budget in the largest unit that keeps it exact.
func FormatWebBundleBudget(n int64) string {
	for _, u := range []struct {
		name string
		size int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}} {
		if n > 0 && n%u.size == 0 {
			return strconv.FormatInt(n/u.size, 10) + u.name
		}
	}
	return strconv.FormatInt(n, 10)
}

// WebBundleJob names the upload of a trusted build job. A job uploads at most
// one bundle per app.
type WebBundleJob struct {
	ProjectID, AppID, JobID string
}

// WebBundleUploader says who uploads a bundle. It never changes after an upload
// began.
type WebBundleUploader struct {
	// Caller is the subject of the caller that began the upload, the only one
	// that may continue it. It is empty for uploads from before it was recorded.
	Caller string
	// Owner is whom the caller uploads for. It is zero if that is the caller.
	Owner Principal
}

// WebBundleUpload is an upload in progress. It reserves the space of its files
// that are not stored yet.
type WebBundleUpload struct {
	ID string
	WebBundleJob
	WebBundleUploader
	SourceSHA string
	Digest    string
	// Manifest is the ProtoJSON of the WebBundleManifest.
	Manifest  string
	CreatedAt time.Time
	ExpiresAt time.Time
	// Files lists each distinct content once, sorted by SHA-256.
	Files []WebBundleContent
}

// WebBundleContent is one distinct file content of an upload.
type WebBundleContent struct {
	SHA256 string
	Size   int64
	// Stored is set if the project has the content. It is only read.
	Stored bool
}

// WebBundle is a complete, immutable bundle of a project.
type WebBundle struct {
	ProjectID string
	Digest    string
	Manifest  string
	CreatedAt time.Time
}

// WebBundleReceipt proves that the bundle of a job was checked and stored.
type WebBundleReceipt struct {
	WebBundleJob
	WebBundleUploader
	UploadID   string
	SourceSHA  string
	Digest     string
	UploadedAt time.Time
}

// WebBundleChannel names a channel of an app, on which one build is live.
type WebBundleChannel struct {
	ProjectID, AppID, Channel string
}

// WebBundlePromotion is one revision of a channel: the build that was made live.
// The highest revision is the live one; the others are its history.
type WebBundlePromotion struct {
	WebBundleChannel
	// Revision starts at 1 and goes up by 1.
	Revision  int64
	SourceSHA string
	Digest    string
	// PromotedBy is the subject of the caller.
	PromotedBy string
	PromotedAt time.Time
}

// Who may open the builds that are or were promoted on a channel. Read any other
// value as VisibilityTeam.
const (
	// VisibilityTeam means the members of the team that owns the project.
	VisibilityTeam = "team"
	// VisibilitySignedIn means every signed-in user.
	VisibilitySignedIn = "signed_in"
)

// What a channel is for.
const (
	// ChannelRelease has builds for the users of the app.
	ChannelRelease = "release"
	// ChannelTest has builds to try out. It can't have VisibilitySignedIn.
	ChannelTest = "test"
)

// KindOr returns what the channel is for, given the stored value: that value,
// or the default of the channel if it is empty. An unknown value is ChannelTest.
func (c WebBundleChannel) KindOr(stored string) string {
	if stored == ChannelRelease || stored == "" && c.Channel == "live" {
		return ChannelRelease
	}
	return ChannelTest
}

// WebBundleVisibility is one change of who may open the builds of a channel, or
// of what the channel is for. The highest revision applies; the others are its history.
type WebBundleVisibility struct {
	WebBundleChannel
	// Revision starts at 1 and goes up by 1.
	Revision   int64
	Visibility string
	// Kind is empty in the store if nobody ever set it; see KindOr.
	Kind string
	// ChangedBy is the OIDC subject of the person, and ChangedByName their
	// username at the time, for display only.
	ChangedBy, ChangedByName string
	ChangedAt                time.Time
}

// LiveWebBundle is the live build of a channel with what a list shows of it.
type LiveWebBundle struct {
	WebBundlePromotion
	// Launch is the ProtoJSON of the WebBundleLaunch.
	Launch string
	// Visibility and Kind are empty if nobody ever set them.
	Visibility, Kind string
}

// WebBundleBuild is a bundle as a build of one app. Apps of a project that
// uploaded the same content share the bundle.
type WebBundleBuild struct {
	ProjectID, AppID, Digest string
	// UploadedAt is when a job last uploaded it for the app.
	UploadedAt time.Time
}

// WebBundleReceiptPosition is the place of a receipt in the list of an app.
type WebBundleReceiptPosition struct {
	UploadedAt    time.Time
	Digest, JobID string
}

// WebBundleStore persists private web bundles. File contents are objects,
// shared by the bundles of one project. Getters return ErrNotFound.
type WebBundleStore interface {
	// LockWebBundles makes other transactions that call it wait until this one
	// ends. Everything that changes bundles or their files on disk holds it.
	LockWebBundles(ctx context.Context) error

	GetWebBundleReceipt(ctx context.Context, job WebBundleJob) (*WebBundleReceipt, error)
	GetWebBundleReceiptByUpload(ctx context.Context, uploadID string) (*WebBundleReceipt, error)
	CreateWebBundleReceipt(ctx context.Context, r *WebBundleReceipt) error
	// CreateWebBundle records a bundle and the contents it uses. It does
	// nothing if the project already has the bundle.
	CreateWebBundle(ctx context.Context, b *WebBundle, contents []WebBundleContent) error
	// GetWebBundleOfApp returns a bundle only if a receipt binds the project, the
	// app and the digest.
	GetWebBundleOfApp(ctx context.Context, projectID, appID, digest string) (*WebBundle, error)

	// HasWebBundleReceipt reports whether any job has a receipt for this build of
	// an app.
	HasWebBundleReceipt(ctx context.Context, projectID, appID, sourceSHA, digest string) (bool, error)

	// ListWebBundleReceipts returns up to limit receipts of an app, newest upload
	// first, then by digest and job. after is the last one of the previous page,
	// or nil.
	ListWebBundleReceipts(ctx context.Context, projectID, appID string, after *WebBundleReceiptPosition, limit int) ([]WebBundleReceipt, error)
	// ListLiveWebBundles returns the live build of each channel of an app, sorted
	// by channel.
	ListLiveWebBundles(ctx context.Context, projectID, appID string) ([]WebBundlePromotion, error)

	// ListLiveWebBundlesOfAll returns the live build of each channel of every app,
	// in no particular order, or only those on channel if it is not empty.
	ListLiveWebBundlesOfAll(ctx context.Context, channel string) ([]LiveWebBundle, error)

	// GetWebBundlePromotion returns the live build of a channel.
	GetWebBundlePromotion(ctx context.Context, c WebBundleChannel) (*WebBundlePromotion, error)
	// CreateWebBundlePromotion adds a revision. It returns ErrAlreadyExists if
	// the channel has that revision.
	CreateWebBundlePromotion(ctx context.Context, p *WebBundlePromotion) error
	// ListPromotedWebBundles returns, once each, the bundles that are live on any
	// channel and those to roll back to: per channel the last one promoted that
	// differs from the live one.
	ListPromotedWebBundles(ctx context.Context) ([]WebBundle, error)

	// GetWebBundleVisibility returns the setting that applies to a channel.
	GetWebBundleVisibility(ctx context.Context, c WebBundleChannel) (*WebBundleVisibility, error)
	// CreateWebBundleVisibility adds a revision. It returns ErrAlreadyExists if
	// the channel has that revision.
	CreateWebBundleVisibility(ctx context.Context, v *WebBundleVisibility) error
	// IsWebBundleOpen reports whether a build is or was promoted on a channel of
	// its app that now has VisibilitySignedIn.
	IsWebBundleOpen(ctx context.Context, projectID, appID, digest string) (bool, error)

	// ListRemovableWebBundles returns the builds, oldest first, that were never
	// promoted on any channel of their app and are not among the keep newest
	// such builds of it.
	ListRemovableWebBundles(ctx context.Context, keep int) ([]WebBundleBuild, error)
	// DeleteWebBundleOfApp deletes the receipts of a build. If no other app has
	// the bundle, it deletes that too and returns the deleted objects: those
	// that no other bundle and no upload uses.
	DeleteWebBundleOfApp(ctx context.Context, projectID, appID, digest string) ([]WebBundleContent, error)

	GetWebBundleUpload(ctx context.Context, id string) (*WebBundleUpload, error)
	GetWebBundleUploadByJob(ctx context.Context, job WebBundleJob) (*WebBundleUpload, error)
	CreateWebBundleUpload(ctx context.Context, u *WebBundleUpload) error
	ExtendWebBundleUpload(ctx context.Context, id string, expiresAt time.Time) error
	DeleteWebBundleUpload(ctx context.Context, id string) error
	// ListExpiredWebBundleUploads returns the IDs of uploads that expired at now.
	ListExpiredWebBundleUploads(ctx context.Context, now time.Time) ([]string, error)

	HasWebBundleObject(ctx context.Context, projectID, sha256 string) (bool, error)
	// CreateWebBundleObject does nothing if the object exists.
	CreateWebBundleObject(ctx context.Context, projectID, sha256 string, size int64, at time.Time) error
	DeleteWebBundleObject(ctx context.Context, projectID, sha256 string) error
	// DeleteUnusedWebBundleObject deletes an object that no bundle and no upload
	// uses.
	DeleteUnusedWebBundleObject(ctx context.Context, projectID, sha256 string) error
	// WebBundleUsage returns the bytes stored plus those that uploads reserve.
	WebBundleUsage(ctx context.Context) (int64, error)
}

// WebBundleCoverType returns the media type of an image that may be a cover, by
// the first bytes of its content, or "" for anything else. 14 bytes are enough.
func WebBundleCoverType(head []byte) string {
	has := func(at int, magic string) bool {
		return len(head) >= at+len(magic) && string(head[at:at+len(magic)]) == magic
	}
	switch {
	case has(0, "\x89PNG\r\n\x1a\n"):
		return "image/png"
	case has(0, "\xff\xd8\xff"):
		return "image/jpeg"
	case has(0, "RIFF") && has(8, "WEBPVP"):
		return "image/webp"
	}
	return ""
}
