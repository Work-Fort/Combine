package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func newReposForgeCmd(opts *cliOptions) *cobra.Command {
	forgeCmd := &cobra.Command{
		Use:   "forge",
		Short: "Inspect a repository's settings on its upstream forge (GitHub) and manage the desired settings",
		Long: `Read a repository's settings and branch rules on its upstream forge, store the
settings it should have, and show the difference. Nothing is written to the forge:
applying desired settings comes in a later phase.`,
	}
	forgeCmd.AddCommand(
		newForgeGetCmd(opts),
		newForgeDesiredCmd(opts),
		newForgeDiffCmd(opts),
		newForgeHistoryCmd(opts),
	)
	return forgeCmd
}

func newForgeGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo>",
		Short: "Show the live settings and branch rules on the upstream forge (repo:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var state domain.ForgeState
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0])+"/forge", nil, &state)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printForgeState(c.OutOrStdout(), &state)
		},
	}
}

func newForgeDesiredCmd(opts *cliOptions) *cobra.Command {
	var setFile, note string
	var allowLockout bool
	cmd := &cobra.Command{
		Use:   "desired <repo>",
		Short: "Show the desired forge settings, or set them with --set-file (repo:forge_admin)",
		Long: `Show the desired forge settings in force. With --set-file, store the settings in a
YAML or JSON file (- reads stdin) as a new revision; this needs repo:forge_admin.

The file has two optional keys; fields left out are not managed:

  settings:
    default_branch: main
    description: My project
    homepage: https://example.com
    topics: [go, git]
    merge_methods: [merge, rebase]
    delete_branch_on_merge: true
  branch_rules:            # the complete list; [] means none, omit to leave unmanaged
    - name: protect-trunk
      targets: ["~DEFAULT_BRANCH"]   # or patterns like release/*, !release/old, ~ALL
      require_pull_request: true
      required_approvals: 1
      required_status_checks: [ci/test]
      block_force_push: true
      block_deletion: true
      linear_history: true
      bypass_actors:
        - {type: app, id: "123456"}  # app, user, team, role, org_admin, deploy_key

Rules that would stop Combine publishing (pull requests, approvals or status checks
required on a branch Combine pushes to) are refused unless bypass_actors lists
Combine's identity from the forge_publish_identity setting.

Super admins only (people listed in the super_admin policy group, signed in
as themselves): changing the bypass_actors of a rule on a trunk branch (the
default branch and the upstream public branches), and --allow-lockout, which
stores rules the guard refuses. Both are recorded in the super admin audit
trail (combine policy audit).`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			path := apiclient.RepoPath(args[0]) + "/forge/desired"
			var desired forgeDesiredItem
			var raw []byte
			if setFile != "" {
				settings, err := readForgeSettingsFile(setFile, c.InOrStdin())
				if err != nil {
					return err
				}
				payload := map[string]any{"settings": settings}
				if note != "" {
					payload["note"] = note
				}
				if allowLockout {
					payload["allow_lockout"] = true
				}
				raw, err = client.DoJSON(c.Context(), http.MethodPut, path, payload, &desired)
				if err != nil {
					return err
				}
			} else {
				if c.Flags().Changed("note") || allowLockout {
					return fmt.Errorf("--note and --allow-lockout need --set-file")
				}
				raw, err = client.DoJSON(c.Context(), http.MethodGet, path, nil, &desired)
				if err != nil {
					return err
				}
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			if setFile != "" {
				_, _ = fmt.Fprintf(out, "stored revision %d of the desired forge settings of %s\n", desired.Revision, desired.Repo)
				return nil
			}
			_, _ = fmt.Fprintf(out, "revision %d by %s at %s", desired.Revision, desired.CreatedBy, desired.CreatedAt.Format(time.RFC3339))
			if desired.Note != "" {
				_, _ = fmt.Fprintf(out, " (%s)", desired.Note)
			}
			_, _ = fmt.Fprintln(out)
			data, err := yaml.Marshal(jsonToAny(desired.Settings))
			if err != nil {
				return err
			}
			_, err = out.Write(data)
			return err
		},
	}
	cmd.Flags().StringVar(&setFile, "set-file", "", "Store the desired settings from this YAML or JSON `file` (- for stdin)")
	cmd.Flags().StringVar(&note, "note", "", "Note recorded with the new revision")
	cmd.Flags().BoolVar(&allowLockout, "allow-lockout", false, "Store branch rules even if they would lock Combine out (super admins only, audited)")
	return cmd
}

type forgeDesiredItem struct {
	Repo      string          `json:"repo"`
	Revision  int64           `json:"revision"`
	Settings  json.RawMessage `json:"settings"`
	CreatedBy string          `json:"created_by"`
	Note      string          `json:"note"`
	CreatedAt time.Time       `json:"created_at"`
}

func newForgeDiffCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "diff <repo>",
		Short: "Show field by field how the forge differs from the desired settings (repo:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var diff struct {
				Repo            string `json:"repo"`
				DesiredRevision int64  `json:"desired_revision"`
				Upstream        string `json:"upstream"`
				domain.ForgeDiff
				LastReport *struct {
					CheckedAt time.Time `json:"checked_at"`
					Drifted   int       `json:"drifted"`
					Error     string    `json:"error"`
				} `json:"last_report"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0])+"/forge/diff", nil, &diff)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			tw := newTabWriter(out)
			_, _ = fmt.Fprintln(tw, "FIELD\tSTATUS\tDESIRED\tLIVE")
			for _, e := range diff.Entries {
				live := compactJSON(e.Live)
				if e.Status == domain.ForgeDiffUnknown {
					live = "(unknown: not visible to Combine's token)"
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Path, e.Status, oneLine(compactJSON(e.Desired), 60), oneLine(live, 60))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "%s vs %s (desired revision %d): %d drifted, %d unknown\n",
				diff.Repo, diff.Upstream, diff.DesiredRevision, diff.Drifted, diff.Unknown)
			if r := diff.LastReport; r != nil {
				if r.Error != "" {
					_, _ = fmt.Fprintf(out, "last drift report %s failed: %s\n", r.CheckedAt.Format(time.RFC3339), r.Error)
				} else {
					_, _ = fmt.Fprintf(out, "last drift report %s: %d drifted\n", r.CheckedAt.Format(time.RFC3339), r.Drifted)
				}
			}
			return nil
		},
	}
}

func newForgeHistoryCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "history <repo>",
		Short: "List the revisions of the desired forge settings, newest first (repo:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var res struct {
				Revisions []forgeDesiredItem `json:"revisions"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0])+"/forge/history", nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "REVISION\tCREATED\tBY\tNOTE")
			for _, r := range res.Revisions {
				_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", r.Revision, r.CreatedAt.Format(time.RFC3339), r.CreatedBy, oneLine(r.Note, 60))
			}
			return tw.Flush()
		},
	}
}

// readForgeSettingsFile reads YAML or JSON desired settings. Unknown keys are
// refused by the server.
func readForgeSettingsFile(path string, stdin io.Reader) (any, error) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read settings file: %w", err)
	}
	var doc any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse settings file %s: %w", path, err)
	}
	if _, ok := doc.(map[string]any); !ok {
		return nil, fmt.Errorf("settings file %s must hold a mapping with settings and/or branch_rules", path)
	}
	return doc, nil
}

func printForgeState(w io.Writer, s *domain.ForgeState) error {
	tw := newTabWriter(w)
	unknown := func(fields []string, name string, v any) string {
		for _, f := range fields {
			if f == name {
				return "(unknown)"
			}
		}
		return compactJSON(v)
	}
	st := s.Settings
	_, _ = fmt.Fprintf(tw, "forge:\t%s %s\n", s.Forge, s.Repo)
	for _, f := range []struct {
		name string
		v    any
	}{
		{domain.ForgeFieldDefaultBranch, st.DefaultBranch},
		{domain.ForgeFieldDescription, st.Description},
		{domain.ForgeFieldHomepage, st.Homepage},
		{domain.ForgeFieldTopics, st.Topics},
		{domain.ForgeFieldMergeMethods, st.MergeMethods},
		{domain.ForgeFieldDeleteBranchOnMerge, st.DeleteBranchOnMerge},
	} {
		_, _ = fmt.Fprintf(tw, "%s:\t%s\n", f.name, unknown(st.Unknown, f.name, f.v))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(s.Unknown) > 0 {
		_, err := fmt.Fprintln(w, "branch rules: (unknown: Combine's token may not list them)")
		return err
	}
	_, _ = fmt.Fprintf(w, "branch rules: %d\n", len(s.BranchRules))
	for _, r := range s.BranchRules {
		_, _ = fmt.Fprintf(w, "- %s: targets %s\n", r.Name, strings.Join(r.Targets, ", "))
		rtw := newTabWriter(w)
		for _, f := range []struct {
			name string
			v    any
		}{
			{domain.ForgeRuleRequirePullRequest, r.RequirePullRequest},
			{domain.ForgeRuleRequiredApprovals, r.RequiredApprovals},
			{domain.ForgeRuleRequiredStatusChecks, r.RequiredStatusChecks},
			{domain.ForgeRuleBlockForcePush, r.BlockForcePush},
			{domain.ForgeRuleBlockDeletion, r.BlockDeletion},
			{domain.ForgeRuleLinearHistory, r.LinearHistory},
			{domain.ForgeRuleBypassActors, r.BypassActors},
		} {
			_, _ = fmt.Fprintf(rtw, "    %s:\t%s\n", f.name, unknown(r.Unknown, f.name, f.v))
		}
		if len(r.Unmodeled) > 0 {
			_, _ = fmt.Fprintf(rtw, "    unmodeled:\t%s\n", strings.Join(r.Unmodeled, ", "))
		}
		if err := rtw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func compactJSON(v any) string {
	if v == nil {
		return "-"
	}
	data, err := json.Marshal(v)
	if err != nil || string(data) == "null" {
		return "-"
	}
	return string(data)
}

// jsonToAny turns raw JSON into plain values, so YAML keeps the JSON keys.
func jsonToAny(raw json.RawMessage) any {
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}
