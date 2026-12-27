package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

const (
	forgeReadTimeout     = 2 * time.Minute
	forgeRevisionRetries = 3
)

var forgeDriftGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Namespace: "combine",
	Name:      "forge_drift",
	Help:      "Forge settings of a repository that differ from its desired settings, as of the last drift report",
}, []string{"repo"})

// forgeState holds the forges in use, by provider, and the last drift reports.
type forgeState struct {
	mu      sync.Mutex
	forges  map[string]domain.Forge
	reports map[string]*ForgeDriftReport
}

// ForgeDesired is one revision of a repository's desired forge settings.
type ForgeDesired struct {
	Repo      string                      `json:"repo"`
	Revision  int64                       `json:"revision"`
	Settings  domain.ForgeDesiredSettings `json:"settings"`
	CreatedBy string                      `json:"created_by"`
	Note      string                      `json:"note,omitempty"`
	CreatedAt time.Time                   `json:"created_at"`
}

// ForgeDriftReport is the outcome of the last scheduled drift check of a repo.
type ForgeDriftReport struct {
	CheckedAt time.Time `json:"checked_at"`
	Revision  int64     `json:"desired_revision"`
	Drifted   int       `json:"drifted"`
	Unknown   int       `json:"unknown"`
	Error     string    `json:"error,omitempty"`
}

// ForgeDiffResult compares a repository's desired and live forge settings.
type ForgeDiffResult struct {
	Repo            string            `json:"repo"`
	DesiredRevision int64             `json:"desired_revision"`
	CheckedAt       time.Time         `json:"checked_at"`
	Forge           string            `json:"forge"`
	Upstream        string            `json:"upstream"`
	LastReport      *ForgeDriftReport `json:"last_report,omitempty"`
	*domain.ForgeDiff
}

// forgeAdapter returns the adapter for the repository's provider.
func (d *Backend) forgeAdapter(ref domain.ForgeRepoRef) (domain.ForgeAdapter, error) {
	a := d.cfg.ForgeAdapters[ref.Provider()]
	if a == nil {
		return nil, fmt.Errorf("%w: no forge adapter for %s", ErrUpstreamValidation, ref.Host)
	}
	return a, nil
}

// forge returns the forge of a repository, creating it on first use.
func (d *Backend) forge(ref domain.ForgeRepoRef) (domain.Forge, error) {
	if d.cfg.Forge != nil {
		return d.cfg.Forge, nil
	}
	adapter, err := d.forgeAdapter(ref)
	if err != nil {
		return nil, err
	}
	d.forgeState.mu.Lock()
	defer d.forgeState.mu.Unlock()
	if f := d.forgeState.forges[ref.Provider()]; f != nil {
		return f, nil
	}
	f, err := adapter.NewForge(d.forgeEnv())
	if err != nil {
		return nil, err
	}
	if d.forgeState.forges == nil {
		d.forgeState.forges = make(map[string]domain.Forge)
	}
	d.forgeState.forges[ref.Provider()] = f
	return f, nil
}

// forgeEnv is what forge adapters get from the backend.
func (d *Backend) forgeEnv() domain.ForgeEnv {
	return domain.ForgeEnv{
		NewTransport: func() domain.HTTPTransport {
			access := domain.UpstreamAPIAccess{Route: func(ctx context.Context) (domain.UpstreamRoute, error) {
				return d.network.Snapshot(ctx)
			}}
			if !d.cfg.UpstreamAllowPrivate {
				access.CheckAddr = func(addr netip.Addr) error {
					if isBlockedIP(addr) {
						return fmt.Errorf("blocked connection to address %s", addr)
					}
					return nil
				}
				access.CheckHost = func(ctx context.Context, host string) error {
					return checkPublicHost(ctx, host, true)
				}
			}
			return d.cfg.UpstreamHTTP.APITransport(access)
		},
		CheckAPI: d.checkForgeAPI,
		Token:    d.forgeToken,
	}
}

// checkForgeAPI ensures tokens only go to an allowlisted host. A forge's own
// API host is implied by its web host; any other must be listed itself.
func (d *Backend) checkForgeAPI(api domain.ForgeAPI) error {
	u, err := url.Parse(api.URL)
	if err != nil {
		return fmt.Errorf("%w: invalid %s API URL", ErrUpstreamValidation, api.Forge)
	}
	host := strings.ToLower(u.Hostname())
	if hostInList(host, d.cfg.UpstreamAllowedHosts) {
		return nil
	}
	if host == api.Host && (len(d.cfg.UpstreamAllowedHosts) == 0 || hostInList(api.WebHost, d.cfg.UpstreamAllowedHosts)) {
		return nil
	}
	return fmt.Errorf("%w: %s API host %q is not in allowed_hosts", ErrUpstreamValidation, api.Forge, host)
}

// forgeToken returns the upstream token for a forge repository's owner.
func (d *Backend) forgeToken(ctx context.Context, repo domain.ForgeRepoRef, apiURL string) (string, error) {
	// Canonical form, so ssh upstream URLs find their owner's token too.
	canonical := "https://" + repo.String()
	net, err := d.network.Snapshot(ctx)
	if err != nil {
		// The cause may name a file path, which belongs in the log only.
		d.logger.Error("network settings unavailable", "repo", repo.String(), "err", err)
		return "", errors.New("network settings are not readable")
	}
	if _, _, err := ValidateUpstreamURL(ctx, canonical, d.cfg.UpstreamAllowedHosts, d.cfg.UpstreamAllowPrivate, net.Proxied(apiURL)); err != nil {
		return "", err
	}
	token, err := d.readUpstreamToken(ctx, canonical)
	if err != nil {
		// The cause names a file path, which belongs in the log only.
		d.logger.Debug("upstream token unavailable", "repo", repo.String(), "err", err)
		return "", domain.ErrForgeTokenUnavailable
	}
	return token, nil
}

// forgeRepo returns a repository and the forge repository of its upstream.
func (d *Backend) forgeRepo(ctx context.Context, name string) (*domain.Repo, domain.ForgeRepoRef, error) {
	repo, err := d.store.GetRepoByName(ctx, utils.SanitizeRepo(name))
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ForgeRepoRef{}, domain.ErrRepoNotFound
	}
	if err != nil {
		return nil, domain.ForgeRepoRef{}, err
	}
	ref, ok := domain.ForgeRepoFromURL(repo.UpstreamURL)
	if !ok {
		return repo, domain.ForgeRepoRef{}, fmt.Errorf("%w: repository %q has no GitHub upstream_url", ErrUpstreamValidation, repo.Name)
	}
	return repo, ref, nil
}

// ForgeLive reads a repository's settings from its upstream forge. Branch
// rules the token may not list are reported as unknown.
func (d *Backend) ForgeLive(ctx context.Context, name string) (*domain.ForgeState, error) {
	_, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, err
	}
	return d.readForge(ctx, ref)
}

func (d *Backend) readForge(ctx context.Context, ref domain.ForgeRepoRef) (*domain.ForgeState, error) {
	f, err := d.forge(ref)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	settings, err := f.GetRepoSettings(ctx, ref)
	if err != nil {
		return nil, err
	}
	state := &domain.ForgeState{Forge: f.Kind(), Repo: ref, Settings: *settings, FetchedAt: time.Now().UTC()}
	rules, err := f.ListBranchRules(ctx, ref)
	switch {
	case err == nil:
		state.BranchRules = rules
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrUnsupported):
		state.BranchRules = []domain.ForgeBranchRule{}
		state.Unknown = []string{domain.ForgeBranchRulesField}
	default:
		return nil, err
	}
	return state, nil
}

func forgeDesiredFromRevision(repo string, rev *domain.ForgeDesiredRevision) (*ForgeDesired, error) {
	out := &ForgeDesired{Repo: repo, Revision: rev.Revision, CreatedBy: rev.CreatedBy, Note: rev.Note, CreatedAt: rev.CreatedAt}
	if err := json.Unmarshal([]byte(rev.SettingsJSON), &out.Settings); err != nil {
		return nil, fmt.Errorf("decode desired forge settings revision %d: %w", rev.Revision, err)
	}
	return out, nil
}

// ForgeDesired returns the desired forge settings in force, or ErrNotFound.
func (d *Backend) ForgeDesired(ctx context.Context, name string) (*ForgeDesired, error) {
	repo, err := d.store.GetRepoByName(ctx, utils.SanitizeRepo(name))
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrRepoNotFound
	}
	if err != nil {
		return nil, err
	}
	rev, err := d.store.GetLatestForgeDesired(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	return forgeDesiredFromRevision(repo.Name, rev)
}

// ForgeHistory returns every revision of the desired settings, newest first.
func (d *Backend) ForgeHistory(ctx context.Context, name string) ([]*ForgeDesired, error) {
	repo, err := d.store.GetRepoByName(ctx, utils.SanitizeRepo(name))
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrRepoNotFound
	}
	if err != nil {
		return nil, err
	}
	revs, err := d.store.ListForgeDesiredRevisions(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*ForgeDesired, 0, len(revs))
	for _, rev := range revs {
		fd, err := forgeDesiredFromRevision(repo.Name, rev)
		if err != nil {
			return nil, err
		}
		out = append(out, fd)
	}
	return out, nil
}

// ForgeDesiredChange is a request to replace a repository's desired forge
// settings.
type ForgeDesiredChange struct {
	Settings domain.ForgeDesiredSettings
	Note     string
	// CreatedBy names the author of the revision.
	CreatedBy string
	// ActorID, AuthMethod and Action describe the request for the super admin
	// audit trail.
	ActorID, AuthMethod, Action string
	// SuperAdmin is set when the caller is a super admin (policy.IsSuperAdmin).
	SuperAdmin bool
	// AllowLockout stores branch rules that fail the lockout guard. Only
	// super admins may set it.
	AllowLockout bool
}

// SetForgeDesired validates the settings and stores them as a new revision.
// It refuses branch rules that would lock Combine out of the branches it
// publishes to unless a super admin overrides the guard, and lets only super
// admins change the bypass actors of rules on a trunk branch. Both are
// recorded in the super admin audit trail, refused or applied. Nothing is
// written to the forge.
func (d *Backend) SetForgeDesired(ctx context.Context, name string, change ForgeDesiredChange) (*ForgeDesired, error) {
	settings := change.Settings
	if err := domain.ValidateForgeDesired(&settings); err != nil {
		return nil, err
	}
	if len(change.Note) > 1024 {
		return nil, fmt.Errorf("%w: note is longer than 1024 characters", domain.ErrInvalidForgeSettings)
	}
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, err
	}
	target, err := d.forgePublishTarget(ctx, repo, ref, settings)
	if err != nil {
		return nil, err
	}
	var reserved []string
	lockout := domain.CheckForgeLockout(settings.BranchRules, target)
	switch {
	case lockout != nil && !change.AllowLockout:
		return nil, fmt.Errorf("%w (a super admin may override the guard with allow_lockout)", lockout)
	case change.AllowLockout && (lockout != nil || !change.SuperAdmin):
		reserved = append(reserved, "overriding the lockout guard (allow_lockout)")
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}

	rev := &domain.ForgeDesiredRevision{RepoID: repo.ID, SettingsJSON: string(data), CreatedBy: change.CreatedBy, Note: change.Note}
	var refused error
	for attempt := 0; ; attempt++ {
		var detail string
		err := d.store.Transaction(ctx, func(tx domain.Store) error {
			latest, err := tx.GetLatestForgeDesired(ctx, repo.ID)
			var prev []domain.ForgeBranchRule
			switch {
			case errors.Is(err, domain.ErrNotFound):
				rev.Revision = 1
			case err != nil:
				return err
			default:
				rev.Revision = latest.Revision + 1
				var old domain.ForgeDesiredSettings
				if err := json.Unmarshal([]byte(latest.SettingsJSON), &old); err != nil {
					return fmt.Errorf("decode desired forge settings revision %d: %w", latest.Revision, err)
				}
				prev = old.BranchRules
			}
			reasons := reserved
			if names := domain.TrunkBypassChanges(prev, settings.BranchRules, target); len(names) > 0 {
				reasons = append(slices.Clip(reasons), fmt.Sprintf("changing the bypass_actors of trunk branch rule %q", strings.Join(names, `", "`)))
			}
			if len(reasons) == 0 {
				return tx.CreateForgeDesiredRevision(ctx, stamp(rev))
			}
			detail = fmt.Sprintf("forge settings of %s: %s", repo.Name, strings.Join(reasons, "; "))
			if !change.SuperAdmin {
				refused = fmt.Errorf("%w: %s", domain.ErrSuperAdminRequired, strings.Join(reasons, "; "))
				return refused
			}
			if lockout != nil {
				detail += " (" + lockout.Error() + ")"
			}
			if err := tx.CreateForgeDesiredRevision(ctx, stamp(rev)); err != nil {
				return err
			}
			return tx.CreateSuperAdminAudit(ctx, d.forgeAudit(change, domain.SuperAdminAuditApplied, fmt.Sprintf("%s, desired revision %d", detail, rev.Revision)))
		})
		if refused != nil {
			if aerr := d.store.CreateSuperAdminAudit(ctx, d.forgeAudit(change, domain.SuperAdminAuditRefused, detail)); aerr != nil {
				d.logger.Error("failed to audit refused forge settings change", "err", aerr)
			}
			d.logger.Warn("refused forge settings change", "repo", repo.Name, "by", change.CreatedBy, "reason", detail)
			return nil, refused
		}
		if err == nil {
			if detail != "" {
				d.logger.Warn("super admin changed reserved forge settings", "repo", repo.Name, "by", change.CreatedBy, "reason", detail)
			}
			break
		}
		if !errors.Is(err, domain.ErrForgeDesiredConflict) || attempt+1 >= forgeRevisionRetries {
			return nil, err
		}
	}
	d.logger.Info("desired forge settings changed", "repo", repo.Name, "revision", rev.Revision, "by", change.CreatedBy)
	return forgeDesiredFromRevision(repo.Name, rev)
}

func stamp(rev *domain.ForgeDesiredRevision) *domain.ForgeDesiredRevision {
	rev.CreatedAt = time.Now().UTC().Truncate(time.Second)
	return rev
}

func (d *Backend) forgeAudit(change ForgeDesiredChange, result, detail string) *domain.SuperAdminAudit {
	return &domain.SuperAdminAudit{
		ID:         uuid.NewString(),
		ActorID:    change.ActorID,
		ActorName:  change.CreatedBy,
		AuthMethod: change.AuthMethod,
		Action:     change.Action,
		Result:     result,
		Detail:     detail,
		CreatedAt:  time.Now(),
	}
}

// forgePublishTarget describes where Combine publishes repo's branches.
func (d *Backend) forgePublishTarget(ctx context.Context, repo *domain.Repo, ref domain.ForgeRepoRef, settings domain.ForgeDesiredSettings) (domain.ForgePublishTarget, error) {
	t := domain.ForgePublishTarget{
		AllowTrunkPush:      repo.UpstreamAllowTrunkPush,
		AllowTrunkForcePush: repo.UpstreamAllowTrunkForcePush,
		Trunks:              append([]string{}, repo.UpstreamPublicBranches...),
	}
	if r, err := d.OpenRepo(repo.Name); err == nil {
		if b := r.DefaultBranch(); b != "" {
			t.DefaultBranch = b
		}
	}
	if s := settings.Settings; s != nil && s.DefaultBranch != nil {
		if t.DefaultBranch != "" {
			t.Trunks = append(t.Trunks, t.DefaultBranch)
		}
		t.DefaultBranch = *s.DefaultBranch
	}
	if t.DefaultBranch == "" {
		t.Trunks = append(t.Trunks, "main", "master")
	}
	raw, err := d.cfg.Settings.Usable(ctx, domain.SettingForgePublishIdentity)
	if err != nil {
		return t, err
	}
	ids, err := domain.ParseForgePublishIdentities(raw)
	if err != nil {
		return t, err
	}
	t.Identities = domain.ForgePublishIdentitiesFor(ids, ref.Owner)
	return t, nil
}

// ForgeDiff compares a repository's desired forge settings with its forge.
// It returns ErrNotFound if the repository has no desired settings.
func (d *Backend) ForgeDiff(ctx context.Context, name string) (*ForgeDiffResult, error) {
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, err
	}
	rev, err := d.store.GetLatestForgeDesired(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	desired, err := forgeDesiredFromRevision(repo.Name, rev)
	if err != nil {
		return nil, err
	}
	live, err := d.readForge(ctx, ref)
	if err != nil {
		return nil, err
	}
	res := &ForgeDiffResult{
		Repo: repo.Name, DesiredRevision: rev.Revision, CheckedAt: live.FetchedAt,
		Forge: live.Forge, Upstream: ref.String(),
		ForgeDiff: domain.DiffForge(desired.Settings, *live),
	}
	d.forgeState.mu.Lock()
	if r := d.forgeState.reports[repo.Name]; r != nil {
		cp := *r
		res.LastReport = &cp
	}
	d.forgeState.mu.Unlock()
	return res, nil
}

// ForgeDriftSweep computes the drift of every repository with desired forge
// settings and publishes it as the combine_forge_drift metric. It only reads
// from the forge.
func (d *Backend) ForgeDriftSweep(ctx context.Context) {
	ids, err := d.store.ListForgeDesiredRepoIDs(ctx)
	if err != nil {
		d.logger.Error("failed to list repositories with desired forge settings", "err", err)
		return
	}
	want := make(map[int64]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	repos, err := d.store.ListRepos(ctx)
	if err != nil {
		d.logger.Error("failed to list repositories", "err", err)
		return
	}
	reports := make(map[string]*ForgeDriftReport)
	for _, repo := range repos {
		if !want[repo.ID] {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		report := &ForgeDriftReport{CheckedAt: time.Now().UTC()}
		res, err := d.ForgeDiff(ctx, repo.Name)
		if err != nil {
			report.Error = err.Error()
			d.logger.Warn("forge drift check failed", "repo", repo.Name, "err", err)
		} else {
			report.Revision, report.Drifted, report.Unknown = res.DesiredRevision, res.Drifted, res.Unknown
			if res.Drifted > 0 {
				d.logger.Info("forge settings drifted", "repo", repo.Name, "drifted", res.Drifted)
			}
		}
		reports[repo.Name] = report
	}

	forgeDriftGauge.Reset()
	for name, r := range reports {
		if r.Error == "" {
			forgeDriftGauge.WithLabelValues(name).Set(float64(r.Drifted))
		}
	}
	d.forgeState.mu.Lock()
	d.forgeState.reports = reports
	d.forgeState.mu.Unlock()
}
