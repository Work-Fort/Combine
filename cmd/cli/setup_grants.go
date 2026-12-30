package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

const apiSetupGrants = "/api/v1/policy/setup-grants"

// NewSetupGrantsCmd returns the `combine setup-grants` command group.
func NewSetupGrantsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "setup-grants",
		Short: "Manage setup grants for newly created teams (policy:admin)",
		Long: "Choose which operations a service is granted for each team that is created from now on, and list or revoke the grants issued that way. " +
			"Requires policy:admin. Grants in the policy itself are separate and are not shown or changed here.",
	}
	opts.bindPersistentFlags(cmd)

	rules := &cobra.Command{Use: "rules", Short: "Manage which operations are granted for new teams"}
	rules.AddCommand(newSetupRulesListCmd(opts), newSetupRulesEnableCmd(opts), newSetupRulesDisableCmd(opts))
	grants := &cobra.Command{Use: "grants", Short: "List and revoke issued setup grants"}
	grants.AddCommand(newSetupGrantsListCmd(opts), newSetupGrantsRevokeCmd(opts), newSetupGrantsBulkRevokeCmd(opts))
	cmd.AddCommand(rules, grants)
	return cmd
}

// callSetupGrants makes a call and shows its answer, as JSON or with show.
func callSetupGrants(c *cobra.Command, opts *cliOptions, method, path string, req, resp proto.Message, show func(io.Writer) error) error {
	client, err := opts.client()
	if err != nil {
		return err
	}
	var body any
	if req != nil {
		body = req
	}
	raw, err := client.DoJSON(c.Context(), method, apiSetupGrants+path, body, resp)
	if err != nil {
		return setupGrantsError(err)
	}
	if opts.jsonOut {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	return show(c.OutOrStdout())
}

// setupGrantsError takes the message out of a refusal in the shared contract's form.
func setupGrantsError(err error) error {
	var apiErr *apiclient.APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "" {
		return err
	}
	var refusal commonv1.ProvisioningError
	if wire.Unmarshal([]byte(apiErr.RawBody), &refusal) != nil || refusal.GetCode() == 0 {
		return err
	}
	apiErr.Message = strings.TrimPrefix(refusal.GetCode().String(), "PROVISIONING_ERROR_CODE_")
	if refusal.GetMessage() != "" {
		apiErr.Message += ": " + refusal.GetMessage()
	}
	return apiErr
}

// withIdempotencyKey runs call with key, or with a new one if key is empty. When the
// outcome of the call is unknown it shows the new key, to repeat the same request with.
func withIdempotencyKey(c *cobra.Command, key string, call func(key string) error) error {
	if key != "" {
		return call(key)
	}
	key = uuid.NewString()
	err := call(key)
	var apiErr *apiclient.APIError
	if err != nil && (!errors.As(err, &apiErr) || apiErr.StatusCode >= http.StatusInternalServerError) {
		_, _ = fmt.Fprintf(c.ErrOrStderr(), "to retry this request: --idempotency-key %s\n", key)
	}
	return err
}

func requireFlags(cmd *cobra.Command, names ...string) {
	for _, name := range names {
		_ = cmd.MarkFlagRequired(name)
	}
}

func newSetupRulesListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the rules, their revision and the available operations",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var resp commonv1.ListSetupGrantRulesResponse
			return callSetupGrants(c, opts, http.MethodGet, "/rules", nil, &resp, func(w io.Writer) error {
				if err := showSetupRules(w, resp.GetRules(), resp.GetRevision()); err != nil {
					return err
				}
				_, err := fmt.Fprintf(w, "available operations: %s\n", strings.Join(resp.GetOperations(), ", "))
				return err
			})
		},
	}
}

func newSetupRulesEnableCmd(opts *cliOptions) *cobra.Command {
	var (
		service, key, note string
		ops                []string
		base               int64
	)
	cmd := &cobra.Command{
		Use:   "enable",
		Short: "Grant operations to a service for teams created from now on",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return withIdempotencyKey(c, key, func(key string) error {
				req := &commonv1.EnableSetupGrantsRequest{IdempotencyKey: key, ServicePrincipal: service, Operations: ops, BaseRevision: &base, Note: note}
				var resp commonv1.EnableSetupGrantsResponse
				return callSetupGrants(c, opts, http.MethodPost, "/rules/enable", req, &resp, func(w io.Writer) error {
					return showSetupRules(w, resp.GetRules(), resp.GetRevision())
				})
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Service principal, exact (required)")
	cmd.Flags().StringSliceVar(&ops, "op", nil, "Operation to enable (repeatable, required)")
	cmd.Flags().Int64Var(&base, "base-revision", 0, "Revision, as shown by rules list, that this change is based on (required)")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "Key that makes a retry safe (default: a new UUID)")
	cmd.Flags().StringVar(&note, "note", "", "Reason, for the audit log")
	requireFlags(cmd, "service", "op", "base-revision")
	return cmd
}

func newSetupRulesDisableCmd(opts *cliOptions) *cobra.Command {
	var (
		service, key, note string
		ops                []string
	)
	cmd := &cobra.Command{
		Use:   "disable",
		Short: "Stop granting operations for new teams; issued grants keep working",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return withIdempotencyKey(c, key, func(key string) error {
				req := &commonv1.DisableSetupGrantsRequest{IdempotencyKey: key, ServicePrincipal: service, Operations: ops, Note: note}
				var resp commonv1.DisableSetupGrantsResponse
				return callSetupGrants(c, opts, http.MethodPost, "/rules/disable", req, &resp, func(w io.Writer) error {
					return showSetupRules(w, resp.GetRules(), resp.GetRevision())
				})
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Service principal, exact (required)")
	cmd.Flags().StringSliceVar(&ops, "op", nil, "Operation to disable (repeatable, required)")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "Key that makes a retry safe (default: a new UUID)")
	cmd.Flags().StringVar(&note, "note", "", "Reason, for the audit log")
	requireFlags(cmd, "service", "op")
	return cmd
}

func newSetupGrantsListCmd(opts *cliOptions) *cobra.Command {
	var (
		service, op, team, pageToken string
		includeRevoked               bool
		limit                        uint32
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List issued setup grants",
		Long:  "List issued setup grants. If there are more, the command prints the --page-token of the next page to stderr (--json: next_page_token).",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			q := url.Values{}
			setQuery(q, "service_principal", service)
			setQuery(q, "operation", op)
			setQuery(q, "team_id", team)
			setQuery(q, "page_token", pageToken)
			if includeRevoked {
				q.Set("include_revoked", "true")
			}
			if c.Flags().Changed("limit") {
				q.Set("limit", strconv.FormatUint(uint64(limit), 10))
			}
			var resp commonv1.ListSetupGrantsResponse
			return callSetupGrants(c, opts, http.MethodGet, withQuery("/grants", q), nil, &resp, func(w io.Writer) error {
				tw := newTabWriter(w)
				_, _ = fmt.Fprintln(tw, "SERVICE\tOPERATION\tTEAM\tSTATE\tISSUED\tREVOKED")
				for _, g := range resp.GetGrants() {
					_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", g.GetServicePrincipal(), g.GetOperation(), g.GetTeamId(),
						enumLabel(g.GetState().String(), "SETUP_GRANT_STATE_"), formatTime(g.GetIssuedAt()), formatTime(g.GetRevokedAt()))
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				if next := resp.GetNextPageToken(); next != "" {
					_, _ = fmt.Fprintf(c.ErrOrStderr(), "more grants: --page-token %s\n", next)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Only grants of this service principal")
	cmd.Flags().StringVar(&op, "op", "", "Only grants for this operation")
	cmd.Flags().StringVar(&team, "team", "", "Only grants for this team ID")
	cmd.Flags().BoolVar(&includeRevoked, "include-revoked", false, "Also list revoked grants")
	cmd.Flags().Uint32Var(&limit, "limit", 0, "Grants per page, at most 500 (server default 100)")
	cmd.Flags().StringVar(&pageToken, "page-token", "", "Continue from the previous page")
	return cmd
}

func newSetupGrantsRevokeCmd(opts *cliOptions) *cobra.Command {
	var service, op, team, note string
	cmd := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke one setup grant for good",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &commonv1.RevokeSetupGrantRequest{ServicePrincipal: service, Operation: op, TeamId: team, Note: note}
			var resp commonv1.RevokeSetupGrantResponse
			return callSetupGrants(c, opts, http.MethodPost, "/grants/revoke", req, &resp, func(w io.Writer) error {
				g := resp.GetGrant()
				_, err := fmt.Fprintf(w, "revoked %s of %s for team %s\n", g.GetOperation(), g.GetServicePrincipal(), g.GetTeamId())
				return err
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Service principal, exact (required)")
	cmd.Flags().StringVar(&op, "op", "", "Operation (required)")
	cmd.Flags().StringVar(&team, "team", "", "Team ID (required)")
	cmd.Flags().StringVar(&note, "note", "", "Reason, for the audit log")
	requireFlags(cmd, "service", "op", "team")
	return cmd
}

func newSetupGrantsBulkRevokeCmd(opts *cliOptions) *cobra.Command {
	var (
		service, note string
		ops, teams    []string
		allTeams      bool
	)
	cmd := &cobra.Command{
		Use:   "bulk-revoke",
		Short: "Revoke a service's setup grants in several teams for good",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &commonv1.BulkRevokeSetupGrantsRequest{ServicePrincipal: service, Operations: ops, TeamIds: teams, AllTeams: allTeams, Note: note}
			var resp commonv1.BulkRevokeSetupGrantsResponse
			return callSetupGrants(c, opts, http.MethodPost, "/grants/bulk-revoke", req, &resp, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "revoked %d grant(s)\n", resp.GetRevokedCount())
				return err
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Service principal, exact (required)")
	cmd.Flags().StringSliceVar(&ops, "op", nil, "Operation (repeatable, required)")
	cmd.Flags().StringSliceVar(&teams, "team", nil, "Team ID (repeatable)")
	cmd.Flags().BoolVar(&allTeams, "all-teams", false, "Revoke in every team")
	cmd.Flags().StringVar(&note, "note", "", "Reason, for the audit log")
	requireFlags(cmd, "service", "op")
	cmd.MarkFlagsOneRequired("team", "all-teams")
	cmd.MarkFlagsMutuallyExclusive("team", "all-teams")
	return cmd
}

func showSetupRules(w io.Writer, rules []*commonv1.SetupGrantRule, revision int64) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "SERVICE\tOPERATION\tSTATE\tACTIVE GRANTS\tREVISION\tUPDATED")
	for _, r := range rules {
		state := enumLabel(r.GetState().String(), "SETUP_GRANT_RULE_STATE_")
		if r.GetSuspensionReason() != 0 {
			state += " (" + enumLabel(r.GetSuspensionReason().String(), "SETUP_GRANT_SUSPENSION_REASON_") + ")"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", r.GetServicePrincipal(), r.GetOperation(), state, r.GetActiveGrantCount(), r.GetRevision(), formatTime(r.GetUpdatedAt()))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "revision: %d\n", revision)
	return err
}

func enumLabel(name, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(name, prefix))
}

func formatTime(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return "-"
	}
	return ts.AsTime().Format(time.RFC3339)
}
