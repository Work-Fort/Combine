package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// ciTimeout leaves room for Combine's own two-minute limit on forge calls.
const ciTimeout = 3 * time.Minute

// NewCICmd returns the ci command, which reads check results and job logs
// from a repository's upstream forge (GitHub), re-runs failed jobs, and starts
// workflows and cancels their runs.
func NewCICmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "ci",
		Short: "Read CI checks and job logs on a repository's upstream forge (GitHub), re-run failed jobs, start workflows and cancel runs",
		Long: `Read the CI results of a commit or pull request on a repository's upstream forge,
read the logs of failed jobs, re-run them, start workflows by hand and cancel runs. Combine calls the forge with the
repository's upstream token, which never leaves the daemon.`,
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newCIChecksCmd(opts), newCILogsCmd(opts), newCIRerunCmd(opts), newCICancelCmd(opts), newCIDispatchCmd(opts))
	return cmd
}

func (o *cliOptions) ciClient() (*apiclient.Client, error) {
	cfg := o.clientCfg
	if cfg.Timeout <= 0 {
		cfg.Timeout = ciTimeout
	}
	return apiclient.New(cfg)
}

type ciCheck struct {
	Name    string  `json:"name"`
	State   string  `json:"state"`
	RunID   wireInt `json:"run_id"`
	JobID   wireInt `json:"job_id"`
	HTMLURL string  `json:"html_url"`
}

func newCIChecksCmd(opts *cliOptions) *cobra.Command {
	var sha string
	var pr int
	cmd := &cobra.Command{
		Use:   "checks <repo> (--pr <n> | --sha <sha>)",
		Short: "List the latest checks of a pull request or commit (repo:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if (sha == "") == (pr == 0) {
				return fmt.Errorf("give exactly one of --pr or --sha")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if pr != 0 {
				q.Set("pr", strconv.Itoa(pr))
			} else {
				q.Set("sha", sha)
			}
			var res struct {
				Repo     string `json:"repo"`
				Upstream string `json:"upstream"`
				SHA      string `json:"sha"`
				Summary  struct {
					Total, Passed, Failed, Pending, Other int
				} `json:"summary"`
				Checks []ciCheck `json:"checks"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0])+"/ci/checks?"+q.Encode(), nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			tw := newTabWriter(out)
			_, _ = fmt.Fprintln(tw, "NAME\tSTATE\tRUN\tJOB\tURL")
			for _, ch := range res.Checks {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ch.Name, ch.State, idOrDash(ch.RunID), idOrDash(ch.JobID), ch.HTMLURL)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			s := res.Summary
			_, _ = fmt.Fprintf(out, "%s @ %s: %d checks, %d passed, %d failed, %d pending, %d other\n",
				res.Upstream, shortSHA(res.SHA), s.Total, s.Passed, s.Failed, s.Pending, s.Other)
			return nil
		},
	}
	cmd.Flags().IntVar(&pr, "pr", 0, "Pull request number on the forge")
	cmd.Flags().StringVar(&sha, "sha", "", "Commit SHA")
	return cmd
}

func newCILogsCmd(opts *cliOptions) *cobra.Command {
	var job int64
	var full bool
	cmd := &cobra.Command{
		Use:   "logs <repo> --job <id> [--full]",
		Short: "Show a job's log, cut to its failures (repo:read)",
		Long: `Show the log of a CI job. By default only the failed steps are shown, cut to the
failing lines (--- FAIL, FAIL, panic, DATA RACE, error) with 15 lines of context,
without ANSI codes and timestamps, at most 64 KiB. --full shows the whole log
(its last 5 MiB). With --json, the job, its steps, the log, a short excerpt and
whether the log was truncated.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if job <= 0 {
				return fmt.Errorf("--job is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			path := apiclient.RepoPath(args[0]) + "/ci/jobs/" + strconv.FormatInt(job, 10) + "/log"
			if full {
				path += "?full=true"
			}
			headers := http.Header{}
			if opts.jsonOut {
				headers.Set("Accept", "application/json")
			}
			body, status, err := client.DoWithHeaders(c.Context(), http.MethodGet, path, nil, headers)
			if err != nil {
				return err
			}
			if status >= http.StatusBadRequest {
				var e struct {
					Error string `json:"error"`
				}
				_ = json.Unmarshal(body, &e)
				return &apiclient.APIError{StatusCode: status, Message: e.Error, RawBody: strings.TrimSpace(string(body))}
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), body)
			}
			_, err = c.OutOrStdout().Write(body)
			return err
		},
	}
	cmd.Flags().Int64Var(&job, "job", 0, "Job ID (from combine ci checks)")
	cmd.Flags().BoolVar(&full, "full", false, "Show the whole log")
	return cmd
}

func newCIRerunCmd(opts *cliOptions) *cobra.Command {
	var run int64
	cmd := &cobra.Command{
		Use:   "rerun <repo> --run <id>",
		Short: "Re-run the failed jobs of a finished workflow run (repo:write)",
		Long: `Re-run the failed jobs of a finished workflow run. How often each head
commit may be re-run through Combine is the server setting ci_max_reruns
(default 2); runs still in progress are refused.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if run <= 0 {
				return fmt.Errorf("--run is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res struct {
				RunID     int64  `json:"run_id"`
				HeadSHA   string `json:"head_sha"`
				Reruns    int    `json:"reruns"`
				MaxReruns int    `json:"max_reruns"`
			}
			path := apiclient.RepoPath(args[0]) + "/ci/runs/" + strconv.FormatInt(run, 10) + "/rerun-failed"
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path, nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "re-running the failed jobs of run %d (commit %s, re-run %d of %d)\n",
				res.RunID, shortSHA(res.HeadSHA), res.Reruns, res.MaxReruns)
			return err
		},
	}
	cmd.Flags().Int64Var(&run, "run", 0, "Workflow run ID (from combine ci checks)")
	return cmd
}

func newCICancelCmd(opts *cliOptions) *cobra.Command {
	var run int64
	var force bool
	cmd := &cobra.Command{
		Use:   "cancel <repo> --run <id> [--force]",
		Short: "Cancel a workflow run (repo:write)",
		Long: `Cancel a GitHub Actions workflow run that has not finished. GitHub stops it some
time after accepting the request. If the run ignores a normal cancel, use --force,
which also skips steps and jobs that run even when cancelled, such as those with
if: always(). The repository's upstream token needs Actions: read and write.`,
		Example: "  combine ci cancel org/repo --run 987654",
		Args:    cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if run <= 0 {
				return fmt.Errorf("--run is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res struct {
				RunID int64 `json:"run_id"`
				Force bool  `json:"force"`
			}
			path := apiclient.RepoPath(args[0]) + "/ci/runs/" + strconv.FormatInt(run, 10) + "/cancel"
			if force {
				path += "?force=true"
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path, nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			verb := "cancelling"
			if res.Force {
				verb = "force-cancelling"
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s run %d\n", verb, res.RunID)
			return err
		},
	}
	cmd.Flags().Int64Var(&run, "run", 0, "Workflow run ID (from combine ci checks)")
	cmd.Flags().BoolVar(&force, "force", false, "Force-cancel a run that ignores a normal cancel")
	return cmd
}

func newCIDispatchCmd(opts *cliOptions) *cobra.Command {
	var ref string
	var inputs []string
	cmd := &cobra.Command{
		Use:   "dispatch <repo> <workflow-file> [--ref <branch>] [--input k=v ...]",
		Short: "Start a workflow that has a workflow_dispatch trigger (repo:write)",
		Long: `Start a GitHub Actions workflow that has a workflow_dispatch trigger, and show the
new run's ID and URL. <workflow-file> is its file name in .github/workflows, e.g.
check.yml. The repository's upstream token needs Actions: read and write.`,
		Example: "  combine ci dispatch org/repo check.yml --ref my-branch --input arch=arm64",
		Args:    cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			if args[1] == "" || strings.Contains(args[1], "/") {
				return fmt.Errorf("give the workflow's file name only, e.g. check.yml")
			}
			body := struct {
				Ref    string            `json:"ref,omitempty"`
				Inputs map[string]string `json:"inputs,omitempty"`
			}{Ref: ref, Inputs: map[string]string{}}
			for _, in := range inputs {
				k, v, ok := strings.Cut(in, "=")
				if !ok || k == "" {
					return fmt.Errorf("--input %q is not key=value", in)
				}
				if _, dup := body.Inputs[k]; dup {
					return fmt.Errorf("--input %s is given twice", k)
				}
				body.Inputs[k] = v
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res struct {
				Workflow string `json:"workflow"`
				Ref      string `json:"ref"`
				RunID    int64  `json:"run_id"`
				HTMLURL  string `json:"html_url"`
				Note     string `json:"note"`
			}
			path := apiclient.RepoPath(args[0]) + "/ci/workflows/" + url.PathEscape(args[1]) + "/dispatch"
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path, body, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			if res.RunID == 0 {
				_, err = fmt.Fprintf(c.OutOrStdout(), "started %s on %s: %s\n", res.Workflow, res.Ref, res.Note)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "started %s on %s: run %d\n%s\n", res.Workflow, res.Ref, res.RunID, res.HTMLURL)
			return err
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "Branch or tag to run on (default: the upstream's default branch)")
	cmd.Flags().StringArrayVar(&inputs, "input", nil, "Workflow input as key=value (repeatable)")
	return cmd
}

func idOrDash(id wireInt) string {
	if id == 0 {
		return "-"
	}
	return strconv.FormatInt(int64(id), 10)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
