package backend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Work-Fort/Combine/internal/domain"
)

// workflowFile matches the file name of a workflow, without its directory.
var workflowFile = regexp.MustCompile(`^[^/\\[:cntrl:]]+\.ya?ml$`)

// ForgeDispatchRequest asks to start a workflow. The actor is for the audit
// trail.
type ForgeDispatchRequest struct {
	Workflow string
	// Ref is the branch or tag to run on; empty means the forge's default
	// branch.
	Ref       string
	Inputs    map[string]string
	Authorize ForgeCIAuthorizer
	ActorID   string
	ActorName string
}

// ForgeDispatchResult reports a started workflow. RunID is 0 when the forge
// started the run but Combine could not tell which one it is; Note says so.
type ForgeDispatchResult struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Ref      string `json:"ref"`
	RunID    int64  `json:"run_id,omitempty"`
	HTMLURL  string `json:"html_url,omitempty"`
	Note     string `json:"note,omitempty"`
}

// dispatchBranch returns the branch that ref can only mean if the forge gets its
// full name, or "" if ref is a tag, looks like a commit, or is unclear.
func dispatchBranch(ref string) string {
	branch, full := strings.CutPrefix(ref, branchRefPrefix)
	if !full && commitSHA.MatchString(ref) || ValidateBranchName(branch) != nil ||
		strings.ContainsAny(branch, `~^:\`) || strings.Contains(branch, "@{") ||
		strings.ContainsFunc(branch, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return ""
	}
	return branch
}

// DispatchForgeWorkflow starts a workflow by hand on the repository's upstream
// forge and returns the new run.
func (d *Backend) DispatchForgeWorkflow(ctx context.Context, name string, req ForgeDispatchRequest) (*ForgeDispatchResult, error) {
	if !workflowFile.MatchString(req.Workflow) {
		return nil, fmt.Errorf("%w: %q is not a workflow file name such as check.yml", ErrInvalidCIRequest, req.Workflow)
	}
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, err
	}
	ci, err := d.forgeCI(ref)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()

	gitRef := strings.TrimSpace(req.Ref)
	isBranch := gitRef == ""
	if gitRef == "" {
		f, err := d.forge(ref)
		if err != nil {
			return nil, err
		}
		settings, err := f.GetRepoSettings(ctx, ref)
		if err != nil {
			return nil, err
		}
		if settings.DefaultBranch == nil || *settings.DefaultBranch == "" {
			return nil, errors.New("forge reported no default branch")
		}
		gitRef = *settings.DefaultBranch
	}

	// sentRef is what the forge gets. A caller limited to branches must not reach
	// a tag with the name of a branch, so for them it is the full name.
	sentRef := gitRef
	if !req.Authorize.outsideBranches() {
		branch := gitRef
		if !isBranch {
			branch = dispatchBranch(gitRef)
		}
		if err := req.Authorize.branch(branch, fmt.Sprintf("the ref %q", gitRef)); err != nil {
			return nil, err
		}
		sentRef = branchRefPrefix + branch
	}

	// Input values may be sensitive, so only their names are logged.
	logger := d.logger.With("audit", "forge_workflow_dispatch", "actor", req.ActorName, "actor_id", req.ActorID,
		"repo", repo.Name, "upstream", ref.String(), "workflow", req.Workflow, "ref", sentRef,
		"inputs", slices.Sorted(maps.Keys(req.Inputs)))
	run, err := ci.DispatchWorkflow(ctx, ref, domain.ForgeDispatch{Workflow: req.Workflow, Ref: sentRef, Inputs: req.Inputs})
	if err != nil {
		if errors.Is(err, domain.ErrForgeDispatchRejected) {
			// The forge's message may quote an input value.
			logger.Warn("forge refused to start a workflow", "err", domain.ErrForgeDispatchRejected)
		} else {
			logger.Warn("failed to start a workflow on the forge", "err", err)
		}
		return nil, err
	}
	res := &ForgeDispatchResult{Repo: repo.Name, Workflow: req.Workflow, Ref: gitRef}
	if run == nil {
		res.Note = "the workflow was started, but its run could not be identified; do not start it again, look for it on the forge"
	} else {
		res.RunID, res.HTMLURL = run.ID, run.HTMLURL
	}
	logger.Info("started a workflow on the forge", "run_id", res.RunID)
	return res, nil
}
