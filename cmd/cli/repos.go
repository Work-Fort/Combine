package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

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
		newReposPathsCmd(opts),
		newReposCommitsCmd(opts),
		newReposCommitCmd(opts),
		newReposCompareCmd(opts),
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
			var items messageList[*combinev1.Repo]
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
			var item combinev1.Repo
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0]), nil, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "name:\t%s\nprivate:\t%t\nhidden:\t%t\nproject:\t%s\ndescription:\t%s\nallow_squash_merge:\t%t\nallow_merge_commit:\t%t\nallow_rebase_merge:\t%t\n",
				item.Name, item.Private, item.Hidden, item.ProjectName, item.Description, item.AllowSquashMerge, item.AllowMergeCommit, item.AllowRebaseMerge)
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
				var item combinev1.Repo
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

			var resp combinev1.ImportRepoResponse
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos", payload, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (private=%t) tracking new GitHub repository %s (%s)\n",
				resp.GetRepo().GetName(), resp.GetRepo().GetPrivate(), upstream, resp.GetSync().GetUpstreamUrl())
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
			var item combinev1.Repo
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

			var resp combinev1.ImportRepoResponse
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos/import", payload, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "imported %s from %s (%d branch(es), %d tag(s))\n",
				resp.GetRepo().GetName(), upstreamURL, len(resp.GetSync().GetBranches()), len(resp.GetSync().GetTags()))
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

			var st combinev1.RepoUpstream
			raw, err := client.DoJSON(c.Context(), method, apiclient.RepoPath(args[0])+"/upstream", body, &st)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "repo:\t%s\nupstream_url:\t%s\nsync_mode:\t%s\nallow_trunk_push:\t%t\nallow_trunk_force_push:\t%t\npublic_branches:\t%v\npublic_tags:\t%v\nlast_sync_status:\t%s\n",
				st.Repo, st.UpstreamUrl, st.SyncMode, st.AllowTrunkPush, st.AllowTrunkForcePush, st.PublicBranches, st.PublicTags, st.LastSyncStatus)
			_, _ = fmt.Fprintf(tw, "upstream_events:\t%t\nrelease_workflow:\t%s\n", st.UpstreamEvents, st.ReleaseWorkflow)
			for _, src := range st.EventSources {
				at := "never"
				if src.LastPollAt != nil {
					at = src.LastPollAt.AsTime().Format(time.RFC3339)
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
			var res combinev1.SyncUpstreamResponse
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
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", ch.Ref, ch.Action, ch.OldOid, ch.NewOid)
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
			var res combinev1.PublishBranchResponse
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
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s %s:%s -> %s (%s)\n", action, res.Branch, res.Commit, res.UpstreamBranch, res.UpstreamUrl)
			return err
		},
	}
	pubCmd.Flags().StringVar(&asBranch, "as", "", "Target branch name on upstream remote (defaults to local branch name)")
	pubCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and resolve without pushing to upstream")
	pubCmd.Flags().StringVar(&lease, "force-with-lease", "", "Publish a rewritten branch, only if the upstream branch is still at this full commit `SHA`")
	return pubCmd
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
			var res combinev1.UnpublishBranchResponse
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
				_, err = fmt.Fprintf(out, "already gone: upstream has no branch %s (%s); nothing changed\n", res.UpstreamBranch, res.UpstreamUrl)
			case res.DryRun:
				_, err = fmt.Fprintf(out, "dry-run: would delete %s at %s (%s)\n", res.UpstreamBranch, res.Commit, res.UpstreamUrl)
			default:
				_, err = fmt.Fprintf(out, "deleted %s at %s (%s)\nrestore with: combine repos publish %s <branch> --as %s (from a Combine branch at %s)\n",
					res.UpstreamBranch, res.Commit, res.UpstreamUrl, args[0], res.UpstreamBranch, res.Commit)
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

func newReposPathsCmd(opts *cliOptions) *cobra.Command {
	var (
		ref, query string
		limit      int
	)
	cmd := &cobra.Command{
		Use:   "paths <repo>",
		Short: "Find files by path in the whole repository",
		Long:  "List the files of a branch, tag or commit, in all folders. With --query, only list the files whose path contains that text, in upper or lower case.",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			setQuery(q, "ref", ref)
			setQuery(q, "q", query)
			if err := setPageQuery(c, q, 0, limit); err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var resp combinev1.ListRepoPathsResponse
			raw, err := client.DoJSON(c.Context(), http.MethodGet, withQuery(apiclient.RepoPath(args[0])+"/paths", q), nil, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			for _, path := range resp.GetPaths() {
				if _, err := fmt.Fprintln(c.OutOrStdout(), path); err != nil {
					return err
				}
			}
			if resp.GetTruncated() {
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "only the first %d files are listed: use --query or a higher --limit\n", len(resp.GetPaths()))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "Branch, tag or commit SHA (default: the default branch)")
	cmd.Flags().StringVar(&query, "query", "", "Only files whose path contains this text, in upper or lower case")
	cmd.Flags().IntVar(&limit, "limit", 500, "Number of files, at most 5000")
	return cmd
}

func newReposCommitsCmd(opts *cliOptions) *cobra.Command {
	var (
		ref, path   string
		page, limit int
	)
	cmd := &cobra.Command{
		Use:   "commits <repo>",
		Short: "List commits of a branch, tag or commit",
		Long:  "List commits of a branch, tag or commit. With --path, only list the commits that changed that file or folder.",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			setQuery(q, "ref", ref)
			setQuery(q, "path", path)
			if err := setPageQuery(c, q, page, limit); err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var resp combinev1.ListRepoCommitsResponse
			raw, err := client.DoJSON(c.Context(), http.MethodGet, withQuery(apiclient.RepoPath(args[0])+"/commits", q), nil, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			if err := showCommits(c.OutOrStdout(), resp.GetCommits()); err != nil {
				return err
			}
			if resp.GetHasMore() {
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "more commits: --page %d\n", resp.GetPage()+1)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "Branch, tag or commit SHA (default: the default branch)")
	cmd.Flags().StringVar(&path, "path", "", "Only commits that changed this file or folder")
	cmd.Flags().IntVar(&page, "page", 1, "Page, from 1")
	cmd.Flags().IntVar(&limit, "limit", 30, "Commits per page, at most 100")
	return cmd
}

func newReposCommitCmd(opts *cliOptions) *cobra.Command {
	var diff diffFlags
	cmd := &cobra.Command{
		Use:   "commit <repo> <sha>",
		Short: "Show a commit and the files it changed",
		Long:  "Show a commit and the files it changed. With --path, also print the changed lines of that file.",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			if err := diff.setQuery(q); err != nil {
				return err
			}
			if strings.TrimSpace(args[1]) == "" {
				return fmt.Errorf("the commit SHA is empty")
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var resp combinev1.GetRepoCommitResponse
			reqPath := withQuery(apiclient.RepoPath(args[0])+"/commits/"+url.PathEscape(args[1]), q)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			commit := resp.GetCommit()
			if _, err := fmt.Fprintf(c.OutOrStdout(), "commit %s\nauthor: %s <%s>\ndate:   %s\n\n%s\n\n",
				commit.GetSha(), commit.GetAuthor(), commit.GetAuthorEmail(), formatTime(commit.GetDate()), strings.TrimSpace(commit.GetMessage())); err != nil {
				return err
			}
			return showDiff(c.OutOrStdout(), resp.GetDiff(), diff.path)
		},
	}
	diff.bind(cmd)
	return cmd
}

func newReposCompareCmd(opts *cliOptions) *cobra.Command {
	var (
		base, head, mode string
		diff             diffFlags
	)
	cmd := &cobra.Command{
		Use:   "compare <repo>",
		Short: "Compare two branches, tags or commits",
		Long:  "List the commits and changed files between two branches, tags or commits. With --path, also print the changed lines of that file.",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if mode != "three_dot" && mode != "two_dot" {
				return fmt.Errorf("invalid --mode %q (expected three_dot or two_dot)", mode)
			}
			q := url.Values{"head": {head}, "mode": {mode}}
			setQuery(q, "base", base)
			if err := diff.setQuery(q); err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var resp combinev1.CompareRefsResponse
			raw, err := client.DoJSON(c.Context(), http.MethodGet, withQuery(apiclient.RepoPath(args[0])+"/compare", q), nil, &resp)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			if _, err := fmt.Fprintf(out, "%s (%s) -> %s (%s), %s: %d commit(s)\n\n", resp.GetBaseRef(), shortSHA(resp.GetBaseSha()),
				resp.GetHeadRef(), shortSHA(resp.GetHeadSha()), resp.GetMode(), resp.GetTotalCommits()); err != nil {
				return err
			}
			if err := showCommits(out, resp.GetCommits()); err != nil {
				return err
			}
			if shown := len(resp.GetCommits()); shown < int(resp.GetTotalCommits()) {
				_, _ = fmt.Fprintf(out, "only the newest %d commits are listed\n", shown)
			}
			_, _ = fmt.Fprintln(out)
			return showDiff(out, resp.GetDiff(), diff.path)
		},
	}
	cmd.Flags().StringVar(&head, "head", "", "Branch, tag or commit with the changes (required)")
	cmd.Flags().StringVar(&base, "base", "", "Branch, tag or commit to compare with (default: the default branch)")
	cmd.Flags().StringVar(&mode, "mode", "three_dot", "three_dot (changes since the merge base) or two_dot (direct difference)")
	diff.bind(cmd)
	requireFlags(cmd, "head")
	return cmd
}

// diffFlags are the flags that choose how much of a diff to get.
type diffFlags struct {
	path string
	full bool
}

func (f *diffFlags) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.path, "path", "", "Only this file, with its changed lines")
	cmd.Flags().BoolVar(&f.full, "full", false, "Don't cut a large file's diff short (needs --path)")
}

func (f *diffFlags) setQuery(q url.Values) error {
	if f.full && f.path == "" {
		return fmt.Errorf("--full needs --path")
	}
	setQuery(q, "path", f.path)
	if f.full {
		q.Set("full", "true")
	}
	return nil
}

func showCommits(w io.Writer, commits []*combinev1.RepoCommit) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "SHA\tDATE\tAUTHOR\tMESSAGE")
	for _, it := range commits {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", shortSHA(it.GetSha()), formatTime(it.GetDate()), it.GetAuthor(), oneLine(it.GetMessage(), 70))
	}
	return tw.Flush()
}

// showDiff lists the changed files, and the changed lines when path names one file.
func showDiff(w io.Writer, diff *combinev1.RepoDiff, path string) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "STATUS\tADD\tDEL\tFILE")
	for _, f := range diff.GetFiles() {
		name := f.GetPath()
		if f.GetOldPath() != "" && f.GetOldPath() != name {
			name = f.GetOldPath() + " -> " + name
		}
		_, _ = fmt.Fprintf(tw, "%s\t+%d\t-%d\t%s\n", f.GetStatus(), f.GetAdditions(), f.GetDeletions(), name)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if shown := len(diff.GetFiles()); path == "" && shown < int(diff.GetTotalFiles()) {
		_, _ = fmt.Fprintf(w, "only %d of %d changed files are listed\n", shown, diff.GetTotalFiles())
	}
	if path == "" {
		return nil
	}
	marks := map[string]string{"add": "+", "del": "-"}
	for _, f := range diff.GetFiles() {
		switch {
		case f.GetIsBinary():
			_, _ = fmt.Fprintf(w, "\n%s is a binary file\n", f.GetPath())
		case f.GetIsTruncated():
			_, _ = fmt.Fprintf(w, "\n%s: the diff is too large to show; try --full\n", f.GetPath())
		}
		for _, h := range f.GetHunks() {
			_, _ = fmt.Fprintf(w, "\n%s\n", h.GetHeader())
			for _, l := range h.GetLines() {
				mark, ok := marks[l.GetType()]
				if !ok {
					mark = " "
				}
				if _, err := fmt.Fprintf(w, "%s%s\n", mark, l.GetContent()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
