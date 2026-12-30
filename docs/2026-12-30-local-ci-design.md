# Local CI: design for review

Combine should run a repository's GitHub workflow files itself, unchanged and without
GitHub (`wi_5347a78c`). This document proposes answers to the open questions of that
item. **Nothing here runs a workflow.** What exists is offline: it reads and checks the
files ([The workflow format port](2026-12-30-workflow-format-port.md)), and has the rules
for ownership, events, writes and required checks as plain functions
(`internal/domain/local_ci_ownership.go`). The server uses neither yet.

It includes the findings of the reviews in #combine#2224 (architecture) and
#combine#2227 (Nexus). They don't clear anything to run.

Facts about other projects were read on 2026-12-30 from the source of `act` v0.2.99 and
`actions/runner`, and from GitHub's documentation. No engine was run. The engine
comparison that `wi_5347a78c` asks for, with whole workflows and GitHub blocked, is
still to do.

## Decisions to review

| | Proposal |
|---|---|
| Engine | **Open.** It needs the comparison without a network and the license audit first. The favourite: Combine plans, and a small runner of our own executes one isolated job |
| `GITHUB_TOKEN` | A token per job, for one repository, that ends with the job. Combine answers a short list of API calls and refuses the rest by name |
| Actions | Only from a mirror that the Fort's administrators run, by full commit ID. All are resolved before a job is sent out. A missing one is a failure, never a download |
| Moving over | One owner of CI per repository. GitHub's workflows are switched off, and that is checked, before Combine starts any. The two never run side by side |
| Events | An event has one ID, whatever its source and whoever owns CI. The owner's epoch fences writes only |

## Who does what

| Part | Job |
|---|---|
| Flow | Durable orchestration: the order of jobs from `needs`, attempts, retries, cancelling |
| Combine | The immutable event and plan, the view of the run in the forge, checks, logs, references to artifacts, and the decision whether something may be published. Also tokens, mirror and cache |
| Nexus | An isolated, throwaway place for each job, with limits on time, size and network |
| Runner in the job | Steps, expressions, workflow commands, service containers |

- **There is one scheduler, and it is Flow.** Combine gives Flow a plan and shows Flow's
  events in its own view of the run. It doesn't decide what runs next, and the view can
  be built again from the events.
- **The services talk in typed Proto** that names no forge. Flow and Nexus never see
  GitHub's names or the text of a workflow file.

### What Nexus can do today

From @nexus, for Nexus `6155ba3b` (#combine#2227). The path for ephemeral jobs has neither
of the two things that local CI needs:

| Need | Standard build jobs | Isolated Kata jobs |
|---|---|---|
| Builds inside of the job, and `services:` | No. Each step is one `podman run` from a fixed profile, without nested containers, a network for services, or a hypervisor | No. Each step is one container with `network == "none"`, and without volumes, caches, a kept workspace or nested containers. They aren't offered on live nodes yet |
| A deadline for the whole attempt by the clock, which a restart doesn't reset | Partly. `guards.job_timeout_min` survives restarts, but counts running time only, and saves it only when a step ends. So it is no deadline by the clock, and is inexact after a crash in a step | No. No deadline is stored |

Nested containers exist only for VMs. So local CI needs either execution in a Kata VM, or
explicit work on the job path in Nexus. That choice is open, neither is scheduled, and this
design assumes no date. Until a deadline by the clock survives a restart, nothing may run
unattended.

## Engine

**The choice is open** until two things are done: a comparison without a network, and an
audit of the licenses. `act` itself is MIT, and so is GitHub's own `actions/runner`. The
licenses of their dependencies haven't been checked, and must be before any of it is
linked or shipped.

What `act` v0.2.99 does, against what we need:

| Need | `act` |
|---|---|
| One isolated place for each job | Runs the whole plan in one process, with all jobs as containers on one Docker daemon |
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
and Nexus own anyway. Wrapping `act` would mean one `act` for each job, with a workflow
cut down to that job, and a second planner whose rules differ from ours.

**Favourite, not decided:** build the planner on the workflow format port, and a runner
that gets one planned job. The comparison is with "one `act` per job", using the
workflows below. Take `act` after all if it runs them completely and its planner can be
left unused.

**The comparison is no parallel run.** It works on copies, by hand, cut off from
everything real:

- no results to checks of a real commit, neither in Combine nor on GitHub
- no cache that anything else uses
- no secrets, and no real tokens
- no way to registries, releases, deployments or other places to publish

A read-only token isn't enough for that. It limits what a job may do with that one
token, but not what a step does over the network, to a shared cache, or with another
credential.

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
`ACTIONS_RESULTS_URL` point to Combine's gateway for jobs. A job can reach only that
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

- **Mirror.** Combine keeps a bare repository for each allowed action. A job never fills
  it, and gets the files of one commit from it.
- **Administration.** The mirror is shared, so it belongs to the Fort: only its
  administrators add actions and images, and say which pins are permitted. The
  administrators of a repository choose among the permitted pins for their own
  repository. That gives them no say in what other repositories trust.
- **Pinning.** Everything is resolved before the first job is sent out: actions, the
  actions that those use, and container images. Full commit IDs and image digests are
  stored with the plan and are frozen. Every retry uses the same ones, also if a tag has
  moved. A new run says if a tag moved since the last one. A repository can require full
  commit IDs in its files.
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

**There are no automatic parallel runs.** At any time one side owns the CI of a
repository, or nobody does. The owner has an epoch, a number that grows with each change:

```mermaid
stateDiagram-v2
  [*] --> external: connected to a forge
  [*] --> local: never connected
  external --> to_local: administrator
  to_local --> local: forge is off and idle
  to_local --> external: cancelled or failed
  local --> to_external: administrator
  to_external --> external: local runs ended, forge is on
```

`external` is the forge, here GitHub. The code uses that name because the model isn't
only for GitHub.

- **Never connected.** A repository that has no remote starts as `local`. Nothing has to
  be switched off, and it can't move. What happens when such a repository gets a remote
  later is open: the forge's CI must be known to be off before the first push to it.
- **In between, nobody starts anything.** Events are kept and are planned once for the
  new owner. GitHub doesn't run what was pushed while it was off, so on the way back
  those commits need a manual start, or stay without a run. The administrator
  sees the list.
- **Check, don't assume.** `local` starts only after GitHub said that Actions are off
  and then that no run is queued or going. If GitHub can't be reached or the token may not
  ask, the change stops. After a change is cancelled, Actions must be switched on again if
  they were already off. A regular check looks for Actions that were switched on again,
  stops new local runs and raises an alert.

**Which event is it?** Each event has a logical ID that is stored and never changes:

| Event | The ID is made of |
|---|---|
| Push, tag | Repository, kind, ref, commit |
| Pull request | Repository, kind, target branch, head commit, number, activity |
| Manual start | Repository, kind, ref, ID of the request |
| Schedule | Repository, kind, ref, cron expression, minute when it was due |

- **The source and the epoch aren't in it.** A push that arrives from the API and again
  from the sync is one event, also if the owner changed in between. With the epoch in
  the ID, it would run twice.
- **Ref and commit aren't enough** for manual starts and schedules. Two starts of the same
  commit are two events, and so are two ticks. The commit isn't in their ID, because the
  ref may have moved when the same request arrives again.
- **One run for each event and workflow file.**
- `opened` and `synchronize` for the same head commit count as one, because a sync can't
  always tell them apart.
- Pushing a commit to a ref that already had it before, for example after a forced push,
  is the same event and starts nothing. A manual start does.

**Attempts** have IDs of their own. A retry is a new attempt of the same event, and has the
epoch in which it started.

**What may be written?** The epoch fences writes, and Combine checks it at each one:

- An attempt may write or publish only while the owner is `local` and the epoch is still
  the one it started with. Local attempts that end after the move to the forge has begun
  can't publish any more.
- If an attempt of a job that can write (`contents: write`, `packages: write`, or a
  credential for another place) may have published something, and nobody knows whether
  it did, its retry is refused. First somebody, or a check of the destination, has to
  find out and record it. Retrying blindly could publish twice.
- Creating a tag or release that exists fails.

**Required checks.** Every required check needs an explicit `passed`. One that is skipped,
unsupported, unresolved, pending, failed or missing holds up the merge, also if the commit
message asked to skip it. If GitHub protects the branch, it waits for checks that no
longer come. Combine has to report them as commit statuses with the same names, or the
rule must change. The change to `local` lists the affected rules first.

**Settings outside Git** (secrets, variables, environments) have to be entered again.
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
| First thing missing to run it | Docker in the job, cache service | Docker in the job, action mirror | Release API, `ghcr.io` credential |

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

No step has a date, and none is cleared to run by this document.

1. Comparison of the engines with `ci.yaml` and one repository with a matrix, without a
   network and isolated as described above. Audit of the licenses. Then the choice.
2. In Nexus, or with Kata VMs: nested builds, service containers and a deadline that
   survives a restart.
3. Token and gateway, mirror, artifacts, change of owner, required checks. Then `ci.yaml`
   runs locally, in a repository that `local` owns.
4. Cache, releases and packages. Then `release.yml`.

## Answers from the review

| Question | Answer |
|---|---|
| May local runs happen beside GitHub's? | No, not automatically. Only the isolated comparison |
| Who keeps the state of a run? | Flow keeps orchestration and attempts. Combine keeps the event, the plan and the view |
| Does Nexus have a run time limit that fits? | Not yet, and nested builds and services are missing too |
| Who fills the action mirror? | The administrators of the Fort. Those of a repository choose among permitted pins |

## Still open

1. Which engine?
2. Kata VMs, or work on the job path in Nexus?
3. What must be checked when a repository that was never connected gets a remote?
4. Who may record that an uncertain publication was reconciled, and with what proof?
