# The workflow format port

Combine reads the workflow files of a repository itself, so that it can plan their
runs without the forge that they were written for. This is the first part: it reads
and checks, and it runs nothing.

| Part | Where |
|---|---|
| Port, types, limits | `internal/domain/workflow_format.go` |
| GitHub's files | `internal/infra/githubworkflows` |
| Conformance suite, commit in memory | `internal/infra/workflowformat/formattest` |
| Fake with a syntax of its own | `internal/infra/workflowformat/fake` |
| Commit in a bare repository | `internal/infra/git/workflow_tree.go` |

Nothing in the server uses the port yet.

## The port

`WorkflowFormat` has two methods:

- `Read` takes the tree of one commit and returns a `WorkflowSet`: the plans, the
  local actions, the inventory and the diagnostics.
- `Match` says whether a `WorkflowEvent` starts a plan. It evaluates triggers only,
  and no conditions of jobs. If a trigger fits but the commit message asks for no
  runs, `SkipReason` says so.

It is separate from `domain.Forge`, which calls a remote forge, and from
`WorkflowAction`, which is a durable write to one. A format sees a repository only
through `WorkflowCommitTree`: entries with path, mode and size, and the bytes of a
blob. It has no disk, network, variables or processes, and it never learns which
remote the repository has.

**Plans and inventory are separate.** A `WorkflowPlan` can run. The
`RepoAutomationInventory` has files that can't: code owners, templates of issues and
pull requests, settings for dependency updates, and local actions. Both keep the
path, the Git mode and the unchanged bytes.

**Texts aren't evaluated.** A `WorkflowValue` has the text as written, and `Dynamic`
says that it has expressions. The one exception is a runner that comes directly from
the matrix, such as `${{ matrix.os }}`: it is looked up to find unsupported ones.

## Matrices

`WorkflowMatrix.Jobs` has the jobs that a matrix makes, in GitHub's order, if
`Expanded` is set. The axes, `include` and `exclude` stay as they are in the file.
The rules are those of `MatrixBuilder` in GitHub's runner, also the loose `==` that
`include` and `exclude` compare with.

Expressions aren't evaluated. One that is only a value of a job stays in it as text.
If the number of jobs or a comparison depends on one, the matrix isn't expanded and
has an `unresolved_expression`.

## Skipped commits

GitHub's format looks for `[skip ci]`, `[ci skip]`, `[no ci]`, `[skip actions]` and
`[actions skip]` anywhere in a commit message, in any case. It also reads the trailer
`skip-checks: true`, or `skip-checks:true`, in any case. The trailer must be the end of the
message, apart from white space, and come after two empty lines. Line ends may be `\n` or
`\r\n`.

Which messages count depends on the event:

| Event | Messages |
|---|---|
| Push, of a tag too | `CommitMessage`, the head commit, and all of `PushCommitMessages`. One commit that asks is enough to skip the whole push |
| Pull request | Only `CommitMessage`, the head commit. `PushCommitMessages` is ignored |
| Manual start, schedule | None. They are never skipped |

`PushCommitMessages` is optional. Without it, an earlier commit of a push that asks for
no runs isn't noticed.

**A skipped check hasn't passed.** `SkipReason` says that nothing ran. A required check
that was skipped, or that can't be resolved, never counts as passed, so it holds up a
merge until it runs and passes. `domain.EvaluateRequiredChecks` has this rule.

## Inputs

The `with` of a call of a local workflow or action is compared with the inputs that
its file declares. For workflows a problem is an error, as on GitHub. For actions it is
a warning, because GitHub runs them anyway. Actions have no types. A value with an
expression fits every type. Secrets aren't compared.

## Limits

`WorkflowTreeReader` enforces the limits on files, bytes and entries for every
format. A limit of zero or less means the default, so none can be switched off.

| Limit | Default |
|---|---|
| One file | 512 KiB |
| All files together | 8 MiB, 500 files |
| Directory entries | 10,000 |
| Nesting of values, and of aliases | 64, and 8 |
| One file with its aliases expanded | 50,000 values and 4 MiB of text |
| Jobs of one matrix | 256, as on GitHub |
| Diagnostics | 1,000 |

A file over a limit has a diagnostic and no plan. The expansion is counted before
anything is built, and the count stops at the limit.

A matrix over its limit isn't expanded and has a `limit_exceeded`. The jobs are made
one by one, so a matrix with 10^40 combinations stops at job 257. All matrices of a file
together may have as many values as the file itself, and take 250,000 steps for
comparisons, so that one that excludes almost everything stops too.

## Diagnostics

Each one has a path, line, column, severity, code and message. Line and column are 0
if it is about a whole file or directory. An `error` means that the file must not run
as it is, a `warning` that something isn't in the commit or probably isn't as
intended, and `info` that a file has no effect.

| Code | Severity | Meaning |
|---|---|---|
| `malformed` | error | Not valid YAML, or not a valid workflow or action |
| `malformed_expression` | error | Wrong syntax, or an expression where none can be |
| `duplicate_key` | error | A key is there twice |
| `unknown_key` | error | A key that the format doesn't have, or that Combine doesn't know |
| `unsupported_key` | error | A known key that Combine doesn't support: `environment`, `snapshot`, `credentials`, `pre-if`, `post-if` |
| `unsupported_trigger` | warning, error | An event that Combine doesn't have, or that doesn't exist |
| `unsupported_runner` | error, warning | macOS or Windows, or a runner that Combine doesn't know |
| `unsupported_identity_token` | error | `id-token: write`, or `write-all`, which includes it |
| `unsupported_context` | error, warning | A context that doesn't exist or can't be used there, or a value from `secrets` or `vars` |
| `unsupported_function` | error | An unknown function |
| `unsupported_file_mode` | error | A symbolic link or submodule where a file must be |
| `unresolved_expression` | warning | The runner, or the jobs of a matrix, are only known during a run |
| `unresolved_external_reference` | warning | An action, workflow or image from elsewhere |
| `missing_local_reference` | error, warning | A local action or workflow that isn't there or is broken, or a file that an action runs |
| `missing_input` | error, warning | A local workflow or action needs an input that isn't passed |
| `unknown_input` | error, warning | It doesn't declare an input that is passed |
| `wrong_input_type` | error | A text for a boolean, for example |
| `unknown_need` | error | `needs` names a job that doesn't exist |
| `needs_cycle` | error | Jobs need each other |
| `call_cycle` | error | Workflows, or actions, call each other |
| `excessive_expansion` | error | Over a limit for values or aliases |
| `limit_exceeded` | error | Over a limit for files, bytes, entries or the jobs of a matrix |
| `ignored_file` | info | A file that the format doesn't use where it is |
| `changed_paths_unknown` | warning | From `Match`: a path filter was not applied |
| `diagnostics_incomplete` | error | There are more diagnostics |

Jobs or files in several cycles together have one diagnostic, with the shortest
cycle.

## Paper check: GitLab

This is how `.gitlab-ci.yml` would fit the port without a change to the domain. No
code for it exists.

| GitLab | Port |
|---|---|
| The file | One `WorkflowPlan` |
| `stages`, `stage` | `WorkflowJob.Needs`: a job without `needs` needs all jobs of the stage before it |
| `needs` | `WorkflowJob.Needs`; `needs: []` gives none |
| `workflow: rules`, `only`, `except` | `WorkflowTrigger`s with filters. What they can't express stays in the `Condition` of the jobs |
| `rules` of a job, `when: manual` | `WorkflowJob.Condition`, with the text of the rules |
| `include: local` | `WorkflowReferenceLocal`; the adapter merges the file, and reports `call_cycle` and `missing_local_reference` |
| `include: remote`, `project`, `component`, `template` | `WorkflowReferenceExternal` with `unresolved_external_reference` |
| `trigger` | `WorkflowJob.Calls` |
| `extends`, `!reference`, anchors | Expanded by the adapter within `MaxExpandedNodes` and `MaxAliasDepth` |
| `image`, `services` | `WorkflowJob.Container` and `Services`; `alias` is the service's name |
| `before_script`, `script`, `after_script` | `WorkflowStep`s with `Run` |
| `artifacts` | `WorkflowArtifact` with the paths; `dependencies` is one with `Fetch` |
| `parallel: matrix` | `WorkflowMatrix.Include` |
| `variables`, `resource_group`, `tags` | `Environment`, `Concurrency`, `Runner.Labels` |
| `id_tokens` | `unsupported_identity_token` |
| `cache`, `environment`, `release`, `pages` | `unsupported_key` until the domain has them |

Two things would be coarser than in GitLab: rules are kept as text, and the reports
in `artifacts: reports` have no type.
