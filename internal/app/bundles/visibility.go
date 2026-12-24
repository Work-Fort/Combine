package bundles

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// CheckVisibility verifies the form of a change of visibility and returns the
// channel that the caller must be allowed to change.
func CheckVisibility(req *combinev1.SetWebBundleVisibilityRequest) (domain.WebBundleChannel, error) {
	channel := domain.WebBundleChannel{ProjectID: req.GetProjectId(), AppID: appID(req), Channel: req.GetChannel()}
	if _, err := checkAppID(req); err != nil {
		return channel, err
	}
	if err := CheckChannel(channel); err != nil {
		return channel, err
	}
	switch req.GetVisibility() {
	case domain.VisibilityTeam, domain.VisibilitySignedIn:
		return channel, nil
	}
	return channel, refuse(CodeInvalidRequest, "visibility must be %s or %s", domain.VisibilityTeam, domain.VisibilitySignedIn)
}

// CheckKind returns the kind that a change of visibility asks for, or "" to
// leave it as it is. body is the JSON of req: decoding drops the name of a kind
// that it doesn't know, which would pass for a request without one.
func CheckKind(body []byte, req *combinev1.SetWebBundleVisibilityRequest) (string, error) {
	switch req.GetKind() {
	case combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_RELEASE:
		return domain.ChannelRelease, nil
	case combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_TEST:
		return domain.ChannelTest, nil
	case combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_UNSPECIFIED:
		// A map, because a struct would also match the name in another case.
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			return "", refuse(CodeInvalidRequest, "the body must be a JSON object")
		}
		switch fields["kind"] {
		case nil, float64(0), req.GetKind().String():
			return "", nil
		}
	}
	return "", refuse(CodeInvalidRequest, "kind must be %s or %s, or left out to keep it",
		combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_RELEASE, combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_TEST)
}

// KindToProto converts the kind of a channel.
func KindToProto(kind string) combinev1.WebBundleChannelKind {
	if kind == domain.ChannelRelease {
		return combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_RELEASE
	}
	return combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_TEST
}

// Visibility returns the setting of a channel, always with its kind. If nobody
// ever changed it, that is "team" with revision 0.
func (s *Service) Visibility(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	return visibility(ctx, s.store, c)
}

func visibility(ctx context.Context, st domain.WebBundleStore, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	v, err := st.GetWebBundleVisibility(ctx, c)
	if errors.Is(err, domain.ErrNotFound) {
		return &domain.WebBundleVisibility{WebBundleChannel: c, Visibility: domain.VisibilityTeam, Kind: c.KindOr("")}, nil
	}
	if err != nil {
		return nil, err
	}
	v.Kind = c.KindOr(v.Kind)
	return v, nil
}

// SetVisibility changes the setting of a channel for the person with the subject
// by, and its kind unless that is empty. Setting what already applies changes
// nothing. What would open a test channel to everyone signed in is refused with
// CodeTestChannel. CheckVisibility and CheckKind must have accepted the values.
func (s *Service) SetVisibility(ctx context.Context, c domain.WebBundleChannel, value, kind, by, byName string) (*domain.WebBundleVisibility, error) {
	var old, now *domain.WebBundleVisibility
	err := s.locked(ctx, func(tx domain.Store) error {
		var err error
		if old, err = visibility(ctx, tx, c); err != nil {
			return err
		}
		now = old
		newKind := kind
		if newKind == "" {
			newKind = old.Kind
		}
		if newKind == domain.ChannelTest && value == domain.VisibilitySignedIn {
			return refuse(CodeTestChannel, "a test channel is only for the team; only a release channel can be %s", domain.VisibilitySignedIn)
		}
		if old.Visibility == value && old.Kind == newKind {
			return nil
		}
		now = &domain.WebBundleVisibility{
			WebBundleChannel: c, Revision: old.Revision + 1, Visibility: value, Kind: newKind,
			ChangedBy: by, ChangedByName: byName, ChangedAt: s.now().UTC().Truncate(time.Second),
		}
		return tx.CreateWebBundleVisibility(ctx, now)
	})
	if err != nil {
		return nil, err
	}
	if now != old {
		s.logger.Info("changed a web bundle channel", "project", c.ProjectID, "app", c.AppID, "channel", c.Channel,
			"old", old.Visibility, "new", value, "old_kind", old.Kind, "new_kind", now.Kind, "principal", by)
	}
	return now, nil
}
