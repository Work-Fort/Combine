package policy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Source says where the active policy came from.
type Source string

// Policy sources, in order of precedence.
const (
	SourceDatabase  Source = "database"
	SourceFile      Source = "file"
	SourceBootstrap Source = "bootstrap"
	// SourceNone means no policy is configured and the legacy
	// collaborator checks apply.
	SourceNone Source = "none"
)

// Snapshot is the active policy at a point in time. Policy is nil only when
// Source is SourceNone.
type Snapshot struct {
	Source   Source
	Revision int64
	Policy   *Policy
	// Teams is what Policy evaluates team principals against.
	Teams *Teams
	// Bundles is what Policy evaluates bundle assignments against.
	Bundles *Bundles
	// Repos is what Policy looks up repositories in.
	Repos *Repos
	// leads is what Policy asks who is a Lead.
	leads *leadCheck
}

func (s Snapshot) with(t *Teams, b *Bundles, r *Repos, l *leadCheck) Snapshot {
	s.Teams, s.Bundles, s.Repos, s.leads = t, b, r, l
	s.Policy = s.Attach(s.Policy)
	return s
}

// Attach returns a copy of p, such as a draft, that is evaluated against the
// teams, bundles and repositories of s.
func (s Snapshot) Attach(p *Policy) *Policy {
	return p.WithTeams(s.Teams).WithBundles(s.Bundles).WithRepos(s.Repos).withLeads(s.leads)
}

// Store is the persistence that policy evaluation reads.
type Store interface {
	domain.PolicyStore
	domain.SettingStore
	domain.TeamDirectoryStore
	domain.PolicyBundleStore
	RepoReader
}

// Resolve loads the active policy: the latest database revision, else the
// fallback file policy, else bootstrap-only default deny, else none. An error
// means the database could not be read; callers must not fall back.
func Resolve(ctx context.Context, store Store, file func() (*Policy, error), bootstrap Bootstrap) (Snapshot, error) {
	snap, err := resolvePolicy(ctx, store, file, bootstrap)
	if err != nil {
		return Snapshot{}, err
	}
	teams, err := LoadTeams(ctx, store, bootstrap.HiveTeams)
	if err != nil {
		return Snapshot{}, err
	}
	bundles, err := LoadBundles(ctx, store, bootstrap.HiveTeams, nil)
	if err != nil {
		return Snapshot{}, err
	}
	repos := NewRepos(ctx, store, bootstrap.RepoDir)
	return snap.with(teams, bundles, repos, newLeadCheck(repos, bootstrap)), nil
}

func resolvePolicy(ctx context.Context, store domain.PolicyStore, file func() (*Policy, error), bootstrap Bootstrap) (Snapshot, error) {
	rev, err := store.GetLatestPolicyRevision(ctx)
	switch {
	case err == nil:
		pol, perr := Parse([]byte(rev.PolicyJSON))
		if perr != nil {
			// Deny everyone but bootstrap and super admins, who can repair it.
			log.Error("stored policy is invalid; denying", "revision", rev.Revision, "err", perr)
			pol = &Policy{Groups: salvageSuperAdmins([]byte(rev.PolicyJSON)), source: []byte(rev.PolicyJSON)}
		}
		return Snapshot{Source: SourceDatabase, Revision: rev.Revision, Policy: pol.WithBootstrap(bootstrap)}, nil
	case !errors.Is(err, domain.ErrNotFound):
		return Snapshot{}, fmt.Errorf("load policy revision: %w", err)
	}

	if file != nil {
		pol, err := file()
		if err != nil {
			return Snapshot{}, err
		}
		return Snapshot{Source: SourceFile, Policy: pol.WithBootstrap(bootstrap)}, nil
	}
	if !bootstrap.empty() {
		return Snapshot{Source: SourceBootstrap, Policy: (&Policy{}).WithBootstrap(bootstrap)}, nil
	}
	return Snapshot{Source: SourceNone}, nil
}

// revisionCheckInterval bounds how long an out-of-band database import or a
// team change can go unnoticed by a running daemon.
const revisionCheckInterval = time.Second

// Provider serves the daemon's active policy, caching the parsed database
// revision.
type Provider struct {
	store     Store
	file      *Reloader
	bootstrap Bootstrap

	mu      sync.Mutex
	cached  Snapshot
	checked time.Time
	// cachedFile is the fallback file policy cached was built from.
	cachedFile *Policy

	teams        *Teams
	teamsChecked time.Time

	bundles        *Bundles
	bundlesChecked time.Time
}

// NewProvider returns a Provider. file may be nil.
func NewProvider(store Store, file *Reloader, bootstrap Bootstrap) *Provider {
	return &Provider{store: store, file: file, bootstrap: bootstrap}
}

// In returns a Provider that reads everything anew from store, such as a
// transaction. It can't ask who is a Lead, because that needs another connection.
func (p *Provider) In(store Store) *Provider {
	b := p.bootstrap
	b.Leads = nil
	return &Provider{store: store, file: p.file, bootstrap: b}
}

// Bootstrap returns the configured bootstrap principals.
func (p *Provider) Bootstrap() Bootstrap { return p.bootstrap }

// Snapshot returns the active policy. If the database cannot be read it keeps
// the last database policy, or denies everyone when there is none.
func (p *Provider) Snapshot(ctx context.Context) Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	repos := NewRepos(ctx, p.store, p.bootstrap.RepoDir)
	return p.policySnapshot(ctx).with(p.currentTeams(ctx), p.currentBundles(ctx), repos, newLeadCheck(repos, p.bootstrap))
}

// currentTeams keeps the last copy if the database cannot be read; the copy
// still expires.
func (p *Provider) currentTeams(ctx context.Context) *Teams {
	if time.Since(p.teamsChecked) < revisionCheckInterval {
		return p.teams
	}
	teams, err := LoadTeams(ctx, p.store, p.bootstrap.HiveTeams)
	if err != nil {
		log.Error("failed to load teams", "err", err)
		return p.teams
	}
	p.teams, p.teamsChecked = teams, time.Now()
	return teams
}

// currentBundles is currentTeams for the bundles.
func (p *Provider) currentBundles(ctx context.Context) *Bundles {
	if time.Since(p.bundlesChecked) < revisionCheckInterval {
		return p.bundles
	}
	bundles, err := LoadBundles(ctx, p.store, p.bootstrap.HiveTeams, p.bundles)
	if err != nil {
		log.Error("failed to load permission bundles", "err", err)
		return p.bundles
	}
	p.bundles, p.bundlesChecked = bundles, time.Now()
	return bundles
}

func (p *Provider) policySnapshot(ctx context.Context) Snapshot {
	// Whatever the source, a database read is due at most once per interval,
	// and then only the revision number unless it has changed.
	if !p.checked.IsZero() {
		fresh := time.Since(p.checked) < revisionCheckInterval
		if !fresh {
			latest, err := p.store.GetLatestPolicyRevisionNumber(ctx)
			if fresh = err == nil && latest == p.cached.Revision; fresh {
				p.checked = time.Now()
			}
		}
		if fresh {
			p.followFile()
			return p.cached
		}
	}

	var file func() (*Policy, error)
	var current *Policy
	if p.file != nil {
		current = p.file.Current()
		file = func() (*Policy, error) { return current, nil }
	}
	snap, err := resolvePolicy(ctx, p.store, file, p.bootstrap)
	if err != nil {
		log.Error("failed to load policy", "err", err)
		if p.cached.Source == SourceDatabase {
			return p.cached
		}
		return Snapshot{Source: SourceDatabase, Policy: (&Policy{}).WithBootstrap(p.bootstrap)}
	}
	p.cached, p.cachedFile, p.checked = snap, current, time.Now()
	return snap
}

// followFile picks up a fallback file the reloader swapped in since the
// snapshot was cached; that needs no database read.
func (p *Provider) followFile() {
	if p.cached.Source != SourceFile {
		return
	}
	if current := p.file.Current(); current != p.cachedFile {
		p.cached.Policy, p.cachedFile = current.WithBootstrap(p.bootstrap), current
	}
}

// Invalidate forces the next Snapshot to re-read the database.
func (p *Provider) Invalidate() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checked, p.teamsChecked, p.bundlesChecked = time.Time{}, time.Time{}, time.Time{}
}

// Reload re-reads the fallback file (if any) and the database.
func (p *Provider) Reload() error {
	p.Invalidate()
	if p.file != nil && p.Snapshot(context.Background()).Source == SourceFile {
		return p.file.Reload()
	}
	return nil
}

type providerContextKeyType struct{}

var providerContextKey = providerContextKeyType{}

// ProviderContextKey returns the context key used for *Provider.
func ProviderContextKey() any { return providerContextKey }

// WithProviderContext returns a copy of ctx with p attached.
func WithProviderContext(ctx context.Context, p *Provider) context.Context {
	return context.WithValue(ctx, providerContextKey, p)
}

// ProviderFromContext retrieves *Provider from ctx (or nil).
func ProviderFromContext(ctx interface{ Value(any) any }) *Provider {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(providerContextKey).(*Provider)
	return p
}

// ActiveFromContext returns the active policy, or nil when none is configured
// and the legacy collaborator checks apply.
func ActiveFromContext(ctx context.Context) *Policy {
	p := ProviderFromContext(ctx)
	if p == nil {
		return nil
	}
	return p.Snapshot(ctx).Policy
}
