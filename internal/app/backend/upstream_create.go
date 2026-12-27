package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

// CreateUpstreamRepoRequest configures creating a repository on the upstream
// forge and tracking it from a new Combine repository.
type CreateUpstreamRepoRequest struct {
	Name string `json:"name"`
	// Upstream is the forge repository to create, as OWNER/REPO.
	Upstream       string   `json:"upstream"`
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

var (
	// githubOwnerRe matches GitHub user and organization names.
	githubOwnerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	// githubRepoNameRe matches GitHub repository names.
	githubRepoNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// ParseUpstreamRepo parses an upstream forge repository written as
// OWNER/REPO. URLs, a .git suffix and anything else are refused.
func ParseUpstreamRepo(s string) (owner, name string, err error) {
	invalid := func(why string) error {
		return fmt.Errorf("%w: upstream %q must be OWNER/REPO (%s), e.g. Work-Fort/Combine; to track an existing repository by URL use `combine repos import`", ErrUpstreamValidation, s, why)
	}
	if s == "" {
		return "", "", invalid("it is empty")
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "git@") || strings.Contains(s, ":") {
		return "", "", invalid("not a URL")
	}
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return "", "", invalid("exactly two segments")
	}
	owner, name = parts[0], parts[1]
	if !githubOwnerRe.MatchString(owner) || strings.HasSuffix(owner, "-") || strings.Contains(owner, "--") {
		return "", "", invalid("invalid owner")
	}
	if !githubRepoNameRe.MatchString(name) || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return "", "", invalid("invalid repository name")
	}
	if strings.HasSuffix(strings.ToLower(name), ".git") {
		return "", "", invalid("without a .git suffix")
	}
	return owner, name, nil
}

// CreateUpstreamRepository creates the repository req.Upstream on the
// upstream forge (GitHub), then a Combine repository tracking it, like
// ImportUpstreamRepository. Everything that can be checked is checked before
// the forge is called. The forge repository is created empty, so the first
// branch published to it becomes its default branch.
//
// If a local step fails after the forge created the repository, the local
// repository is removed but the forge repository stays: the error says how
// to import it.
func (d *Backend) CreateUpstreamRepository(ctx context.Context, name string, identity *domain.Identity, req CreateUpstreamRepoRequest) (*domain.Repo, *SyncResult, error) {
	name = utils.SanitizeRepo(name)
	if err := utils.ValidateRepo(name); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrUpstreamValidation, err)
	}
	if _, err := d.store.GetRepoByName(ctx, name); err == nil {
		return nil, nil, domain.ErrRepoExist
	} else if !errors.Is(err, domain.ErrRepoNotFound) && !errors.Is(err, domain.ErrNotFound) {
		return nil, nil, err
	}
	if _, err := os.Stat(d.repoPath(name)); err == nil {
		return nil, nil, domain.ErrRepoExist
	}

	owner, upstreamName, err := ParseUpstreamRepo(req.Upstream)
	if err != nil {
		return nil, nil, err
	}
	canonicalURL := "https://" + domain.ForgeHostGitHub + "/" + owner + "/" + upstreamName + ".git"
	cloneURL := canonicalURL
	if d.githubWebURL != "" {
		cloneURL = strings.TrimRight(d.githubWebURL, "/") + "/" + owner + "/" + upstreamName + ".git"
	}
	conn, err := d.connectUpstream(ctx, cloneURL)
	if err != nil {
		return nil, nil, err
	}
	if tok, err := d.readUpstreamToken(ctx, canonicalURL); err != nil || tok == "" {
		if err != nil {
			// The cause names a file path, which belongs in the log only.
			d.logger.Debug("upstream token unavailable", "owner", owner, "err", err)
		}
		return nil, nil, fmt.Errorf("%w: no upstream token for %s", domain.ErrForgeTokenUnavailable, owner)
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
		publicBranches = []string{"main"}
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
		UpstreamURL: canonicalURL, UpstreamEvents: req.UpstreamEvents, UpstreamReleaseWorkflow: releaseWorkflow,
	}); err != nil {
		return nil, nil, err
	}

	ref := domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: owner, Name: upstreamName}
	forge, err := d.forge(ref)
	if err != nil {
		return nil, nil, err
	}
	if !forge.Capabilities().CreateRepo {
		return nil, nil, domain.Unsupported(forge.Kind(), "creating repositories")
	}
	if _, err := forge.CreateRepo(ctx, domain.ForgeCreateRepoRequest{
		Ref: ref, Description: req.Description, Private: req.Private, AutoInit: false,
	}); err != nil {
		if errors.Is(err, domain.ErrForgeRepoExists) {
			return nil, nil, fmt.Errorf("%w: %s/%s; to track it, run `combine repos import %s --upstream %s`",
				domain.ErrForgeRepoExists, owner, upstreamName, name, canonicalURL)
		}
		return nil, nil, err
	}
	d.logger.Info("created upstream repository", "repo", name, "upstream", owner+"/"+upstreamName, "private", req.Private)

	repoRec := &domain.Repo{
		Name:                   name,
		ProjectName:            req.ProjectName,
		Description:            req.Description,
		Private:                req.Private,
		Hidden:                 req.Hidden,
		UpstreamURL:            cloneURL,
		UpstreamPublicBranches: publicBranches,
		UpstreamPublicTags:     publicTags,
		UpstreamSyncMode:       syncMode,
		UpstreamAllowTrunkPush: req.AllowTrunkPush,

		UpstreamAllowTrunkForcePush: req.AllowTrunkForcePush,

		UpstreamEvents:          req.UpstreamEvents,
		UpstreamReleaseWorkflow: releaseWorkflow,
	}
	repo, syncRes, err := d.initTrackedRepo(ctx, repoRec, identity, conn, concreteBranch(publicBranches[0]))
	if err != nil {
		return nil, nil, &PartialUpstreamCreateError{Name: name, Upstream: owner + "/" + upstreamName, URL: canonicalURL, Err: err}
	}
	return repo, syncRes, nil
}

// PartialUpstreamCreateError is returned when the forge created the upstream
// repository but Combine could not set up its own. It wraps the cause.
type PartialUpstreamCreateError struct {
	Name, Upstream, URL string
	Err                 error
}

func (e *PartialUpstreamCreateError) Error() string {
	return fmt.Sprintf("%s (%s) was created on GitHub and was not deleted, but the Combine repository %s could not be set up: %v; "+
		"recover with `combine repos import %s --upstream %s`", e.Upstream, e.URL, e.Name, e.Err, e.Name, e.URL)
}

func (e *PartialUpstreamCreateError) Unwrap() error { return e.Err }

// concreteBranch returns pattern if it names one branch, not a glob.
func concreteBranch(pattern string) string {
	if strings.HasPrefix(pattern, "!") || strings.ContainsAny(pattern, `*?[]{}\`) {
		return ""
	}
	if ValidateBranchName(pattern) != nil {
		return ""
	}
	return pattern
}
