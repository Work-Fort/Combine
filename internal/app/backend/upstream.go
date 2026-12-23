package backend

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/app/network"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/domain/glob"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/utils"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

var (
	// ErrUpstreamValidation indicates invalid upstream sync configuration, SSRF denial, or wildcard rejection.
	ErrUpstreamValidation = errors.New("invalid upstream configuration")
	// ErrUpstreamConflict indicates a branch divergence or conflicting tag during inbound sync.
	ErrUpstreamConflict = errors.New("upstream sync conflict")
	// ErrTrunkProtected indicates an attempt to push/merge to a protected trunk branch.
	ErrTrunkProtected = errors.New("target branch is protected by upstream sync")

	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

	upstreamSyncRunsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "sync_runs_total",
		Help:      "Total selective upstream inbound sync runs by result",
	}, []string{"result"})

	upstreamAutoSyncsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "auto_syncs_total",
		Help:      "Total automatic upstream inbound syncs of auto-mode repositories by trigger and result",
	}, []string{"trigger", "result"})

	upstreamSyncDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "sync_duration_seconds",
		Help:      "Duration in seconds of upstream inbound sync runs",
		Buckets:   prometheus.DefBuckets,
	})

	upstreamPublishTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "publish_total",
		Help:      "Total explicit feature branch promotions by result",
	}, []string{"result"})
)

// ImportUpstreamRequest configures importing a repository with selective upstream tracking.
type ImportUpstreamRequest struct {
	Name           string   `json:"name"`
	UpstreamURL    string   `json:"upstream_url"`
	Description    string   `json:"description,omitempty"`
	ProjectName    string   `json:"project_name,omitempty"`
	Private        bool     `json:"private,omitempty"`
	Hidden         bool     `json:"hidden,omitempty"`
	PublicBranches []string `json:"public_branches,omitempty"`
	PublicTags     []string `json:"public_tags,omitempty"`
	SyncMode       string   `json:"sync_mode,omitempty"`
	AllowTrunkPush bool     `json:"allow_trunk_push,omitempty"`
	// AllowTrunkForcePush lets repo admins force-publish trunk; it also needs AllowTrunkPush.
	AllowTrunkForcePush bool `json:"allow_trunk_force_push,omitempty"`
	// UpstreamEvents opts in to polling GitHub for events.
	UpstreamEvents bool `json:"upstream_events,omitempty"`
	// ReleaseWorkflow names the Actions workflow that builds releases (default "Release").
	ReleaseWorkflow string `json:"release_workflow,omitempty"`
}

// UpdateUpstreamRequest updates selective upstream sync settings for an existing repository.
type UpdateUpstreamRequest struct {
	UpstreamURL    *string  `json:"upstream_url,omitempty"`
	PublicBranches []string `json:"public_branches,omitempty"`
	PublicTags     []string `json:"public_tags,omitempty"`
	SyncMode       *string  `json:"sync_mode,omitempty"`
	AllowTrunkPush *bool    `json:"allow_trunk_push,omitempty"`

	AllowTrunkForcePush *bool `json:"allow_trunk_force_push,omitempty"`

	UpstreamEvents  *bool   `json:"upstream_events,omitempty"`
	ReleaseWorkflow *string `json:"release_workflow,omitempty"`
}

// SyncOptions controls selective inbound sync execution.
type SyncOptions struct {
	DryRun bool `json:"dry_run,omitempty"`
}

// RefSyncChange describes a single ref action taken or planned during inbound sync.
type RefSyncChange struct {
	Ref    string `json:"ref"`
	Action string `json:"action"` // created, fast_forwarded, unchanged, skipped, conflict
	OldOID string `json:"old_oid,omitempty"`
	NewOID string `json:"new_oid,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// SyncResult reports the outcome of a selective inbound sync.
type SyncResult struct {
	Repo        string          `json:"repo"`
	UpstreamURL string          `json:"upstream_url"`
	DryRun      bool            `json:"dry_run"`
	Branches    []RefSyncChange `json:"branches,omitempty"`
	Tags        []RefSyncChange `json:"tags,omitempty"`
}

// PublishBranchOptions configures promoting a single Combine branch to upstream.
type PublishBranchOptions struct {
	Branch         string `json:"branch"`
	UpstreamBranch string `json:"upstream_branch,omitempty"`
	DryRun         bool   `json:"dry_run,omitempty"`
	// ForceWithLease allows a non-fast-forward push, provided the upstream
	// branch is still at this full commit SHA. Nil means fast-forward only.
	ForceWithLease *string `json:"force_with_lease,omitempty"`

	CallerIsAdmin bool             `json:"-"`
	Caller        *domain.Identity `json:"-"`
}

// PublishResult reports the outcome of promoting a single branch to upstream.
type PublishResult struct {
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	UpstreamBranch string `json:"upstream_branch"`
	Commit         string `json:"commit"`
	UpstreamURL    string `json:"upstream_url"`
	DryRun         bool   `json:"dry_run"`
	Pushed         bool   `json:"pushed"`
	Forced         bool   `json:"forced,omitempty"`
}

// ValidateSyncMode verifies that mode is one of off, manual, or auto.
func ValidateSyncMode(mode string) error {
	switch mode {
	case domain.UpstreamSyncOff, domain.UpstreamSyncManual, domain.UpstreamSyncAuto:
		return nil
	default:
		return fmt.Errorf("%w: invalid sync_mode %q (expected off, manual, or auto)", ErrUpstreamValidation, mode)
	}
}

// ValidateBranchName verifies a concrete single branch name (no glob metacharacters).
func ValidateBranchName(branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("%w: branch name must not be empty", ErrUpstreamValidation)
	}
	if strings.ContainsAny(branch, " \t\r\n*?[{") ||
		strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") ||
		strings.HasPrefix(branch, "refs/") ||
		strings.Contains(branch, "..") {
		return fmt.Errorf("%w: invalid branch name %q", ErrUpstreamValidation, branch)
	}
	return nil
}

// ValidateAllowlistPattern checks a public_branches or public_tags pattern,
// rejecting bare `*` and any glob pattern whose literal prefix is empty.
func ValidateAllowlistPattern(pattern string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return fmt.Errorf("%w: allowlist pattern must not be empty", ErrUpstreamValidation)
	}
	if strings.ContainsAny(pattern, " \t\r\n") ||
		strings.HasPrefix(pattern, "/") ||
		strings.HasPrefix(pattern, "refs/") ||
		strings.Contains(pattern, "..") {
		return fmt.Errorf("%w: invalid allowlist pattern %q", ErrUpstreamValidation, pattern)
	}
	firstMeta := strings.IndexAny(pattern, "*?[{")
	if firstMeta == 0 {
		return fmt.Errorf("%w: wildcard pattern %q must include a non-empty literal prefix", ErrUpstreamValidation, pattern)
	}
	if _, err := glob.Compile(pattern); err != nil {
		return fmt.Errorf("%w: invalid glob %q: %w", ErrUpstreamValidation, pattern, err)
	}
	return nil
}

func validateAllowlists(branches, tags []string) error {
	for _, b := range branches {
		if err := ValidateAllowlistPattern(b); err != nil {
			return fmt.Errorf("public_branches: %w", err)
		}
	}
	for _, t := range tags {
		if err := ValidateAllowlistPattern(t); err != nil {
			return fmt.Errorf("public_tags: %w", err)
		}
	}
	return nil
}

// ValidateUpstreamURL parses rawURL, enforces scheme (https or ssh/git@), pins host
// to allowedHosts, and rejects loopback/link-local/RFC1918/ULA/CGNAT IPs unless allowPrivate is true.
// If proxied, the host need not resolve here, since the proxy looks it up.
func ValidateUpstreamURL(ctx context.Context, rawURL string, allowedHosts []string, allowPrivate, proxied bool) (host, scheme string, err error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", "", fmt.Errorf("%w: upstream_url is required", ErrUpstreamValidation)
	}
	if strings.ContainsAny(rawURL, "\r\n\x00") {
		return "", "", fmt.Errorf("%w: upstream_url contains invalid characters", ErrUpstreamValidation)
	}

	if !strings.Contains(rawURL, "://") && strings.Contains(rawURL, ":") {
		// SCP-style SSH URL (e.g. git@host:org/repo.git)
		userHost, repoPart, ok := strings.Cut(rawURL, ":")
		if !ok || strings.TrimSpace(repoPart) == "" || strings.ContainsAny(userHost, "/\\") {
			return "", "", fmt.Errorf("%w: invalid SCP-style upstream_url %q", ErrUpstreamValidation, rawURL)
		}
		_, h, hasUser := strings.Cut(userHost, "@")
		if !hasUser {
			h = userHost
		}
		host = strings.ToLower(strings.TrimSpace(strings.Trim(h, "[]")))
		scheme = "ssh"
	} else {
		u, parseErr := url.Parse(rawURL)
		if parseErr != nil {
			return "", "", fmt.Errorf("%w: invalid upstream_url %q: %w", ErrUpstreamValidation, rawURL, parseErr)
		}
		scheme = strings.ToLower(u.Scheme)
		if scheme != "https" && scheme != "ssh" {
			return "", "", fmt.Errorf("%w: unsupported upstream URL scheme %q (expected https or ssh)", ErrUpstreamValidation, u.Scheme)
		}
		if scheme == "https" && u.User != nil {
			return "", "", fmt.Errorf("%w: embedded credentials are not allowed in https upstream_url", ErrUpstreamValidation)
		}
		host = strings.ToLower(strings.TrimSpace(u.Hostname()))
	}

	if host == "" {
		return "", "", fmt.Errorf("%w: upstream_url missing host", ErrUpstreamValidation)
	}

	if len(allowedHosts) > 0 && !hostInList(host, allowedHosts) {
		return "", "", fmt.Errorf("%w: upstream host %q is not in allowed_hosts", ErrUpstreamValidation, host)
	}

	if !allowPrivate {
		if err := checkPublicHost(ctx, host, proxied); err != nil {
			return "", "", err
		}
	}

	return host, scheme, nil
}

func hostInList(host string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), host) {
			return true
		}
	}
	return false
}

// checkPublicHost refuses hosts that are or resolve to a private address. If
// proxied, it accepts hosts that do not resolve.
func checkPublicHost(ctx context.Context, host string, proxied bool) error {
	if addr, err := netip.ParseAddr(host); err == nil {
		if isBlockedIP(addr) {
			return fmt.Errorf("%w: upstream IP %s is blocked (private/loopback/link-local/CGNAT)", ErrUpstreamValidation, addr)
		}
		return nil
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return fmt.Errorf("%w: upstream host %q is blocked", ErrUpstreamValidation, host)
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if proxied && (err != nil || len(addrs) == 0) {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: resolve upstream host %q: %w", ErrUpstreamValidation, host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: upstream host %q resolved to no addresses", ErrUpstreamValidation, host)
	}
	for _, ia := range addrs {
		addr, ok := netip.AddrFromSlice(ia.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if isBlockedIP(addr) {
			return fmt.Errorf("%w: upstream host %q resolves to blocked address %s", ErrUpstreamValidation, host, addr)
		}
	}
	return nil
}

func isBlockedIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr) ||
		// IPv6 addresses that stand for an internal IPv4 address
		addr.Is6() && webhook.ValidateIPBeforeDial(addr.AsSlice()) != nil
}

func (d *Backend) repoSyncLock(name string) *sync.Mutex {
	d.syncMu.Lock()
	defer d.syncMu.Unlock()
	m, ok := d.repoLocks[name]
	if !ok {
		m = &sync.Mutex{}
		d.repoLocks[name] = m
	}
	return m
}

// upstreamOwner returns the lowercased owner/org (first path segment) of an
// upstream URL, e.g. "work-fort" for https://github.com/Work-Fort/Combine.git.
func upstreamOwner(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	return strings.ToLower(owner)
}

// upstreamTokenFileFor selects the token file for an upstream URL: the
// owner-specific file when configured, else the default token file. It fails
// if the registry is unusable, rather than picking another owner's token.
func (d *Backend) upstreamTokenFileFor(ctx context.Context, rawURL string) (string, error) {
	set, err := d.cfg.Settings.Get(ctx, domain.SettingUpstreamTokenFiles)
	if err != nil {
		return "", err
	}
	if set.Invalid != nil {
		return "", fmt.Errorf("setting %s in the database is invalid: %w", set.Key, set.Invalid)
	}
	files, err := domain.ParseUpstreamTokenFiles(set.Value, "")
	if err != nil {
		return "", fmt.Errorf("setting %s: %w", set.Key, err)
	}
	return files.For(upstreamOwner(rawURL)), nil
}

// readUpstreamToken reads the registry and the token for rawURL fresh on every
// call, so changed settings and secret-sync rotations apply without a restart.
func (d *Backend) readUpstreamToken(ctx context.Context, rawURL string) (string, error) {
	p, err := d.upstreamTokenFileFor(ctx, rawURL)
	if err != nil {
		return "", err
	}
	if p != "" {
		data, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("read upstream token file %s: %w", p, err)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			return "", fmt.Errorf("upstream token file %s is empty", p)
		}
		return tok, nil
	}
	return strings.TrimSpace(os.Getenv("COMBINE_UPSTREAM_TOKEN")), nil
}

// upstreamConn is how one operation reaches its upstream. It keeps the network
// settings from when the operation started.
type upstreamConn struct {
	net          *network.Snapshot
	host, scheme string
}

// connectUpstream reads the network settings and checks rawURL.
func (d *Backend) connectUpstream(ctx context.Context, rawURL string) (*upstreamConn, error) {
	net, err := d.network.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	host, scheme, err := ValidateUpstreamURL(ctx, rawURL, d.cfg.UpstreamAllowedHosts, d.cfg.UpstreamAllowPrivate, net.Proxied(rawURL))
	if err != nil {
		return nil, err
	}
	return &upstreamConn{net: net, host: host, scheme: scheme}, nil
}

func (d *Backend) upstreamGitEnv(ctx context.Context, baseEnv []string, rawURL string, conn *upstreamConn) ([]string, error) {
	env := make([]string, 0, len(baseEnv)+8)
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "GIT_CONFIG_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	)

	if conn.scheme == "ssh" {
		env = append(env, fmt.Sprintf(`GIT_SSH_COMMAND=ssh -o UserKnownHostsFile="%s" -o StrictHostKeyChecking=no -i "%s"`,
			d.cfg.SSHKnownHostsPath,
			d.cfg.SSHClientKeyPath,
		))
		return env, nil
	}

	env, err := conn.net.GitEnv(env, rawURL)
	if err != nil {
		return nil, err
	}

	if conn.scheme == "https" && (len(d.cfg.UpstreamAllowedHosts) == 0 || hostInList(conn.host, d.cfg.UpstreamAllowedHosts)) {
		tok, err := d.readUpstreamToken(ctx, rawURL)
		if err != nil {
			return nil, err
		}
		if tok != "" {
			encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
			httpHost := upstreamHTTPHost(rawURL, conn.host)
			env = append(env,
				"GIT_CONFIG_COUNT=1",
				fmt.Sprintf("GIT_CONFIG_KEY_0=http.https://%s/.extraHeader", httpHost),
				fmt.Sprintf("GIT_CONFIG_VALUE_0=Authorization: Basic %s", encoded),
			)
		}
	}

	return env, nil
}

func upstreamHTTPHost(rawURL, fallbackHost string) string {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return fallbackHost
}

// IsProtectedTrunkBranch reports whether branch is protected against direct local pushes/merges
// because the repository tracks an upstream and allow_trunk_push is false.
func (d *Backend) IsProtectedTrunkBranch(_ context.Context, repo *domain.Repo, branch string) bool {
	if repo == nil || repo.UpstreamURL == "" || repo.UpstreamAllowTrunkPush {
		return false
	}
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if branch == "" {
		return false
	}
	if matchesAnyGlob(repo.UpstreamPublicBranches, branch) {
		return true
	}
	if r, err := d.OpenRepo(repo.Name); err == nil {
		if def := r.DefaultBranch(); def != "" && def == branch {
			return true
		}
	}
	return false
}

// ImportUpstreamRepository initializes a bare reftable repository, fetches only allowlisted
// public branches and tags from upstream_url, and records selective upstream tracking metadata.
func (d *Backend) ImportUpstreamRepository(ctx context.Context, name string, identity *domain.Identity, req ImportUpstreamRequest) (*domain.Repo, *SyncResult, error) {
	name = utils.SanitizeRepo(name)
	if err := utils.ValidateRepo(name); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrUpstreamValidation, err)
	}

	conn, err := d.connectUpstream(ctx, req.UpstreamURL)
	if err != nil {
		return nil, nil, err
	}

	syncMode := strings.TrimSpace(req.SyncMode)
	if syncMode == "" {
		syncMode = domain.UpstreamSyncManual
	}
	if err := ValidateSyncMode(syncMode); err != nil {
		return nil, nil, err
	}

	publicBranches := normalizeStringSlice(req.PublicBranches)
	if len(publicBranches) == 0 {
		detected := d.detectUpstreamDefaultBranch(ctx, req.UpstreamURL, conn)
		if detected == "" {
			detected = "main"
		}
		publicBranches = []string{detected}
	}
	publicTags := normalizeStringSlice(req.PublicTags)
	if err := validateAllowlists(publicBranches, publicTags); err != nil {
		return nil, nil, err
	}

	releaseWorkflow := strings.TrimSpace(req.ReleaseWorkflow)
	if releaseWorkflow == "" {
		releaseWorkflow = domain.DefaultUpstreamReleaseWorkflow
	}
	if err := validateUpstreamEvents(&domain.Repo{
		UpstreamURL: req.UpstreamURL, UpstreamEvents: req.UpstreamEvents, UpstreamReleaseWorkflow: releaseWorkflow,
	}); err != nil {
		return nil, nil, err
	}

	rp := d.repoPath(name)
	if _, statErr := os.Stat(rp); statErr == nil {
		return nil, nil, domain.ErrRepoExist
	}

	repoRec := &domain.Repo{
		Name:                   name,
		ProjectName:            req.ProjectName,
		Description:            req.Description,
		Private:                req.Private,
		Hidden:                 req.Hidden,
		UpstreamURL:            strings.TrimSpace(req.UpstreamURL),
		UpstreamPublicBranches: publicBranches,
		UpstreamPublicTags:     publicTags,
		UpstreamSyncMode:       syncMode,
		UpstreamAllowTrunkPush: req.AllowTrunkPush,

		UpstreamAllowTrunkForcePush: req.AllowTrunkForcePush,

		UpstreamEvents:          req.UpstreamEvents,
		UpstreamReleaseWorkflow: releaseWorkflow,
	}
	return d.initTrackedRepo(ctx, repoRec, identity, conn, "")
}

// initTrackedRepo initializes the bare repository of repoRec, runs its first
// inbound sync and stores it. When the sync finds no branch, HEAD is pointed
// at emptyHead if it is set. On error nothing is left on disk.
func (d *Backend) initTrackedRepo(ctx context.Context, repoRec *domain.Repo, identity *domain.Identity, conn *upstreamConn, emptyHead string) (*domain.Repo, *SyncResult, error) {
	name := repoRec.Name
	rp := d.repoPath(name)
	if identity != nil {
		id := identity.ID
		repoRec.IdentityID = &id
	}

	refFormat, err := d.gitRefFormat(ctx)
	if err != nil {
		return nil, nil, err
	}
	r, err := git.InitWithRefFormat(ctx, rp, true, refFormat)
	if err != nil {
		_ = os.RemoveAll(rp)
		return nil, nil, fmt.Errorf("init bare repo: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(rp)
		}
	}()

	if err := os.WriteFile(filepath.Join(rp, "description"), []byte(repoRec.Description), fs.ModePerm); err != nil {
		return nil, nil, fmt.Errorf("write description: %w", err)
	}
	if err := hooks.GenerateHooksWithPaths(ctx, d.cfg.DataDir, name); err != nil {
		return nil, nil, fmt.Errorf("generate hooks: %w", err)
	}

	syncRes, syncErr := d.syncRepoLocked(ctx, r, repoRec, SyncOptions{}, conn)
	now := time.Now().UTC()
	repoRec.UpstreamLastSyncAt = &now
	if syncErr != nil {
		repoRec.UpstreamLastSyncStatus = "error"
		repoRec.UpstreamLastSyncError = syncErr.Error()
		return nil, nil, syncErr
	}
	repoRec.UpstreamLastSyncStatus = "ok"
	repoRec.UpstreamLastSyncError = ""

	headBranch := pickImportedHeadBranch(syncRes.Branches)
	if headBranch == "" {
		headBranch = emptyHead
	}
	if headBranch != "" {
		if _, symErr := r.SymbolicRef("HEAD", "refs/heads/"+headBranch); symErr != nil {
			d.logger.Warn("failed to set imported HEAD", "repo", name, "branch", headBranch, "err", symErr)
		}
	}

	if err := d.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.CreateRepo(ctx, repoRec); err != nil || !repoRec.UpstreamEvents {
			return err
		}
		_, err := tx.EnsureUpstreamFeed(ctx, repoRec.ID)
		return err
	}); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) || errors.Is(err, domain.ErrRepoExist) {
			return nil, nil, domain.ErrRepoExist
		}
		return nil, nil, err
	}

	cleanupOnErr = false
	d.cache.Delete(name)
	saved, err := d.Repository(ctx, name)
	if err != nil {
		return repoRec, syncRes, nil
	}
	return saved, syncRes, nil
}

// UpdateRepoUpstream validates and updates upstream selective sync settings on an existing repo.
func (d *Backend) UpdateRepoUpstream(ctx context.Context, name string, req UpdateUpstreamRequest) (*domain.Repo, error) {
	name = utils.SanitizeRepo(name)
	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrRepoNotFound
		}
		return nil, err
	}

	oldURL := repo.UpstreamURL
	if req.UpstreamURL != nil {
		trimmed := strings.TrimSpace(*req.UpstreamURL)
		if trimmed != "" {
			if _, err := d.connectUpstream(ctx, trimmed); err != nil {
				return nil, err
			}
		}
		repo.UpstreamURL = trimmed
	}
	if req.PublicBranches != nil {
		cleaned := normalizeStringSlice(req.PublicBranches)
		if err := validateAllowlists(cleaned, nil); err != nil {
			return nil, err
		}
		repo.UpstreamPublicBranches = cleaned
	}
	if req.PublicTags != nil {
		cleaned := normalizeStringSlice(req.PublicTags)
		if err := validateAllowlists(nil, cleaned); err != nil {
			return nil, err
		}
		repo.UpstreamPublicTags = cleaned
	}
	if req.SyncMode != nil {
		mode := strings.TrimSpace(*req.SyncMode)
		if err := ValidateSyncMode(mode); err != nil {
			return nil, err
		}
		repo.UpstreamSyncMode = mode
	}
	if req.AllowTrunkPush != nil {
		repo.UpstreamAllowTrunkPush = *req.AllowTrunkPush
	}
	if req.AllowTrunkForcePush != nil {
		repo.UpstreamAllowTrunkForcePush = *req.AllowTrunkForcePush
	}
	if req.UpstreamEvents != nil {
		repo.UpstreamEvents = *req.UpstreamEvents
	}
	if req.ReleaseWorkflow != nil {
		repo.UpstreamReleaseWorkflow = strings.TrimSpace(*req.ReleaseWorkflow)
		if repo.UpstreamReleaseWorkflow == "" {
			repo.UpstreamReleaseWorkflow = domain.DefaultUpstreamReleaseWorkflow
		}
	}
	if err := validateUpstreamEvents(repo); err != nil {
		return nil, err
	}

	if err := d.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.UpdateRepo(ctx, repo); err != nil {
			return err
		}
		if !sameGitHubRepo(oldURL, repo.UpstreamURL) {
			// Another repository's events do not continue this feed.
			if err := tx.DeleteUpstreamFeed(ctx, repo.ID); err != nil {
				return err
			}
		}
		if !repo.UpstreamEvents {
			return nil
		}
		_, err := tx.EnsureUpstreamFeed(ctx, repo.ID)
		return err
	}); err != nil {
		return nil, err
	}
	d.cache.Delete(name)
	return d.Repository(ctx, name)
}

// SyncUpstream performs inbound-only selective sync (GitHub -> Combine) of allowlisted
// public branches (UpdateRefCAS fast-forward) and tags (create-only import).
func (d *Backend) SyncUpstream(ctx context.Context, name string, opts SyncOptions) (*SyncResult, error) {
	return d.syncUpstream(ctx, name, opts, false)
}

// Triggers of automatic upstream syncs, as counted in metrics.
const (
	AutoSyncRelease  = "release"
	AutoSyncSchedule = "schedule"
)

// AutoSyncUpstream runs SyncUpstream for a repository whose sync mode is auto
// and leaves every other repository alone. Failures are logged, counted and,
// like any sync, recorded in the repository's last sync status. It reports
// whether a sync ran and succeeded.
func (d *Backend) AutoSyncUpstream(ctx context.Context, name, trigger string) bool {
	_, err := d.syncUpstream(ctx, name, SyncOptions{}, true)
	switch {
	case errors.Is(err, errNotAutoSync):
		return false
	case err != nil:
		if ctx.Err() == nil {
			d.logger.Error("automatic upstream sync failed", "repo", name, "trigger", trigger, "err", err)
		}
		upstreamAutoSyncsTotal.WithLabelValues(trigger, "error").Inc()
		return false
	}
	upstreamAutoSyncsTotal.WithLabelValues(trigger, "success").Inc()
	return true
}

// errNotAutoSync means a repository has no upstream or its mode is not auto.
var errNotAutoSync = errors.New("upstream sync mode is not auto")

func (d *Backend) syncUpstream(ctx context.Context, name string, opts SyncOptions, autoOnly bool) (*SyncResult, error) {
	name = utils.SanitizeRepo(name)
	mu := d.repoSyncLock(name)
	mu.Lock()
	defer mu.Unlock()

	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrRepoNotFound
		}
		return nil, err
	}
	// Checked under the lock, so a mode changed meanwhile is respected.
	if autoOnly && (repo.UpstreamURL == "" || repo.UpstreamSyncMode != domain.UpstreamSyncAuto) {
		return nil, errNotAutoSync
	}
	if repo.UpstreamURL == "" {
		return nil, fmt.Errorf("%w: repository %q has no upstream_url configured", ErrUpstreamValidation, name)
	}
	if err := validateAllowlists(repo.UpstreamPublicBranches, repo.UpstreamPublicTags); err != nil {
		return nil, err
	}
	conn, err := d.connectUpstream(ctx, repo.UpstreamURL)
	if err != nil {
		return nil, err
	}

	r, err := d.OpenRepo(name)
	if err != nil {
		return nil, err
	}

	start := time.Now()
	res, syncErr := d.syncRepoLocked(ctx, r, repo, opts, conn)
	upstreamSyncDurationSeconds.Observe(time.Since(start).Seconds())

	if !opts.DryRun {
		now := time.Now().UTC()
		status, message := "ok", ""
		if syncErr != nil {
			status, message = "error", syncErr.Error()
		}
		// Read again: a setting such as private may have changed during the sync.
		if updateErr := d.store.Transaction(ctx, func(tx domain.Store) error {
			repo, err := tx.GetRepoByName(ctx, name)
			if err != nil {
				return err
			}
			repo.UpstreamLastSyncAt, repo.UpstreamLastSyncStatus, repo.UpstreamLastSyncError = &now, status, message
			return tx.UpdateRepo(ctx, repo)
		}); updateErr != nil {
			d.logger.Error("failed to record upstream sync status", "repo", name, "err", updateErr)
		}
		d.cache.Delete(name)
	}

	if syncErr != nil {
		upstreamSyncRunsTotal.WithLabelValues("error").Inc()
		return res, syncErr
	}
	upstreamSyncRunsTotal.WithLabelValues("success").Inc()
	return res, nil
}

func (d *Backend) syncRepoLocked(ctx context.Context, r *git.Repository, repo *domain.Repo, opts SyncOptions, conn *upstreamConn) (*SyncResult, error) {
	env, err := d.upstreamGitEnv(ctx, os.Environ(), repo.UpstreamURL, conn)
	if err != nil {
		return nil, err
	}

	upstreamHeads, upstreamTags, err := lsRemoteHeadsAndTags(ctx, r.Path, repo.UpstreamURL, env, conn.net)
	if err != nil {
		return nil, err
	}

	matchedBranches := filterMatchingRefs(upstreamHeads, repo.UpstreamPublicBranches)
	matchedTags := filterMatchingRefs(upstreamTags, repo.UpstreamPublicTags)

	res := &SyncResult{
		Repo:        repo.Name,
		UpstreamURL: repo.UpstreamURL,
		DryRun:      opts.DryRun,
	}

	if !opts.DryRun && (len(matchedBranches) > 0 || len(matchedTags) > 0) {
		refspecs := make([]string, 0, len(matchedBranches)+len(matchedTags))
		for b := range matchedBranches {
			refspecs = append(refspecs, fmt.Sprintf("refs/heads/%s:refs/remotes/upstream/heads/%s", b, b))
		}
		for t := range matchedTags {
			refspecs = append(refspecs, fmt.Sprintf("refs/tags/%s:refs/remotes/upstream/tags/%s", t, t))
		}
		sort.Strings(refspecs)

		args := append([]string{"fetch", "--no-tags", repo.UpstreamURL}, refspecs...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = r.Path
		cmd.Env = env
		if out, fetchErr := cmd.CombinedOutput(); fetchErr != nil {
			return res, fmt.Errorf("git fetch upstream: %w: %s", fetchErr, conn.net.Redact(strings.TrimSpace(string(out))))
		}
	}

	localHeads, err := r.ForEachRef(ctx, "refs/heads")
	if err != nil {
		return res, err
	}
	localTags, err := r.ForEachRef(ctx, "refs/tags")
	if err != nil {
		return res, err
	}

	var conflicts []string

	branchNames := sortedKeys(matchedBranches)
	for _, branch := range branchNames {
		remoteOID := matchedBranches[branch]
		fullRef := "refs/heads/" + branch
		localOID, exists := localHeads[fullRef]
		if !exists {
			change := RefSyncChange{Ref: fullRef, Action: "created", OldOID: git.ZeroOID, NewOID: remoteOID}
			if !opts.DryRun {
				if err := r.UpdateRefCAS(ctx, fullRef, remoteOID, git.ZeroOID); err != nil {
					return res, err
				}
			}
			res.Branches = append(res.Branches, change)
			continue
		}
		if localOID == remoteOID {
			res.Branches = append(res.Branches, RefSyncChange{Ref: fullRef, Action: "unchanged", OldOID: localOID, NewOID: remoteOID})
			continue
		}
		if opts.DryRun {
			res.Branches = append(res.Branches, RefSyncChange{Ref: fullRef, Action: "fast_forwarded", OldOID: localOID, NewOID: remoteOID})
			continue
		}
		anc, err := r.IsAncestor(ctx, localOID, remoteOID)
		if err != nil {
			return res, err
		}
		if !anc {
			reason := fmt.Sprintf("branch %s diverged from upstream (%s vs %s)", branch, shortOID(localOID), shortOID(remoteOID))
			conflicts = append(conflicts, reason)
			res.Branches = append(res.Branches, RefSyncChange{Ref: fullRef, Action: "conflict", OldOID: localOID, NewOID: remoteOID, Reason: reason})
			continue
		}
		if err := r.UpdateRefCAS(ctx, fullRef, remoteOID, localOID); err != nil {
			return res, err
		}
		res.Branches = append(res.Branches, RefSyncChange{Ref: fullRef, Action: "fast_forwarded", OldOID: localOID, NewOID: remoteOID})
		// Local pull requests whose commits landed upstream are merged now.
		d.ReconcileMergedPullRequestsByAncestry(ctx, repo, branch, localOID, remoteOID, nil)
	}

	tagNames := sortedKeys(matchedTags)
	for _, tag := range tagNames {
		remoteOID := matchedTags[tag]
		fullRef := "refs/tags/" + tag
		localOID, exists := localTags[fullRef]
		if !exists {
			if !opts.DryRun {
				if err := r.UpdateRefCAS(ctx, fullRef, remoteOID, git.ZeroOID); err != nil {
					return res, err
				}
			}
			res.Tags = append(res.Tags, RefSyncChange{Ref: fullRef, Action: "created", OldOID: git.ZeroOID, NewOID: remoteOID})
			continue
		}
		if localOID == remoteOID {
			res.Tags = append(res.Tags, RefSyncChange{Ref: fullRef, Action: "unchanged", OldOID: localOID, NewOID: remoteOID})
			continue
		}
		reason := fmt.Sprintf("tag %s already exists with differing commit (%s vs %s)", tag, shortOID(localOID), shortOID(remoteOID))
		conflicts = append(conflicts, reason)
		res.Tags = append(res.Tags, RefSyncChange{Ref: fullRef, Action: "conflict", OldOID: localOID, NewOID: remoteOID, Reason: reason})
	}

	if len(conflicts) > 0 {
		return res, fmt.Errorf("%w: %s", ErrUpstreamConflict, strings.Join(conflicts, "; "))
	}
	return res, nil
}

// PublishBranch explicitly pushes a single local branch from Combine to upstream GitHub
// via server-held credentials, blocking trunk targets unless allow_trunk_push && CallerIsAdmin.
// Only ForceWithLease permits a non-fast-forward push; see checkTrunkForcePublish for trunk.
func (d *Backend) PublishBranch(ctx context.Context, name string, opts PublishBranchOptions) (*PublishResult, error) {
	name = utils.SanitizeRepo(name)
	branch := strings.TrimPrefix(strings.TrimSpace(opts.Branch), "refs/heads/")
	if err := ValidateBranchName(branch); err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, err
	}
	target := strings.TrimPrefix(strings.TrimSpace(opts.UpstreamBranch), "refs/heads/")
	if target == "" {
		target = branch
	}
	if err := ValidateBranchName(target); err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, err
	}

	mu := d.repoSyncLock(name)
	mu.Lock()
	defer mu.Unlock()

	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrRepoNotFound
		}
		return nil, err
	}
	if repo.UpstreamURL == "" {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, fmt.Errorf("%w: repository %q has no upstream_url configured", ErrUpstreamValidation, name)
	}
	conn, err := d.connectUpstream(ctx, repo.UpstreamURL)
	if err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, err
	}

	r, err := d.OpenRepo(name)
	if err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, err
	}

	commitOID, err := r.ShowRefVerify("refs/heads/" + branch)
	if err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, fmt.Errorf("%w: branch %q not found in repository: %w", git.ErrReferenceNotExist, branch, err)
	}

	isTrunk := matchesAnyGlob(repo.UpstreamPublicBranches, target) || (r.DefaultBranch() != "" && r.DefaultBranch() == target)
	if isTrunk && (!repo.UpstreamAllowTrunkPush || !opts.CallerIsAdmin) {
		upstreamPublishTotal.WithLabelValues("denied").Inc()
		return nil, fmt.Errorf("%w: cannot publish to trunk branch %q unless allow_trunk_push is enabled and caller has repo:admin", ErrTrunkProtected, target)
	}

	var lease string
	if opts.ForceWithLease != nil {
		lease = *opts.ForceWithLease
		if err := validateLease(lease, len(commitOID)); err != nil {
			upstreamPublishTotal.WithLabelValues("error").Inc()
			return nil, err
		}
		if isTrunk || target == "main" || target == "master" {
			if err := checkTrunkForcePublish(repo, opts, target); err != nil {
				upstreamPublishTotal.WithLabelValues("denied").Inc()
				return nil, err
			}
		}
	}

	res := &PublishResult{
		Repo:           name,
		Branch:         branch,
		UpstreamBranch: target,
		Commit:         commitOID,
		UpstreamURL:    repo.UpstreamURL,
		DryRun:         opts.DryRun,
		Pushed:         false,
		Forced:         lease != "",
	}
	if opts.DryRun && lease == "" {
		upstreamPublishTotal.WithLabelValues("dry_run").Inc()
		return res, nil
	}

	env, err := d.upstreamGitEnv(ctx, os.Environ(), repo.UpstreamURL, conn)
	if err != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		return nil, err
	}

	if lease != "" {
		upstreamDefault, current, err := lsRemoteHeadAndBranch(ctx, r.Path, repo.UpstreamURL, target, env, conn.net)
		if err != nil {
			upstreamPublishTotal.WithLabelValues("error").Inc()
			return nil, err
		}
		// The upstream's default branch can differ from Combine's. If it is
		// unknown, any branch could be it.
		if upstreamDefault == "" || upstreamDefault == target {
			if err := checkTrunkForcePublish(repo, opts, target); err != nil {
				upstreamPublishTotal.WithLabelValues("denied").Inc()
				return nil, err
			}
		}
		if current != lease {
			upstreamPublishTotal.WithLabelValues("error").Inc()
			if current == "" {
				return nil, fmt.Errorf("%w: stale lease: upstream has no branch %q", ErrUpstreamConflict, target)
			}
			return nil, fmt.Errorf("%w: stale lease: upstream branch %q is at %s, not the expected %s", ErrUpstreamConflict, target, current, lease)
		}
	}
	if opts.DryRun {
		upstreamPublishTotal.WithLabelValues("dry_run").Inc()
		return res, nil
	}

	finishAudit := func(string) {}
	if lease != "" {
		if finishAudit, err = d.auditForcePublish(ctx, res, lease, opts.Caller); err != nil {
			upstreamPublishTotal.WithLabelValues("error").Inc()
			return nil, err
		}
	}

	// Push the resolved commit to exactly one branch (never --all, --mirror,
	// --tags or --force), so what is recorded is what is pushed.
	args := []string{"push"}
	if lease != "" {
		args = append(args, fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", target, lease))
	}
	args = append(args, repo.UpstreamURL, fmt.Sprintf("%s:refs/heads/%s", commitOID, target))
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Path
	cmd.Env = env
	if out, pushErr := cmd.CombinedOutput(); pushErr != nil {
		upstreamPublishTotal.WithLabelValues("error").Inc()
		outStr := conn.net.Redact(strings.TrimSpace(string(out)))
		lower := strings.ToLower(outStr)
		if strings.Contains(lower, "non-fast-forward") || strings.Contains(lower, "rejected") {
			finishAudit(domain.ForcePublishRejected)
			if lease == "" && (strings.Contains(lower, "non-fast-forward") || strings.Contains(lower, "fetch first")) {
				return nil, fmt.Errorf("%w: %s\nIf the branch was rewritten on purpose, retry with force_with_lease (--force-with-lease=<sha>) set to the full commit SHA the upstream branch is expected to be at", ErrUpstreamConflict, outStr)
			}
			return nil, fmt.Errorf("%w: %s", ErrUpstreamConflict, outStr)
		}
		finishAudit(domain.ForcePublishError)
		return nil, fmt.Errorf("git push upstream: %w: %s", pushErr, outStr)
	}

	finishAudit(domain.ForcePublishPushed)
	res.Pushed = true
	upstreamPublishTotal.WithLabelValues("success").Inc()
	return res, nil
}

// validateLease requires a full, non-zero commit SHA of oidLen hex digits.
func validateLease(lease string, oidLen int) error {
	if !isFullSHA(lease, oidLen) {
		return fmt.Errorf("%w: force_with_lease must be the full %d-digit lowercase commit SHA expected on the upstream branch, got %q", ErrUpstreamValidation, oidLen, lease)
	}
	return nil
}

// isFullSHA reports whether sha is a non-zero commit SHA of oidLen lowercase hex digits.
func isFullSHA(sha string, oidLen int) bool {
	return len(sha) == oidLen && strings.Trim(sha, "0123456789abcdef") == "" && strings.Trim(sha, "0") != ""
}

// checkTrunkForcePublish refuses to force-publish the trunk branch target
// unless the repository settings and the caller both allow it.
func checkTrunkForcePublish(repo *domain.Repo, opts PublishBranchOptions, target string) error {
	if repo.UpstreamAllowTrunkPush && repo.UpstreamAllowTrunkForcePush && opts.CallerIsAdmin {
		return nil
	}
	return fmt.Errorf("%w: cannot force-publish to trunk branch %q unless allow_trunk_push and allow_trunk_force_push are enabled and caller has repo:admin", ErrTrunkProtected, target)
}

// auditForcePublish logs and durably records a force-publish that is about to
// start. The returned function records its outcome.
func (d *Backend) auditForcePublish(ctx context.Context, res *PublishResult, oldSHA string, caller *domain.Identity) (func(result string), error) {
	rec := &domain.ForcePublish{
		ID:             uuid.NewString(),
		Repo:           res.Repo,
		UpstreamURL:    res.UpstreamURL,
		Branch:         res.Branch,
		UpstreamBranch: res.UpstreamBranch,
		OldSHA:         oldSHA,
		NewSHA:         res.Commit,
		Result:         domain.ForcePublishPending,
		StartedAt:      time.Now(),
	}
	return d.startForceAudit(ctx, rec, caller, "force-publish")
}

// startForceAudit durably records a forced change to an upstream branch
// (action names it, e.g. "force-publish") that is about to start, and logs it.
// The returned function records its outcome.
func (d *Backend) startForceAudit(ctx context.Context, rec *domain.ForcePublish, caller *domain.Identity, action string) (func(result string), error) {
	if caller != nil {
		rec.ActorID, rec.ActorName = caller.ID, caller.Username
	}
	if err := d.store.CreateForcePublish(ctx, rec); err != nil {
		return nil, fmt.Errorf("%s refused, cannot write audit record: %w", action, err)
	}
	logger := d.logger.With("audit_id", rec.ID, "actor", rec.ActorName, "actor_id", rec.ActorID, "repo", rec.Repo,
		"branch", rec.Branch, "upstream_branch", rec.UpstreamBranch, "old_sha", rec.OldSHA, "new_sha", rec.NewSHA)

	return func(result string) {
		logger.Info(action+" to upstream", "result", result)
		// The caller may have disconnected during the push.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := d.store.FinishForcePublish(ctx, rec.ID, result, time.Now()); err != nil {
			logger.Error("failed to record "+action+" outcome", "result", result, "err", err)
		}
	}, nil
}

// lsRemoteHeadAndBranch returns the upstream's default branch and the commit
// branch is at. Either is empty if the upstream does not advertise it.
func lsRemoteHeadAndBranch(ctx context.Context, dir, rawURL, branch string, env []string, net *network.Snapshot) (defaultBranch, oid string, err error) {
	ref := "refs/heads/" + branch
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--symref", rawURL, "HEAD", ref)
	cmd.Dir = dir
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("git ls-remote upstream: %w: %s", err, net.Redact(strings.TrimSpace(stderr.String())))
	}
	for _, line := range strings.Split(string(out), "\n") {
		value, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		// Patterns also match longer refs that end in them, so compare exactly.
		if head, isSymref := strings.CutPrefix(value, "ref: refs/heads/"); isSymref {
			if name == "HEAD" {
				defaultBranch = head
			}
		} else if name == ref {
			oid = value
		}
	}
	return defaultBranch, oid, nil
}

func (d *Backend) detectUpstreamDefaultBranch(ctx context.Context, rawURL string, conn *upstreamConn) string {
	env, err := d.upstreamGitEnv(ctx, os.Environ(), rawURL, conn)
	if err != nil {
		return ""
	}

	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--symref", rawURL, "HEAD")
	if d.cfg.DataDir != "" {
		cmd.Dir = d.cfg.DataDir
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "ref: refs/heads/") {
			rest := strings.TrimPrefix(line, "ref: refs/heads/")
			if br, _, ok := strings.Cut(rest, "\t"); ok {
				return strings.TrimSpace(br)
			}
		}
	}
	return ""
}

func lsRemoteHeadsAndTags(ctx context.Context, dir, rawURL string, env []string, net *network.Snapshot) (heads, tags map[string]string, err error) {
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--heads", "--tags", rawURL)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, nil, fmt.Errorf("git ls-remote upstream: %w: %s", err, net.Redact(strings.TrimSpace(string(out))))
	}
	heads = make(map[string]string)
	tags = make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		oid, ref := fields[0], fields[1]
		if strings.HasSuffix(ref, "^{}") {
			continue
		}
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			heads[strings.TrimPrefix(ref, "refs/heads/")] = oid
		case strings.HasPrefix(ref, "refs/tags/"):
			tags[strings.TrimPrefix(ref, "refs/tags/")] = oid
		}
	}
	return heads, tags, nil
}

func filterMatchingRefs(refs map[string]string, patterns []string) map[string]string {
	out := make(map[string]string)
	if len(patterns) == 0 {
		return out
	}
	for name, oid := range refs {
		if matchesAnyGlob(patterns, name) {
			out[name] = oid
		}
	}
	return out
}

func matchesAnyGlob(patterns []string, value string) bool {
	for _, p := range patterns {
		g, err := glob.Compile(p)
		if err != nil {
			continue
		}
		if g.Match(value) {
			return true
		}
	}
	return false
}

func normalizeStringSlice(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if _, ok := seen[it]; ok {
			continue
		}
		seen[it] = struct{}{}
		out = append(out, it)
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}

func pickImportedHeadBranch(branches []RefSyncChange) string {
	for _, want := range []string{"refs/heads/main", "refs/heads/master"} {
		for _, b := range branches {
			if b.Ref == want {
				return strings.TrimPrefix(b.Ref, "refs/heads/")
			}
		}
	}
	if len(branches) > 0 {
		return strings.TrimPrefix(branches[0].Ref, "refs/heads/")
	}
	return ""
}
