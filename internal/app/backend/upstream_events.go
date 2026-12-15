package backend

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	githubHost = "github.com"

	minUpstreamEventsPollInterval = 10 * time.Second
	maxReleaseWorkflowLen         = 200
)

var (
	// ErrInvalidSetting indicates a rejected server setting value.
	ErrInvalidSetting = errors.New("invalid setting")

	githubNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// UpstreamEventSettings are the server-wide settings of the event poller.
type UpstreamEventSettings struct {
	// PollInterval is how often each repository is polled; 0 disables polling.
	PollInterval time.Duration
	// RetentionDays is how long events are kept; 0 keeps them forever.
	RetentionDays int
}

func (s UpstreamEventSettings) validate() error {
	if s.PollInterval != 0 && s.PollInterval < minUpstreamEventsPollInterval {
		return fmt.Errorf("%w: poll interval must be 0 (disabled) or at least %s", ErrInvalidSetting, minUpstreamEventsPollInterval)
	}
	if s.RetentionDays < 0 || s.RetentionDays > 36500 {
		return fmt.Errorf("%w: retention must be between 0 (forever) and 36500 days", ErrInvalidSetting)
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
func (d *Backend) SetUpstreamEventSettings(ctx context.Context, s UpstreamEventSettings) error {
	if err := s.validate(); err != nil {
		return err
	}
	return d.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.SetSetting(ctx, domain.SettingUpstreamEventsPollInterval, s.PollInterval.String()); err != nil {
			return err
		}
		return tx.SetSetting(ctx, domain.SettingUpstreamEventsRetentionDays, strconv.Itoa(s.RetentionDays))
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

// githubRepo extracts "owner/name" from a github.com upstream URL.
func githubRepo(rawURL string) (owner, name string, ok bool) {
	rawURL = strings.TrimSpace(rawURL)
	var host, path string
	if !strings.Contains(rawURL, "://") {
		userHost, p, found := strings.Cut(rawURL, ":")
		if !found {
			return "", "", false
		}
		host, path = userHost[strings.LastIndex(userHost, "@")+1:], p
	} else {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme == "https" && u.Port() != "" && u.Port() != "443" {
			return "", "", false
		}
		host, path = u.Hostname(), u.Path
	}
	if !strings.EqualFold(host, githubHost) {
		return "", "", false
	}
	owner, name, found := strings.Cut(strings.Trim(path, "/"), "/")
	name = strings.TrimSuffix(name, ".git")
	for _, s := range []string{owner, name} {
		if !githubNameRe.MatchString(s) || s == "." || s == ".." {
			return "", "", false
		}
	}
	return owner, name, found
}

// sameGitHubRepo reports whether two upstream URLs name the same repository,
// so that their events belong in one feed.
func sameGitHubRepo(a, b string) bool {
	ao, an, aok := githubRepo(a)
	bo, bn, bok := githubRepo(b)
	return aok == bok && strings.EqualFold(ao, bo) && strings.EqualFold(an, bn)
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
	if _, _, ok := githubRepo(repo.UpstreamURL); !ok {
		return fmt.Errorf("%w: upstream_events needs an upstream_url of the form https://github.com/OWNER/REPO", ErrUpstreamValidation)
	}
	return nil
}
