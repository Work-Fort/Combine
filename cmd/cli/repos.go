package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type repoItem struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ProjectName string    `json:"project_name"`
	Private     bool      `json:"private"`
	Mirror      bool      `json:"mirror"`
	Hidden      bool      `json:"hidden"`
	AllowSquash bool      `json:"allow_squash_merge"`
	AllowMerge  bool      `json:"allow_merge_commit"`
	AllowRebase bool      `json:"allow_rebase_merge"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NewReposCmd returns the Bash-first `combine repos` command group.
func NewReposCmd() *cobra.Command {
	opts := &cliOptions{}

	reposCmd := &cobra.Command{
		Use:   "repos",
		Short: "Manage Combine Git repositories",
		Long:  "Create, inspect, update, list, and delete repositories via Combine's REST API.",
	}
	opts.bindPersistentFlags(reposCmd)

	reposCmd.AddCommand(
		newReposListCmd(opts),
		newReposGetCmd(opts),
		newReposCreateCmd(opts),
		newReposUpdateCmd(opts),
		newReposDeleteCmd(opts),
		newReposImportCmd(opts),
		newReposUpstreamCmd(opts),
		newReposSyncCmd(opts),
		newReposPublishCmd(opts),
		newReposUnpublishCmd(opts),
		newReposEventsCmd(opts),
		newReposForgeCmd(opts),
	)
	return reposCmd
}

func newReposListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List accessible repositories",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items []repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/api/v1/repos", nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NAME\tPRIVATE\tHIDDEN\tDESCRIPTION")
			for _, r := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%t\t%t\t%s\n", r.Name, r.Private, r.Hidden, oneLine(r.Description, 60))
			}
			return tw.Flush()
		},
	}
}

func newReposGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo>",
		Short: "Show repository metadata",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var item repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0]), nil, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "name:\t%s\nprivate:\t%t\nhidden:\t%t\nproject:\t%s\ndescription:\t%s\nallow_squash_merge:\t%t\nallow_merge_commit:\t%t\nallow_rebase_merge:\t%t\n",
				item.Name, item.Private, item.Hidden, item.ProjectName, item.Description, item.AllowSquash, item.AllowMerge, item.AllowRebase)
			return tw.Flush()
		},
	}
}

func newReposCreateCmd(opts *cliOptions) *cobra.Command {
	var (
		desc           string
		private        bool
		upstream       string
		projectName    string
		syncMode       string
		allowTrunkPush bool
		trunkForcePush bool
		publicBranches []string
		publicTags     []string
		events         bool
		releaseFlow    string
	)
	// Flags that configure upstream tracking and so need --upstream.
	upstreamOnly := []string{"public-branch", "public-tag", "sync-mode", "allow-trunk-push", "allow-trunk-force-push", "upstream-events", "release-workflow"}

	createCmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new repository, optionally also on GitHub (--upstream)",
		Long: `Create a new repository.

With --upstream OWNER/REPO, the repository is also created on GitHub, empty,
and the new Combine repository tracks it, as if imported with
` + "`combine repos import`" + `. --private applies to both. This needs the
repo:forge_admin capability besides repo:admin. The first branch you publish
becomes GitHub's default branch. If OWNER/REPO already exists on GitHub,
import it instead.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if upstream == "" {
				for _, f := range upstreamOnly {
					if c.Flags().Changed(f) {
						return fmt.Errorf("--%s needs --upstream", f)
					}
				}
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			payload := map[string]any{
				"name": args[0],
			}
			if desc != "" {
				payload["description"] = desc
			}
			if c.Flags().Changed("private") {
				payload["private"] = private
			}
			if projectName != "" {
				payload["project_name"] = projectName
			}
			if upstream == "" {
				var item repoItem
				raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos", payload, &item)
				if err != nil {
					return err
				}
				if opts.jsonOut {
					return writeJSONBytes(c.OutOrStdout(), raw)
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (private=%t)\n", item.Name, item.Private)
				return err
			}

			payload["upstream"] = upstream
			if c.Flags().Changed("allow-trunk-push") {
				payload["allow_trunk_push"] = allowTrunkPush
			}
			if c.Flags().Changed("allow-trunk-force-push") {
				payload["allow_trunk_force_push"] = trunkForcePush
			}
			if len(publicBranches) > 0 {
				payload["public_branches"] = publicBranches
			}
			if len(publicTags) > 0 {
				payload["public_tags"] = publicTags
			}
			if syncMode != "" {
				payload["sync_mode"] = syncMode
			}
			addEventFlags(c, payload, events, releaseFlow)

			var resp struct {
				Repo repoItem               `json:"repo"`
				Sync upstreamSyncResultItem `json:"sync"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos", payload, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (private=%t) tracking new GitHub repository %s (%s)\n",
				resp.Repo.Name, resp.Repo.Private, upstream, resp.Sync.UpstreamURL)
			return err
		},
	}
	createCmd.Flags().StringVar(&desc, "description", "", "Repository description")
	createCmd.Flags().BoolVar(&private, "private", false, "Make repository private (on GitHub too with --upstream)")
	createCmd.Flags().StringVar(&upstream, "upstream", "", "Also create this GitHub repository, as OWNER/REPO, and track it")
	createCmd.Flags().StringVar(&projectName, "project-name", "", "Project display name")
	createCmd.Flags().StringVar(&projectName, "project", "", "Alias of --project-name")
	createCmd.Flags().StringSliceVar(&publicBranches, "public-branch", nil, "Allowlisted public branch pattern (repeatable, default main; needs --upstream)")
	createCmd.Flags().StringSliceVar(&publicTags, "public-tag", nil, "Allowlisted public tag pattern (repeatable, e.g. v*; needs --upstream)")
	createCmd.Flags().StringVar(&syncMode, "sync-mode", "", "The "+syncModeHelp+" (default manual; needs --upstream)")
	createCmd.Flags().BoolVar(&allowTrunkPush, "allow-trunk-push", false, "Allow pushing/merging directly to local trunk branch (needs --upstream)")
	createCmd.Flags().BoolVar(&trunkForcePush, "allow-trunk-force-push", false, "Let repo admins force-publish trunk with a lease (also needs --allow-trunk-push)")
	bindEventFlags(createCmd, &events, &releaseFlow)
	return createCmd
}

func newReposUpdateCmd(opts *cliOptions) *cobra.Command {
	var desc, projectName string
	var private, hidden bool
	var allowSquash, allowMerge, allowRebase bool

	updateCmd := &cobra.Command{
		Use:   "update <repo>",
		Short: "Update repository settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			if c.Flags().Changed("description") {
				payload["description"] = desc
			}
			if c.Flags().Changed("private") {
				payload["private"] = private
			}
			if c.Flags().Changed("hidden") {
				payload["hidden"] = hidden
			}
			if c.Flags().Changed("project-name") {
				payload["project_name"] = projectName
			}
			if c.Flags().Changed("allow-squash-merge") {
				payload["allow_squash_merge"] = allowSquash
			}
			if c.Flags().Changed("allow-merge-commit") {
				payload["allow_merge_commit"] = allowMerge
			}
			if c.Flags().Changed("allow-rebase-merge") {
				payload["allow_rebase_merge"] = allowRebase
			}
			if len(payload) == 0 {
				return fmt.Errorf("specify at least one field flag to update")
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, apiclient.RepoPath(args[0]), payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated %s (private=%t hidden=%t)\n", item.Name, item.Private, item.Hidden)
			return err
		},
	}
	updateCmd.Flags().StringVar(&desc, "description", "", "New repository description")
	updateCmd.Flags().BoolVar(&private, "private", false, "Set private visibility")
	updateCmd.Flags().BoolVar(&hidden, "hidden", false, "Set hidden flag")
	updateCmd.Flags().StringVar(&projectName, "project-name", "", "Set project display name")
	updateCmd.Flags().BoolVar(&allowSquash, "allow-squash-merge", false, "Allow squash merging of pull requests (default policy: false)")
	updateCmd.Flags().BoolVar(&allowMerge, "allow-merge-commit", true, "Allow merge commits for pull requests (default policy: true)")
	updateCmd.Flags().BoolVar(&allowRebase, "allow-rebase-merge", true, "Allow rebase merging of pull requests (default policy: true)")
	return updateCmd
}

func newReposDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <repo>",
		Short: "Delete a repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			raw, err := client.DoJSON(c.Context(), http.MethodDelete, apiclient.RepoPath(args[0]), nil, nil)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				if len(raw) == 0 {
					return writeJSONBytes(c.OutOrStdout(), []byte(`{"deleted":true}`))
				}
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "deleted %s\n", args[0])
			return err
		},
	}
}

type upstreamRefChangeItem struct {
	Ref    string `json:"ref"`
	Action string `json:"action"`
	OldOID string `json:"old_oid,omitempty"`
	NewOID string `json:"new_oid,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type upstreamSyncResultItem struct {
	Repo        string                  `json:"repo"`
	UpstreamURL string                  `json:"upstream_url"`
	DryRun      bool                    `json:"dry_run"`
	Branches    []upstreamRefChangeItem `json:"branches"`
	Tags        []upstreamRefChangeItem `json:"tags"`
}

type upstreamStatusItem struct {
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

	UpstreamEvents  bool   `json:"upstream_events"`
	ReleaseWorkflow string `json:"release_workflow"`
	EventSources    []struct {
		Source     string     `json:"source"`
		Status     string     `json:"status"`
		Error      string     `json:"error"`
		LastPollAt *time.Time `json:"last_poll_at"`
	} `json:"event_sources"`
}

type publishBranchResultItem struct {
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	UpstreamBranch string `json:"upstream_branch"`
	Commit         string `json:"commit"`
	UpstreamURL    string `json:"upstream_url"`
	DryRun         bool   `json:"dry_run"`
	Pushed         bool   `json:"pushed"`
}

// syncModeHelp describes the sync modes for --sync-mode.
const syncModeHelp = "inbound sync mode: off (never synced automatically), manual (synced only by combine repos sync) " +
	"or auto (also synced by the server after each new upstream release, which needs upstream events, " +
	"and on its upstream_sync_schedule, every 10 minutes by default)"

func newReposImportCmd(opts *cliOptions) *cobra.Command {
	var (
		upstreamURL    string
		desc           string
		projectName    string
		syncMode       string
		private        bool
		allowTrunkPush bool
		trunkForcePush bool
		publicBranches []string
		publicTags     []string
		events         bool
		releaseFlow    string
	)

	importCmd := &cobra.Command{
		Use:   "import <name>",
		Short: "Import a repository from an upstream remote with selective public ref sync",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if upstreamURL == "" {
				return fmt.Errorf("--upstream is required")
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			payload := map[string]any{
				"name":         args[0],
				"upstream_url": upstreamURL,
			}
			if desc != "" {
				payload["description"] = desc
			}
			if projectName != "" {
				payload["project_name"] = projectName
			}
			if c.Flags().Changed("private") {
				payload["private"] = private
			}
			if c.Flags().Changed("allow-trunk-push") {
				payload["allow_trunk_push"] = allowTrunkPush
			}
			if c.Flags().Changed("allow-trunk-force-push") {
				payload["allow_trunk_force_push"] = trunkForcePush
			}
			if len(publicBranches) > 0 {
				payload["public_branches"] = publicBranches
			}
			if len(publicTags) > 0 {
				payload["public_tags"] = publicTags
			}
			if syncMode != "" {
				payload["sync_mode"] = syncMode
			}
			addEventFlags(c, payload, events, releaseFlow)

			var resp struct {
				Repo repoItem               `json:"repo"`
				Sync upstreamSyncResultItem `json:"sync"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos/import", payload, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "imported %s from %s (%d branch(es), %d tag(s))\n",
				resp.Repo.Name, upstreamURL, len(resp.Sync.Branches), len(resp.Sync.Tags))
			return err
		},
	}
	importCmd.Flags().StringVar(&upstreamURL, "upstream", "", "Upstream Git URL (required)")
	importCmd.Flags().StringSliceVar(&publicBranches, "public-branch", nil, "Allowlisted public branch pattern (repeatable, default detected HEAD)")
	importCmd.Flags().StringSliceVar(&publicTags, "public-tag", nil, "Allowlisted public tag pattern (repeatable, e.g. v*)")
	importCmd.Flags().StringVar(&syncMode, "sync-mode", "manual", "The "+syncModeHelp)
	importCmd.Flags().BoolVar(&allowTrunkPush, "allow-trunk-push", false, "Allow pushing/merging directly to local trunk branch")
	importCmd.Flags().BoolVar(&trunkForcePush, "allow-trunk-force-push", false, "Let repo admins force-publish trunk with a lease (also needs --allow-trunk-push)")
	importCmd.Flags().BoolVar(&private, "private", false, "Make repository private")
	importCmd.Flags().StringVar(&desc, "description", "", "Repository description")
	importCmd.Flags().StringVar(&projectName, "project-name", "", "Project display name")
	bindEventFlags(importCmd, &events, &releaseFlow)
	return importCmd
}

func newReposUpstreamCmd(opts *cliOptions) *cobra.Command {
	var (
		upstreamURL    string
		syncMode       string
		allowTrunkPush bool
		trunkForcePush bool
		publicBranches []string
		publicTags     []string
		events         bool
		releaseFlow    string
	)

	upCmd := &cobra.Command{
		Use:   "upstream <repo>",
		Short: "Inspect or update selective upstream sync settings for a repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			if c.Flags().Changed("url") {
				payload["upstream_url"] = upstreamURL
			}
			if c.Flags().Changed("public-branch") {
				payload["public_branches"] = publicBranches
			}
			if c.Flags().Changed("public-tag") {
				payload["public_tags"] = publicTags
			}
			if c.Flags().Changed("sync-mode") {
				payload["sync_mode"] = syncMode
			}
			if c.Flags().Changed("allow-trunk-push") {
				payload["allow_trunk_push"] = allowTrunkPush
			}
			if c.Flags().Changed("allow-trunk-force-push") {
				payload["allow_trunk_force_push"] = trunkForcePush
			}
			addEventFlags(c, payload, events, releaseFlow)

			client, err := opts.client()
			if err != nil {
				return err
			}
			method := http.MethodGet
			var body any
			if len(payload) > 0 {
				method = http.MethodPatch
				body = payload
			}

			var st upstreamStatusItem
			raw, err := client.DoJSON(c.Context(), method, apiclient.RepoPath(args[0])+"/upstream", body, &st)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "repo:\t%s\nupstream_url:\t%s\nsync_mode:\t%s\nallow_trunk_push:\t%t\nallow_trunk_force_push:\t%t\npublic_branches:\t%v\npublic_tags:\t%v\nlast_sync_status:\t%s\n",
				st.Repo, st.UpstreamURL, st.SyncMode, st.AllowTrunkPush, st.AllowTrunkForcePush, st.PublicBranches, st.PublicTags, st.LastSyncStatus)
			_, _ = fmt.Fprintf(tw, "upstream_events:\t%t\nrelease_workflow:\t%s\n", st.UpstreamEvents, st.ReleaseWorkflow)
			for _, src := range st.EventSources {
				at := "never"
				if src.LastPollAt != nil {
					at = src.LastPollAt.Format(time.RFC3339)
				}
				_, _ = fmt.Fprintf(tw, "events[%s]:\t%s at %s %s\n", src.Source, src.Status, at, oneLine(src.Error, 100))
			}
			return tw.Flush()
		},
	}
	upCmd.Flags().StringVar(&upstreamURL, "url", "", "Set upstream Git URL")
	upCmd.Flags().StringSliceVar(&publicBranches, "public-branch", nil, "Replace allowlisted public branch patterns")
	upCmd.Flags().StringSliceVar(&publicTags, "public-tag", nil, "Replace allowlisted public tag patterns")
	upCmd.Flags().StringVar(&syncMode, "sync-mode", "", "Set the "+syncModeHelp)
	upCmd.Flags().BoolVar(&allowTrunkPush, "allow-trunk-push", false, "Allow direct local trunk push/merge or trunk publish")
	upCmd.Flags().BoolVar(&trunkForcePush, "allow-trunk-force-push", false, "Let repo admins force-publish trunk with a lease (also needs --allow-trunk-push)")
	bindEventFlags(upCmd, &events, &releaseFlow)
	return upCmd
}

func newReposSyncCmd(opts *cliOptions) *cobra.Command {
	var dryRun bool

	syncCmd := &cobra.Command{
		Use:   "sync <repo>",
		Short: "Pull allowlisted trunk branches and release tags from upstream into Combine",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var res upstreamSyncResultItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, apiclient.RepoPath(args[0])+"/sync", map[string]any{
				"dry_run": dryRun,
			}, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "REF\tACTION\tOLD\tNEW")
			for _, ch := range append(res.Branches, res.Tags...) {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", ch.Ref, ch.Action, ch.OldOID, ch.NewOID)
			}
			return tw.Flush()
		},
	}
	syncCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview inbound ref updates without modifying Combine refs")
	return syncCmd
}

func newReposPublishCmd(opts *cliOptions) *cobra.Command {
	var asBranch, lease string
	var dryRun bool

	pubCmd := &cobra.Command{
		Use:   "publish <repo> <branch>",
		Short: "Explicitly push a single Combine feature branch to upstream GitHub for a PR",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			payload := map[string]any{
				"branch":  args[1],
				"dry_run": dryRun,
			}
			if asBranch != "" {
				payload["upstream_branch"] = asBranch
			}
			// Sent even when empty, so the server refuses it rather than ignoring it.
			if c.Flags().Changed("force-with-lease") {
				payload["force_with_lease"] = lease
			}
			var res publishBranchResultItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, apiclient.RepoPath(args[0])+"/upstream/publish", payload, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			action := "published"
			if res.DryRun {
				action = "dry-run"
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s %s:%s -> %s (%s)\n", action, res.Branch, res.Commit, res.UpstreamBranch, res.UpstreamURL)
			return err
		},
	}
	pubCmd.Flags().StringVar(&asBranch, "as", "", "Target branch name on upstream remote (defaults to local branch name)")
	pubCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and resolve without pushing to upstream")
	pubCmd.Flags().StringVar(&lease, "force-with-lease", "", "Publish a rewritten branch, only if the upstream branch is still at this full commit `SHA`")
	return pubCmd
}

type unpublishBranchResultItem struct {
	Repo           string `json:"repo"`
	UpstreamBranch string `json:"upstream_branch"`
	UpstreamURL    string `json:"upstream_url"`
	Commit         string `json:"commit"`
	DryRun         bool   `json:"dry_run"`
	Deleted        bool   `json:"deleted"`
	AlreadyGone    bool   `json:"already_gone"`
}

func newReposUnpublishCmd(opts *cliOptions) *cobra.Command {
	var expected string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "unpublish <repo> <upstream-branch> --expected-sha=<sha>",
		Short: "Delete one published feature branch on upstream GitHub (the branch in Combine is kept)",
		Long: "Delete one published feature branch on upstream GitHub, only if it is still at the expected commit.\n" +
			"GitHub closes an open pull request whose head branch is deleted. The branch in Combine is not changed.\n" +
			"The default branch, upstream_public_branches, main, master and tags are always refused.",
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			if !c.Flags().Changed("expected-sha") {
				return fmt.Errorf("--expected-sha is required: the full commit SHA the upstream branch is expected to be at")
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			payload := map[string]any{
				"upstream_branch": args[1],
				"expected_sha":    expected,
				"dry_run":         dryRun,
			}
			var res unpublishBranchResultItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, apiclient.RepoPath(args[0])+"/upstream/unpublish", payload, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			switch {
			case res.AlreadyGone:
				_, err = fmt.Fprintf(out, "already gone: upstream has no branch %s (%s); nothing changed\n", res.UpstreamBranch, res.UpstreamURL)
			case res.DryRun:
				_, err = fmt.Fprintf(out, "dry-run: would delete %s at %s (%s)\n", res.UpstreamBranch, res.Commit, res.UpstreamURL)
			default:
				_, err = fmt.Fprintf(out, "deleted %s at %s (%s)\nrestore with: combine repos publish %s <branch> --as %s (from a Combine branch at %s)\n",
					res.UpstreamBranch, res.Commit, res.UpstreamURL, args[0], res.UpstreamBranch, res.Commit)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&expected, "expected-sha", "", "Delete only if the upstream branch is still at this full commit `SHA` (required)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Check the branch and SHA without deleting anything")
	return cmd
}

func bindEventFlags(c *cobra.Command, events *bool, releaseWorkflow *string) {
	c.Flags().BoolVar(events, "upstream-events", false, "Poll the GitHub upstream for events (see `combine repos events`)")
	c.Flags().StringVar(releaseWorkflow, "release-workflow", "", "Name of the GitHub Actions workflow that builds releases (server default: Release)")
}

func addEventFlags(c *cobra.Command, payload map[string]any, events bool, releaseWorkflow string) {
	if c.Flags().Changed("upstream-events") {
		payload["upstream_events"] = events
	}
	if c.Flags().Changed("release-workflow") {
		payload["release_workflow"] = releaseWorkflow
	}
}

// eventPage holds the fields of the upstream event feed that the table shows.
// It reads both the plain JSON feed and the ProtoJSON form of
// workfort.combine.v1.UpstreamEventPage, which writes 64-bit integers as
// strings and omits empty fields: json.Number accepts a number or a string.
// run_id also differs between the two, so decode it as json.Number if needed.
type eventPage struct {
	Events []struct {
		Seq        json.Number `json:"seq"`
		OccurredAt time.Time   `json:"occurred_at"`
		Type       string      `json:"type"`
		Action     string      `json:"action"`
		Result     string      `json:"result"`
		Branch     string      `json:"branch"`
		Target     string      `json:"target_branch"`
		Number     int64       `json:"number"`
		Tag        string      `json:"tag"`
		Actor      string      `json:"actor"`
		Title      string      `json:"title"`
	} `json:"events"`
	NextAfter json.Number `json:"next_after"`
	HasMore   bool        `json:"has_more"`
}

func newReposEventsCmd(opts *cliOptions) *cobra.Command {
	var after int64
	var limit int

	eventsCmd := &cobra.Command{
		Use:   "events <repo>",
		Short: "List recorded GitHub upstream events, oldest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var page eventPage
			raw, err := client.DoJSON(c.Context(), http.MethodGet,
				fmt.Sprintf("%s/upstream/events?after=%d&limit=%d", apiclient.RepoPath(args[0]), after, limit), nil, &page)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "SEQ\tTIME\tEVENT\tRESULT\tREF\tACTOR\tTITLE")
			for _, e := range page.Events {
				ref := e.Branch
				switch {
				case e.Number != 0:
					ref = fmt.Sprintf("#%d", e.Number)
					if e.Target != "" {
						ref += " -> " + e.Target
					}
				case e.Tag != "":
					ref = e.Tag
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s.%s\t%s\t%s\t%s\t%s\n",
					e.Seq, e.OccurredAt.Format(time.RFC3339), e.Type, e.Action, e.Result, oneLine(ref, 40), e.Actor, oneLine(e.Title, 60))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if page.HasMore {
				_, err = fmt.Fprintf(c.OutOrStdout(), "more events: --after %s\n", page.NextAfter)
			}
			return err
		},
	}
	eventsCmd.Flags().Int64Var(&after, "after", 0, "Only events with a higher sequence number")
	eventsCmd.Flags().IntVar(&limit, "limit", 100, "Maximum number of events (1-500)")
	return eventsCmd
}
