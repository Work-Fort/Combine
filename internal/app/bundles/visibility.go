package bundles

import (
	"context"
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

// Visibility returns the setting of a channel. If nobody ever changed it, that
// is "team" with revision 0.
func (s *Service) Visibility(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	return visibility(ctx, s.store, c)
}

func visibility(ctx context.Context, st domain.WebBundleStore, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	v, err := st.GetWebBundleVisibility(ctx, c)
	if errors.Is(err, domain.ErrNotFound) {
		return &domain.WebBundleVisibility{WebBundleChannel: c, Visibility: domain.VisibilityTeam}, nil
	}
	return v, err
}

// SetVisibility changes the setting of a channel for the person with the subject
// by. Setting what already applies changes nothing. CheckVisibility must have
// accepted the values.
func (s *Service) SetVisibility(ctx context.Context, c domain.WebBundleChannel, value, by, byName string) (*domain.WebBundleVisibility, error) {
	var now *domain.WebBundleVisibility
	var old string
	err := s.locked(ctx, func(tx domain.Store) error {
		var err error
		if now, err = visibility(ctx, tx, c); err != nil {
			return err
		}
		if old = now.Visibility; old == value {
			return nil
		}
		now = &domain.WebBundleVisibility{
			WebBundleChannel: c, Revision: now.Revision + 1, Visibility: value,
			ChangedBy: by, ChangedByName: byName, ChangedAt: s.now().UTC().Truncate(time.Second),
		}
		return tx.CreateWebBundleVisibility(ctx, now)
	})
	if err != nil {
		return nil, err
	}
	if old != value {
		s.logger.Info("changed who may open a web bundle channel", "project", c.ProjectID, "app", c.AppID, "channel", c.Channel,
			"old", old, "new", value, "principal", by)
	}
	return now, nil
}
