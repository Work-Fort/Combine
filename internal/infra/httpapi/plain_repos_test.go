package web

import (
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

// The answers of api_repos.go before they had Proto types.

type repoResponse struct {
	Name                   string     `json:"name"`
	Description            string     `json:"description"`
	ProjectName            string     `json:"project_name"`
	Private                bool       `json:"private"`
	Mirror                 bool       `json:"mirror"`
	Hidden                 bool       `json:"hidden"`
	UpstreamURL            string     `json:"upstream_url,omitempty"`
	UpstreamPublicBranches []string   `json:"upstream_public_branches,omitempty"`
	UpstreamPublicTags     []string   `json:"upstream_public_tags,omitempty"`
	UpstreamSyncMode       string     `json:"upstream_sync_mode,omitempty"`
	UpstreamAllowTrunkPush bool       `json:"upstream_allow_trunk_push,omitempty"`
	UpstreamLastSyncAt     *time.Time `json:"upstream_last_sync_at,omitempty"`
	UpstreamLastSyncStatus string     `json:"upstream_last_sync_status,omitempty"`
	UpstreamLastSyncError  string     `json:"upstream_last_sync_error,omitempty"`
	UpstreamEvents         bool       `json:"upstream_events"`
	AllowSquashMerge       bool       `json:"allow_squash_merge"`
	AllowMergeCommit       bool       `json:"allow_merge_commit"`
	AllowRebaseMerge       bool       `json:"allow_rebase_merge"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`

	UpstreamAllowTrunkForcePush bool `json:"upstream_allow_trunk_force_push,omitempty"`

	DefaultBranch string `json:"default_branch,omitempty"`

	// Added later, and left out if not set.
	ProjectID           string              `json:"project_id,omitempty"`
	ID                  string              `json:"id,omitempty"`
	MergePolicy         domain.MergeCeiling `json:"merge_policy,omitempty"` // a number, as 7 has no name
	MergePolicyRevision int64               `json:"merge_policy_revision,omitempty"`
}

func repoToResponse(r *domain.Repo) repoResponse {
	resp := repoResponse{
		Name:                   r.Name,
		Description:            r.Description,
		ProjectName:            r.ProjectName,
		Private:                r.Private,
		Mirror:                 r.Mirror,
		Hidden:                 r.Hidden,
		UpstreamURL:            r.UpstreamURL,
		UpstreamPublicBranches: r.UpstreamPublicBranches,
		UpstreamPublicTags:     r.UpstreamPublicTags,
		UpstreamAllowTrunkPush: r.UpstreamAllowTrunkPush,
		UpstreamLastSyncAt:     r.UpstreamLastSyncAt,
		UpstreamLastSyncStatus: r.UpstreamLastSyncStatus,
		UpstreamLastSyncError:  r.UpstreamLastSyncError,
		UpstreamEvents:         r.UpstreamEvents,
		AllowSquashMerge:       r.AllowSquashMerge,
		AllowMergeCommit:       r.AllowMergeCommit,
		AllowRebaseMerge:       r.AllowRebaseMerge,
		CreatedAt:              r.CreatedAt,
		UpdatedAt:              r.UpdatedAt,

		UpstreamAllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,

		ProjectID: r.ProjectID,
		ID:        repoID(r), MergePolicy: r.MergeCeiling, MergePolicyRevision: r.MergeCeilingRevision,
	}
	if r.UpstreamURL != "" {
		resp.UpstreamSyncMode = r.UpstreamSyncMode
	}
	return resp
}

type upstreamStatusResponse struct {
	Repo           string     `json:"repo"`
	UpstreamURL    string     `json:"upstream_url"`
	PublicBranches []string   `json:"public_branches"`
	PublicTags     []string   `json:"public_tags"`
	SyncMode       string     `json:"sync_mode"`
	AllowTrunkPush bool       `json:"allow_trunk_push"`
	LastSyncAt     *time.Time `json:"last_sync_at,omitempty"`
	LastSyncStatus string     `json:"last_sync_status,omitempty"`
	LastSyncError  string     `json:"last_sync_error,omitempty"`

	AllowTrunkForcePush bool `json:"allow_trunk_force_push"`

	UpstreamEvents  bool                     `json:"upstream_events"`
	ReleaseWorkflow string                   `json:"release_workflow"`
	EventSources    []upstreamSourceResponse `json:"event_sources"`
}

// upstreamSourceResponse is the last poll status of one upstream event source.
type upstreamSourceResponse struct {
	Source        string     `json:"source"`
	Status        string     `json:"status"`
	Error         string     `json:"error,omitempty"`
	LastPollAt    *time.Time `json:"last_poll_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func upstreamFromRepo(r *domain.Repo, states []*domain.UpstreamPollState) upstreamStatusResponse {
	sources := []upstreamSourceResponse{}
	for _, s := range states {
		sources = append(sources, upstreamSourceResponse{
			Source: s.Source, Status: s.Status, Error: s.Error,
			LastPollAt: timePtr(s.LastPollAt), LastSuccessAt: timePtr(s.LastSuccessAt),
		})
	}
	branches := r.UpstreamPublicBranches
	if branches == nil {
		branches = []string{}
	}
	tags := r.UpstreamPublicTags
	if tags == nil {
		tags = []string{}
	}
	mode := r.UpstreamSyncMode
	if mode == "" {
		mode = domain.UpstreamSyncOff
	}
	return upstreamStatusResponse{
		Repo:           r.Name,
		UpstreamURL:    r.UpstreamURL,
		PublicBranches: branches,
		PublicTags:     tags,
		SyncMode:       mode,
		AllowTrunkPush: r.UpstreamAllowTrunkPush,
		LastSyncAt:     r.UpstreamLastSyncAt,
		LastSyncStatus: r.UpstreamLastSyncStatus,
		LastSyncError:  r.UpstreamLastSyncError,

		AllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,

		UpstreamEvents:  r.UpstreamEvents,
		ReleaseWorkflow: r.UpstreamReleaseWorkflow,
		EventSources:    sources,
	}
}

func TestRepoAnswersStayPlain(t *testing.T) {
	samePlainFor(t, repoToResponse, showRepo(t.Context()), &domain.Repo{})
	// The sync mode is only sent with an upstream.
	samePlainFor(t, repoToResponse, showRepo(t.Context()), &domain.Repo{UpstreamSyncMode: "auto", UpstreamPublicTags: []string{}})
	for _, states := range [][]*domain.UpstreamPollState{nil, {{}}, {filled[*domain.UpstreamPollState]()}} {
		samePlainFor(t, func(r *domain.Repo) upstreamStatusResponse { return upstreamFromRepo(r, states) },
			func(r *domain.Repo) *combinev1.RepoUpstream { return upstreamToProto(r, states) }, &domain.Repo{})
	}
	samePlainFor(t, same, syncToProto, &backend.SyncResult{Branches: []backend.RefSyncChange{}})
	samePlainFor(t, same, unpublishToProto, &backend.UnpublishResult{})
	repo, sync := filled[*domain.Repo](), filled[*backend.SyncResult]()
	samePlain(t, map[string]any{"repo": repoToResponse(repo), "sync": sync},
		&combinev1.ImportRepoResponse{Repo: repoToProto(t.Context(), repo), Sync: syncToProto(sync)})
	samePlain(t, map[string]any{"error": "e", "sync": sync}, &combinev1.SyncUpstreamConflict{Error: "e", Sync: syncToProto(sync)})
}

// A missing list of patterns stays as it is, an empty one empties it.
func TestUpdateUpstreamLists(t *testing.T) {
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{UpstreamAllowPrivate: true}, log.New(&strings.Builder{}))
	a := &browseAPI{t: t, router: router}
	const path = "/repos/app/upstream"
	a.expect(201, "root", "POST", "/repos", `{"name":"app"}`, `"private":false`)
	a.expect(200, "root", "PATCH", path, `{"upstream_url":"https://github.com/acme/app","public_branches":["main"],"public_tags":["v*"]}`, `"public_tags":["v*"]`)
	a.expect(200, "root", "PATCH", path, `{"sync_mode":"manual","public_tags":null}`, `"public_tags":["v*"]`)
	a.expect(200, "root", "PATCH", path, `{"public_tags":[]}`, `"public_tags":[]`)
	a.expect(200, "root", "GET", path, "", `"public_branches":["main"]`)
	a.expect(400, "root", "PATCH", path, `{"public_tags":[1]}`, "invalid request body")
	a.expect(400, "root", "PATCH", path, `{"public_tags":"v*"}`, "invalid request body")
}
