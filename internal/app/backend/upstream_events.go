package backend

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const maxReleaseWorkflowLen = 200

// ErrInvalidSetting indicates a rejected server setting value.
var ErrInvalidSetting = domain.ErrInvalidSetting

// UpstreamEventSettings are the server-wide settings of the event poller.
type UpstreamEventSettings struct {
	// PollInterval is how often each repository is polled; 0 disables polling.
	PollInterval time.Duration
	// RetentionDays is how long events are kept; 0 keeps them forever.
	RetentionDays int
}

func (s UpstreamEventSettings) validate() error {
	if err := domain.ValidateUpstreamEventsPollInterval(s.PollInterval); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSetting, err)
	}
	if s.RetentionDays < 0 || s.RetentionDays > domain.MaxUpstreamEventsRetentionDays {
		return fmt.Errorf("%w: retention must be between 0 (forever) and %d days", ErrInvalidSetting, domain.MaxUpstreamEventsRetentionDays)
	}
	return nil
}

// UpstreamEventSettings reads the poller settings from the database. Missing
// values fall back to defaults; malformed ones are an error.
func (d *Backend) UpstreamEventSettings(ctx context.Context) (UpstreamEventSettings, error) {
	s := UpstreamEventSettings{
		PollInterval:  domain.DefaultUpstreamEventsPollInterval,
		RetentionDays: domain.DefaultUpstreamEventsRetentionDays,
	}
	raw, err := d.store.GetSetting(ctx, domain.SettingUpstreamEventsPollInterval)
	if err == nil {
		s.PollInterval, err = time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return s, fmt.Errorf("%w: %s %q", ErrInvalidSetting, domain.SettingUpstreamEventsPollInterval, raw)
		}
	} else if !errors.Is(err, domain.ErrNotFound) {
		return s, err
	}
	raw, err = d.store.GetSetting(ctx, domain.SettingUpstreamEventsRetentionDays)
	if err == nil {
		s.RetentionDays, err = strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return s, fmt.Errorf("%w: %s %q", ErrInvalidSetting, domain.SettingUpstreamEventsRetentionDays, raw)
		}
	} else if !errors.Is(err, domain.ErrNotFound) {
		return s, err
	}
	return s, s.validate()
}

// SetUpstreamEventSettings validates and stores the poller settings. A running
// daemon picks them up without a restart.
func (d *Backend) SetUpstreamEventSettings(ctx context.Context, actor domain.SettingActor, s UpstreamEventSettings) error {
	return d.cfg.Settings.Set(ctx, actor, map[string]string{
		domain.SettingUpstreamEventsPollInterval:  s.PollInterval.String(),
		domain.SettingUpstreamEventsRetentionDays: strconv.Itoa(s.RetentionDays),
	})
}

// UpstreamEvents returns a page of the repository's upstream event feed.
func (d *Backend) UpstreamEvents(ctx context.Context, name string, after int64, limit int) (*domain.UpstreamEventPage, error) {
	repo, err := d.Repository(ctx, name)
	if err != nil {
		return nil, err
	}
	return d.store.ListUpstreamEvents(ctx, repo.ID, after, limit)
}

// UpstreamPollStates returns the last poll status of each event source.
func (d *Backend) UpstreamPollStates(ctx context.Context, repo *domain.Repo) ([]*domain.UpstreamPollState, error) {
	return d.store.ListUpstreamPollStates(ctx, repo.ID)
}

// sameForgeRepo reports whether two upstream URLs name the same repository,
// so that their events belong in one feed.
func sameForgeRepo(a, b string) bool {
	ar, aok := domain.ForgeRepoFromURL(a)
	br, bok := domain.ForgeRepoFromURL(b)
	return aok == bok && ar.Host == br.Host && strings.EqualFold(ar.Owner, br.Owner) && strings.EqualFold(ar.Name, br.Name)
}

// validateUpstreamEvents checks a repo's event settings as they would be saved.
func validateUpstreamEvents(repo *domain.Repo) error {
	wf := repo.UpstreamReleaseWorkflow
	if len(wf) > maxReleaseWorkflowLen || cleanText(wf, maxReleaseWorkflowLen) != wf {
		return fmt.Errorf("%w: invalid release_workflow", ErrUpstreamValidation)
	}
	if !repo.UpstreamEvents {
		return nil
	}
	if _, ok := domain.ForgeRepoFromURL(repo.UpstreamURL); !ok {
		return fmt.Errorf("%w: upstream_events needs an upstream_url of the form https://github.com/OWNER/REPO", ErrUpstreamValidation)
	}
	return nil
}
