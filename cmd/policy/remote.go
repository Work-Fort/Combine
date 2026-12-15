package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
	internalpolicy "github.com/Work-Fort/Combine/internal/infra/policy"
)

const apiPolicy = "/api/v1/policy"

type remoteOptions struct {
	client   apiclient.Config
	note     string
	expected int64
}

// call sends one policy API request and pretty-prints the JSON response.
func (o *remoteOptions) call(c *cobra.Command, method, path string, body any, query url.Values) ([]byte, error) {
	client, err := apiclient.New(o.client)
	if err != nil {
		return nil, err
	}
	if o.note != "" || o.expected > 0 {
		if query == nil {
			query = url.Values{}
		}
		if o.note != "" {
			query.Set("note", o.note)
		}
		if o.expected > 0 {
			query.Set("expected_revision", strconv.FormatInt(o.expected, 10))
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return client.DoJSON(c.Context(), method, apiPolicy+path, body, nil)
}

func (o *remoteOptions) print(c *cobra.Command, method, path string, body any) error {
	raw, err := o.call(c, method, path, body, nil)
	if err != nil {
		return err
	}
	return printJSON(c.OutOrStdout(), raw)
}

func printJSON(w io.Writer, raw []byte) error {
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(raw), "", "  "); err != nil {
		return fmt.Errorf("format response: %w", err)
	}
	out.WriteByte('\n')
	_, err := w.Write(out.Bytes())
	return err
}

func readInput(c *cobra.Command, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(c.InOrStdin())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

// remoteCommands returns the subcommands that manage the daemon's policy.
func remoteCommands() []*cobra.Command {
	o := &remoteOptions{}

	// leaf builds a command with the shared client flags.
	leaf := func(use, short string, args int, write bool, run func(*cobra.Command, []string) error) *cobra.Command {
		cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(args), RunE: run}
		apiclient.AddClientFlags(cmd.Flags(), &o.client)
		if write {
			cmd.Flags().StringVar(&o.note, "note", "", "Note recorded on the new revision")
			cmd.Flags().Int64Var(&o.expected, "expected-revision", 0, "Fail unless this is the active revision")
		}
		return cmd
	}
	group := func(use, short string, subs ...*cobra.Command) *cobra.Command {
		cmd := &cobra.Command{Use: use, Short: short}
		cmd.AddCommand(subs...)
		return cmd
	}
	get := func(path string) func(*cobra.Command, []string) error {
		return func(c *cobra.Command, _ []string) error { return o.print(c, http.MethodGet, path, nil) }
	}
	groupPath := func(name string) string { return "/groups/" + url.PathEscape(name) }
	memberPath := func(name, principal string) string {
		return groupPath(name) + "/members/" + url.PathEscape(principal)
	}
	sendRule := func(c *cobra.Command, method, path, file string) error {
		data, err := readInput(c, file)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			return fmt.Errorf("rule file %s is not valid JSON", file)
		}
		return o.print(c, method, path, json.RawMessage(data))
	}

	return []*cobra.Command{
		leaf("get", "Show the active policy", 0, false, get("")),
		leaf("import <policy-file|->", "Replace the whole policy from a HuJSON file (policy:admin)", 1, true,
			func(c *cobra.Command, args []string) error {
				data, err := readInput(c, args[0])
				if err != nil {
					return err
				}
				// Parsed here so comments are accepted and errors are local.
				pol, err := internalpolicy.Parse(data)
				if err != nil {
					return err
				}
				doc, err := pol.Canonical()
				if err != nil {
					return err
				}
				return o.print(c, http.MethodPut, "", json.RawMessage(doc))
			}),
		leaf("export", "Print the active policy document", 0, false,
			func(c *cobra.Command, _ []string) error {
				raw, err := o.call(c, http.MethodGet, "", nil, nil)
				if err != nil {
					return err
				}
				var resp struct {
					Policy json.RawMessage `json:"policy"`
				}
				if err := json.Unmarshal(raw, &resp); err != nil {
					return fmt.Errorf("decode response: %w", err)
				}
				return printJSON(c.OutOrStdout(), resp.Policy)
			}),
		leaf("revisions", "List policy revisions", 0, false, get("/revisions")),
		leaf("rollback <revision>", "Restore an earlier revision as a new one (policy:admin)", 1, true,
			func(c *cobra.Command, args []string) error {
				rev, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil || rev <= 0 {
					return fmt.Errorf("invalid revision %q", args[0])
				}
				return o.print(c, http.MethodPost, "/rollback", map[string]int64{"revision": rev})
			}),
		leaf("audit", "List super admin changes and refused policy changes", 0, false, get("/audit")),
		leaf("teams", "Show the Hive team sync status and the known teams", 0, false, get("/teams")),
		checkLiveCommand(o),
		group("groups", "Manage policy groups",
			leaf("list", "List groups", 0, false, get("/groups")),
			leaf("create <group>", "Create an empty group", 1, true,
				func(c *cobra.Command, args []string) error {
					return o.print(c, http.MethodPost, "/groups", map[string]any{"name": args[0]})
				}),
			leaf("delete <group>", "Delete a group", 1, true,
				func(c *cobra.Command, args []string) error {
					return o.print(c, http.MethodDelete, groupPath(args[0]), nil)
				}),
			leaf("add-member <group> <principal>", "Add a member", 2, true,
				func(c *cobra.Command, args []string) error {
					return o.print(c, http.MethodPut, memberPath(args[0], args[1]), nil)
				}),
			leaf("remove-member <group> <principal>", "Remove a member", 2, true,
				func(c *cobra.Command, args []string) error {
					return o.print(c, http.MethodDelete, memberPath(args[0], args[1]), nil)
				}),
		),
		group("rules", "Manage policy rules",
			leaf("list", "List rules with their indexes", 0, false, get("/rules")),
			leaf("add <rule.json|->", "Append a rule", 1, true,
				func(c *cobra.Command, args []string) error {
					return sendRule(c, http.MethodPost, "/rules", args[0])
				}),
			leaf("update <index> <rule.json|->", "Replace a rule (needs --expected-revision)", 2, true,
				func(c *cobra.Command, args []string) error {
					return sendRule(c, http.MethodPut, "/rules/"+url.PathEscape(args[0]), args[1])
				}),
			leaf("delete <index>", "Delete a rule (needs --expected-revision)", 1, true,
				func(c *cobra.Command, args []string) error {
					return o.print(c, http.MethodDelete, "/rules/"+url.PathEscape(args[0]), nil)
				}),
		),
	}
}

func checkLiveCommand(o *remoteOptions) *cobra.Command {
	var req struct {
		Subject    string   `json:"subject"`
		Username   string   `json:"username"`
		Groups     []string `json:"groups"`
		Scopes     []string `json:"scopes"`
		Human      bool     `json:"human"`
		Kind       string   `json:"kind,omitempty"`
		Capability string   `json:"capability"`
		Repo       string   `json:"repo"`
		Branch     string   `json:"branch"`
	}
	cmd := &cobra.Command{
		Use:   "check-live",
		Short: "Ask the daemon whether a principal holds a capability",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return o.print(c, http.MethodPost, "/check", req)
		},
	}
	apiclient.AddClientFlags(cmd.Flags(), &o.client)
	cmd.Flags().StringVar(&req.Subject, "subject", "", "Principal subject")
	cmd.Flags().StringVar(&req.Username, "username", "", "Principal username")
	cmd.Flags().StringSliceVar(&req.Groups, "groups", nil, "Token groups")
	cmd.Flags().StringSliceVar(&req.Scopes, "scopes", nil, "Token scopes")
	cmd.Flags().BoolVar(&req.Human, "human", false, "Check as a person signed in through OIDC, which super admin requires")
	cmd.Flags().StringVar(&req.Kind, "kind", "", "What --subject is, for team membership: agent (certificate name) or user (OIDC subject)")
	cmd.Flags().StringVar(&req.Capability, "capability", "", "Capability, e.g. repo:write")
	cmd.Flags().StringVar(&req.Repo, "repo", "", "Repository")
	cmd.Flags().StringVar(&req.Branch, "branch", "", "Branch")
	_ = cmd.MarkFlagRequired("capability")
	return cmd
}
