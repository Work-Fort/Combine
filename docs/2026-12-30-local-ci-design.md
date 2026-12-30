# Local CI: design for review

Combine should run a repository's GitHub workflow files itself, unchanged and without
GitHub (`wi_5347a78c`). This document proposes answers to the open questions of that
item. **Nothing here is built.** What exists reads and checks the files, offline
([The workflow format port](2026-12-30-workflow-format-port.md)).

Facts about other projects were read on 2026-12-30 from the source of `act` v0.2.99 and
`actions/runner`, and from GitHub's documentation. No engine was run. The engine
comparison that `wi_5347a78c` asks for, with whole workflows and GitHub blocked, is
still to do.

## Decisions to review

| | Proposal |
|---|---|
| Engine | Combine plans, and a small runner of our own executes one job in one VM. `act` is a reference and a source of parts, not the engine |
| `GITHUB_TOKEN` | A token per job, for one repository, that ends with the job. Combine answers a short list of API calls and refuses the rest by name |
| Actions | Only from a mirror in Combine, by full commit ID. A missing one is a failure, never a download |
| Moving over | One owner of CI per repository. GitHub's workflows are switched off, and that is checked, before Combine starts any |

## Who does what

| Part | Job |
|---|---|
| Combine | Meaning of the files, triggers, tokens, mirror, artifacts, cache, checks and logs |
| Flow | Durable order of the jobs of a run: `needs`, retries, cancelling |
| Nexus | One throwaway VM for each job, with limits on time, size and network |
| Runner in the VM | Steps, expressions, workflow commands, service containers |

Flow and Nexus get plans without any GitHub names. Service containers and Docker builds
need containers inside the VM, so jobs need a VM (`POST /v1/vms`, Kata) and not a plain
Nexus job. Nexus still lacks a run time limit that it enforces itself
(`max_runtime_sec`), with a deadline that a restart doesn't reset. That blocks
unattended use.

## Engine

Both candidates have a permissive license: `act` is MIT, and so is GitHub's own
`actions/runner`. No GPL or LGPL code is needed either way. The licenses of `act`'s
dependencies must be checked before any of it is linked.

What `act` v0.2.99 does, against what we need:

| Need | `act` |
|---|---|
| One VM for each job | Runs the whole plan in one process, with all jobs as containers on one Docker daemon |
| No way out of a job | Mounts the Docker socket into job containers by default (`--container-daemon-socket -` turns it off) |
| Durable runs | The state is in the process. If it ends, the run is lost |
| `timeout-minutes` of a job | Only logged. The one of a step works |
| `concurrency` | Accepted and ignored |
| `permissions` | Ignored. A job has the token that the caller gives |
| OIDC | None. We report it as unsupported too |
| Offline actions | `--action-offline-mode` still tries to fetch first, and uses its copy if that fails |
| Artifacts | Has a server for the v4 protocol |
| Cache | Has a server, for the older `_apis/artifactcache` protocol only |
| Expressions, composite and Node actions | Work, and are the most useful parts |

The gaps are in planning, isolation and tokens, which are the parts that Combine, Flow
and Nexus own anyway. Wrapping `act` would mean one `act` in each VM, with a workflow
cut down to one job, and a second planner whose rules differ from ours.

**Proposal:** build the planner on the workflow format port, and a runner that gets one
planned job. Before that, compare it in a short test with "one `act` per VM", using
the workflows below. Take `act` after all if it runs them completely and its planner can
be left unused.

GitHub's runner isn't a candidate as it is: it gets its jobs from GitHub's service over
a protocol that isn't documented. It is the best reference for behaviour.

## `GITHUB_TOKEN` and the `github` context

**Token.** Combine makes one for each attempt of a job:

- It is valid for one repository and one job, and ends when the job ends or at its
  deadline. Combine checks the job's state on each call, so cancelling ends it at once.
- Its rights are the `permissions` of the job, or of the workflow, and never more than
  the repository's setting. The default is `contents: read`.
- Pull requests from forks get a read-only token and no secrets.
- What it does starts no workflows, apart from manual starts, as on GitHub. Otherwise
  the tag that our release workflow pushes could start it again.
- It can't be used for Combine's own API, for other repositories or for GitHub.

**Context.** `GITHUB_SERVER_URL`, `GITHUB_API_URL`, `ACTIONS_RUNTIME_URL` and
`ACTIONS_RESULTS_URL` point to Combine's gateway for jobs. The VM can reach only that
gateway and what the network policy allows. Reaching it isn't enough: every call
needs the token of the job.

| Values | From |
|---|---|
| `sha`, `ref`, `ref_name`, `ref_type`, `base_ref`, `head_ref` | The event |
| `repository`, `repository_owner`, `actor`, `triggering_actor` | Combine |
| `run_id`, `run_number`, `run_attempt`, `job`, `workflow` | The run. Numbers must fit JavaScript's integers |
| `event` | A payload in GitHub's form, made from Combine's typed event. Properties that Combine doesn't have are left out, and listed in the documentation |

**API.** The calls that the actions in our own workflows make, from their source:

| Used by | Calls |
|---|---|
| `actions/checkout` | Git over HTTP. `GET /repos/{r}` for the default branch, and archives if there is no Git |
| `github-tag-action` | `GET` of `tags`, `commits`, `compare`, `git/ref/tags/{t}`. `POST` of `git/tags` and `git/refs`, `PATCH` of `git/refs/tags/{t}` |
| `action-gh-release` | `GET`, `POST`, `PATCH` and `DELETE` of `releases` and their assets, `releases/generate-notes` |
| `upload-artifact`, `download-artifact` | The artifact service (`/twirp/…ArtifactService`), not the REST API |
| `mise-action`, `setup-go`, buildx with `type=gha` | The cache service. Also downloads from other hosts |

Start with these and `issues` and `pulls` for comments. Everything else answers `501`
with the name of the call, and the check of the job shows it. An empty or invented
answer is worse than a failure.

Combine has no releases, artifacts or caches yet. They come before the release
workflow can run. `ghcr.io` in a file is an external destination: a job needs a
credential and network access for it, and Combine never redirects it.

## Third-party actions

- **Mirror.** Combine keeps a bare repository for each allowed action, filled by an
  administrator or a schedule, and never by a job. A job gets the files of one commit
  from it.
- **Pinning.** `owner/repo@v4` is resolved when the run is planned. The full commit ID is
  stored with the run, and re-runs use the same one. If a tag moved since the last
  run, the run says so. A repository can require full commit IDs in its files.
- **A miss fails** the job before it starts, with the reference and its line. Nothing
  is fetched from GitHub instead.
- **Nested ones.** Composite actions use others, so the mirror reads `action.yml` with
  the same parser and lists all that is needed. Images need a registry mirror and are
  pinned by digest.
- **Not covered:** what an action downloads while it runs, such as compilers. That is
  a matter of the network policy, and a real gap for "offline".
- An action keeps its own license. The mirror stores copies for the instance and
  doesn't publish them.

## Moving between GitHub CI and local CI

Combine pushes to GitHub, and that push starts GitHub's workflows. A local setting
can't stop them. Changing the files would, but they must stay as they are, and
`[skip ci]` would change every commit. So GitHub's side is switched off by its API:
disable each workflow, or Actions for the repository. The second also covers workflows
that are added later, so it is the default.

A repository has one owner of CI, with a number that grows with each change:

```mermaid
stateDiagram-v2
  github --> to_local: administrator
  to_local --> local: GitHub is off and idle
  to_local --> github: cancelled or failed
  local --> to_github: administrator
  to_github --> github: local runs ended, GitHub is on
```

- **In between, nobody starts anything.** Events are kept and are planned once for the
  new owner. GitHub doesn't run what was pushed while it was off, so on the way back
  those commits need a manual start, or stay without a run. The administrator
  sees the list.
- **Check, don't assume.** `local` starts only after GitHub said that Actions are off
  and that no run is queued or going. If GitHub can't be reached or the token may not
  ask, the change stops. A regular check looks for Actions that were switched on again,
  stops new local runs and raises an alert.
- **One run for each event.** The key is repository, workflow file, event, ref, commit
  and owner number. A push that arrives from the API and again from the sync is one
  event.
- **Releases and deployments** need a second guard, because a retry can repeat them
  too. A job with `contents: write` or `packages: write` runs only for the current
  owner, checked again when it writes. Creating a tag or release that exists fails.
  For external registries Combine can't check that, so those jobs aren't
  repeated automatically.
- **Required checks.** If GitHub protects the branch, it waits for checks that no longer
  come. Combine has to report them as commit statuses with the same names, or the rule
  must change. The change to `local` lists the affected rules first.
- **Settings outside Git** (secrets, variables, environments) have to be entered again.
  GitHub never returns the values of secrets. The names come from the files.

## Combine's own workflows

Read from commit `a4d1c76173247cf5dd06b1365ed0140fcf355717` of this repository with
`WorkflowTree` and `githubworkflows.Format.Read`, with the default limits. Result: 3
plans, 12 jobs, no local actions, no other GitHub files, no matrix, 0 errors and 38
warnings.

| | `build-image.yaml` | `ci.yaml` | `release.yml` |
|---|---|---|---|
| Triggers | push to `master` and pull requests, both with `paths`; schedule; manual | push to `master`, pull requests | push to `master` with `paths-ignore` |
| Jobs | `check`, `publish` | `breaking-changes`, `web`, `ci`, `unit-postgres`, `e2e-postgres`, `container-smoke` | `tag`, `build`, `docker`, `release` |
| Runner | `ubuntu-latest` | `ubuntu-latest` | `ubuntu-latest` |
| Services | none | `postgres:17`, in two jobs | none |
| Artifacts | upload, download | upload after a failure | upload, download |
| Outputs between jobs | none | none | 3, from `tag` |
| Write permissions | `packages` | none stated | `contents`, `packages` |
| External actions | `checkout@v6`, `setup-buildx@v4`, `build-push@v7`, `login@v4`, `upload-artifact@v4`, `download-artifact@v4` | `checkout@v6`, `mise-action@v3`, `upload-artifact@v4` | `checkout@v6`, `setup-go@v5`, `mise-action@v3`, `github-tag-action@v7`, `setup-qemu@v3`, `setup-buildx@v4`, `login@v4`, `build-push@v7`, `upload-artifact@v4`, `download-artifact@v4`, `action-gh-release@v2` |
| `unresolved_external_reference` | 6 | 11 | 15 |
| `unsupported_context` | 1: `secrets.GITHUB_TOKEN` | 1: `vars.ALLOW_MAJOR_BUMP` | 4: `secrets.GITHUB_TOKEN` 3 times, `vars.ALLOW_MAJOR_BUMP` |
| First thing missing to run it | Docker in the VM, cache service | Docker in the VM, action mirror | Release API, `ghcr.io` credential |

What it shows:

- **All 11 actions that we use are named by tag**, not by commit ID. Pinning at planning time isn't
  optional.
- **`ci.yaml` is the first goal.** It needs no secret and writes nothing. It needs the
  mirror, artifacts, service containers, and Docker for `container-smoke`.
- **`release.yml` is the last.** It is also the one where a double run does harm.
- **The parser doesn't see scripts.** `docker`, `apt-get`, `sudo` and `mise` in `run`
  give no diagnostic, but need Docker, root and the network.
- Our files have no matrix, reusable workflow or local action. The survey of 14 of our
  repositories in `wi_5347a78c` found 23 jobs with a matrix, so the engine test
  needs other repositories too.

## Order of work

1. Engine test with `ci.yaml` and one repository with a matrix, with GitHub blocked.
2. Token and gateway, mirror, artifacts. Then `ci.yaml` runs locally, with GitHub still
   the owner, and results shown as information only.
3. Change of owner, cache, required checks.
4. Releases and packages. Then `release.yml`.

## Questions for the review

1. May a run in step 2 happen beside GitHub's, if it has no write permissions and no
   secrets? The proposal assumes yes.
2. Does Flow keep the state of a run, or does Combine keep it and Flow only order the
   jobs?
3. Is `max_runtime_sec` in Nexus planned before step 2?
4. Who may fill the action mirror: the administrators of the instance, or also those of
   a repository?
