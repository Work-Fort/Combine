package bundles

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

var channelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// CheckChannel verifies the names of a channel, which say what the caller needs
// permission for.
func CheckChannel(c domain.WebBundleChannel) error {
	switch {
	case !idPattern.MatchString(c.ProjectID):
		return refuse(CodeInvalidRequest, "project_id must be 1 to 128 letters, digits, dots, dashes or underscores")
	case !idPattern.MatchString(c.AppID):
		return refuse(CodeInvalidRequest, "app_id must be 1 to 128 letters, digits, dots, dashes or underscores")
	case !channelPattern.MatchString(c.Channel):
		return refuse(CodeInvalidRequest, "channel must be 1 to 64 lowercase letters, digits, dots, dashes or underscores")
	}
	return nil
}

// CheckRelease verifies the form of a promotion target and returns the channel
// that the caller needs permission for.
func CheckRelease(t *combinev1.WebBundleReleaseTarget) (domain.WebBundleChannel, error) {
	channel := channelOf(t)
	if _, err := checkAppID(t); err != nil {
		return channel, err
	}
	if err := CheckChannel(channel); err != nil {
		return channel, err
	}
	var err error
	switch {
	case !commitPattern.MatchString(t.GetSourceSha()):
		err = refuse(CodeInvalidRequest, "source_sha must be a full lowercase commit SHA")
	case !sha256Pattern.MatchString(t.GetDigest()):
		err = refuse(CodeInvalidRequest, "digest must be 64 lowercase hex characters")
	case t.ExpectedPriorRevision == nil || t.GetExpectedPriorRevision() < 0:
		err = refuse(CodeInvalidRequest, "expected_prior_revision is required; it is 0 if nothing was ever promoted on the channel")
	}
	return channel, err
}

func channelOf(t *combinev1.WebBundleReleaseTarget) domain.WebBundleChannel {
	return domain.WebBundleChannel{ProjectID: t.GetProjectId(), AppID: appID(t), Channel: t.GetChannel()}
}

// Promote makes a build live on a channel for the caller with the subject by.
// Rolling back is promoting an older build. Repeating the request that made the
// live revision changes nothing. CheckRelease must have accepted target.
func (s *Service) Promote(ctx context.Context, target *combinev1.WebBundleReleaseTarget, by string) (*combinev1.WebBundlePromotion, error) {
	channel, prior := channelOf(target), target.GetExpectedPriorRevision()
	var live *domain.WebBundlePromotion
	var kind string
	promoted := false
	err := s.locked(ctx, func(tx domain.Store) error {
		ok, err := tx.HasWebBundleReceipt(ctx, channel.ProjectID, channel.AppID, target.GetSourceSha(), target.GetDigest())
		if err != nil {
			return err
		}
		if !ok {
			return refuse(CodeNoReceipt, "this app has no uploaded build with this source SHA and digest")
		}
		setting, err := visibility(ctx, tx, channel)
		if err != nil {
			return err
		}
		kind = setting.Kind
		live, err = tx.GetWebBundlePromotion(ctx, channel)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		var revision int64
		if live != nil {
			revision = live.Revision
			if revision-1 == prior && live.SourceSHA == target.GetSourceSha() && live.Digest == target.GetDigest() {
				return nil
			}
		}
		if revision != prior {
			refused := &Error{Code: CodeStaleRevision, Message: fmt.Sprintf("the channel is at revision %d, not %d", revision, prior)}
			if live != nil {
				refused.Current = promotionToProto(live, kind)
			}
			return refused
		}
		if err := s.checkFiles(ctx, tx, channel, target.GetDigest()); err != nil {
			return err
		}
		live = &domain.WebBundlePromotion{
			WebBundleChannel: channel, Revision: revision + 1, SourceSHA: target.GetSourceSha(), Digest: target.GetDigest(),
			PromotedBy: by, PromotedAt: s.now().UTC().Truncate(time.Second),
		}
		promoted = true
		return tx.CreateWebBundlePromotion(ctx, live)
	})
	if err != nil {
		return nil, err
	}
	if promoted {
		s.wakeBackup()
		s.logger.Info("promoted a web bundle", "project", live.ProjectID, "app", live.AppID, "channel", live.Channel,
			"revision", live.Revision, "source_sha", live.SourceSHA, "digest", live.Digest, "principal", by)
	}
	return promotionToProto(live, kind), nil
}

// checkFiles refuses a build that lacks files on disk, as it does after a restore
// from a backup, which has the files of promoted builds only.
func (s *Service) checkFiles(ctx context.Context, tx domain.Store, c domain.WebBundleChannel, digest string) error {
	b, err := tx.GetWebBundleOfApp(ctx, c.ProjectID, c.AppID, digest)
	if err != nil {
		return err
	}
	var m combinev1.WebBundleManifest
	if err := wire.Unmarshal([]byte(b.Manifest), &m); err != nil {
		return fmt.Errorf("decode the stored manifest of %s: %w", digest, err)
	}
	missing := 0
	for _, f := range m.GetFiles() {
		ok, err := s.onDisk(c.ProjectID, domain.WebBundleContent{SHA256: f.GetSha256(), Size: f.GetSize()})
		if err != nil {
			return err
		}
		if !ok {
			missing++
		}
	}
	if missing > 0 {
		return refuse(CodeNoReceipt, "%d of %d files of this build are missing or damaged; upload the build again with a new job", missing, len(m.GetFiles()))
	}
	return nil
}

// Promotion returns the build that is live on a channel, or an Error with
// CodeNotPromoted.
func (s *Service) Promotion(ctx context.Context, c domain.WebBundleChannel) (*combinev1.WebBundlePromotion, error) {
	p, err := s.store.GetWebBundlePromotion(ctx, c)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, refuse(CodeNotPromoted, "nothing was ever promoted on this channel")
	}
	if err != nil {
		return nil, err
	}
	setting, err := s.Visibility(ctx, c)
	if err != nil {
		return nil, err
	}
	return promotionToProto(p, setting.Kind), nil
}

func promotionToProto(p *domain.WebBundlePromotion, kind string) *combinev1.WebBundlePromotion {
	return &combinev1.WebBundlePromotion{
		ProjectId: p.ProjectID, AppId: p.AppID, GameId: p.AppID, Channel: p.Channel, Digest: p.Digest, Revision: p.Revision,
		SourceSha: p.SourceSHA, PromotedAt: timestamppb.New(p.PromotedAt), Kind: KindToProto(kind),
	}
}
