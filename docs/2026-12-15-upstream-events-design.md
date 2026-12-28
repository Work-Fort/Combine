# Upstream Events Design

**Goal:** record what happens on a repository's GitHub upstream in an ordered, durable feed. Readers such as Flow decide what to do with it; Combine never posts these events anywhere itself.

Off by default. Opt in per repository with `upstream_events` (REST `PATCH /api/v1/repos/{repo}/upstream`, `combine repos upstream --upstream-events`, MCP `configure_repo_upstream`). Only github.com upstreams are supported.

## Settings

| Setting | Where | Default |
|---|---|---|
| `upstream_events` | repository | `false` |
| `release_workflow` (workflow name, or file name such as `release.yml`) | repository | `Release` |
| `upstream_events_poll_interval` (Go duration, `0` disables, minimum `10s`) | `settings` table | `60s` |
| `upstream_events_retention_days` (`0` keeps forever) | `settings` table | `30` |

The daemon re-reads the `settings` table every few seconds, so changes need no restart. Change them with `combine settings set` or, on the server host, `combine admin upstream-events`; see `2026-12-15-db-settings-design.md`. An invalid value pauses polling and is logged.

`COMBINE_UPSTREAM_GITHUB_API_URL` overrides the API root for tests. It must be https.

## Feed

`GET /api/v1/repos/{repo}/upstream/events?after=<seq>&limit=<1..500>`, permission `repo:read`.

- The answer is `workfort.combine.v1.UpstreamEventPage` as ProtoJSON. `seq`, `run_id`, `next_after`, `oldest_seq` and `latest_seq` are JSON strings; `number` and `run_attempt` are JSON numbers. Fields that are empty, `0` or `false` are left out, also `events` on an empty page.
- `seq` is per repository, strictly increasing and without gaps. Every writer first updates the feed's row, which holds a lock until commit, so a reader never sees N+1 before N.
- `(repo, id)` is unique. Overlapping polls, retries and restarts do not create duplicates.
- Events, object state and cursors are committed in one transaction per source.
- `feed_id` changes when the repository is deleted and re-added, and when `upstream_url` is changed to a different GitHub repository. It is empty until the feed exists.
- Pruning always keeps the newest event, so `oldest_seq` and `latest_seq` stay meaningful: a reader with `after + 1 < oldest_seq` has missed events.

Each feed also has a version that every commit must match. A poll that raced with a deletion, a URL change or another daemon is discarded.

## Events

| type | action | id |
|---|---|---|
| `issue` | `opened`, `closed`, `reopened` | `github:issue:<n>:<action>[:<time>]` |
| `pull_request` | `opened`, `updated`, `closed`, `merged`, `reopened` | `github:pr:<n>:<action>[:...]` |
| `review` | `submitted` | `github:review:<id>` |
| `workflow_run` | `started`, `completed` | `github:run:<id>:<attempt>:<action>` |
| `ci` | `completed` | `github:ci:<sha>:<hash of head repo and branch>:<n>` |
| `release` | `published`, `ready` | `github:release:<id>:<action>` |
| `release` | `failed` | `github:release_run:<run id>:<attempt>:failed` |

Treat ids as opaque.

Semantics worth knowing:

- **Known state, not history.** GitHub is polled, so events are derived by comparing objects with their last known state (`upstream_items`). An issue opened and closed between polls gives both events; two pushes between polls give one `updated`.
- **`occurred_at`** of `updated` and `reopened` is the object's `updated_at`, because listings do not carry the exact time.
- **`actor`** is empty where the API does not say who acted: `updated`, `reopened`, `ci`. `author_association` is empty on runs and releases, because the API has none there.
- **`head_repo`** equals `upstream_repo` for our own branches. It is empty if the fork was deleted.
- **`target_branch`** is the branch a pull request merges into, as of the poll that recorded the event. It is set on every `pull_request` event and empty on other types and on events recorded before the field existed.
- **`workflow_run`:** a run waiting for approval (`action_required`) is reported by GitHub as completed, and later runs as the same attempt. It is treated as unfinished. Skipped runs have no `started`.
- **`ci`:** one result per head repo, branch and commit, once all known runs have finished and a further poll shows nothing new. The first match decides:
  1. `failure`: any run ended in `failure`, `timed_out` or `startup_failure`.
  2. `cancelled`: the latest run of any workflow was cancelled, for example by a job's time limit. A cancelled run does not count once a newer run of the same workflow exists for the same head repo, branch and commit, whatever that run's result. Workflows are told apart by their GitHub id, because two files may share a name; runs stored before ids were recorded are compared by name.
  3. `success`: any run succeeded.

  Otherwise there is no event: skipped, neutral and stale runs say nothing themselves. `url` links to the newest run that decided the result, and `title` names the workflows that did. Emitted again, with a new id, only when the result changes.
- **`release/ready`:** the release exists and the newest release workflow run on the tag's commit succeeded. Runs for pull requests or forks do not count. If the commit has several public tags and the run does not say which one it built, each of their releases is ready once the release run and all runs started with it have succeeded; that event has no `run_id`. Watched for 7 days after publishing.
- **`release/failed`:** the release workflow failed. This often happens before a release, or even a tag, exists; `tag` is then empty.
- **Backfill:** the first poll records open issues and pull requests, the latest 20 runs with their CI results, and the latest 5 releases, with `backfill: true`. Older objects produce events only for things that happen after that.

Titles and names are untrusted. They are stored as plain text, stripped of control and text-direction characters, and cut to 256 characters. Issue and PR bodies are not stored.

## Polling

- Sources are polled in order: `issues`, `pull_requests`, `reviews`, `workflow_runs`, `releases`, `release_runs`. Four repositories are polled at once; the first poll of each is spread over the interval and later ones vary by 10%.
- Listings use ETags. An unchanged repository costs four `304` responses per poll, which do not count against the rate limit when authenticated.
- Listings are read newest first up to the last successful poll, with a five-minute overlap.
- Rate limits are tracked per token. Below 50%, 25% and 10% of the budget, polling slows down 2, 4 and 10 times. At 5% it stops until the reset, leaving the rest to the token's other users. `Retry-After` is respected; without it, a secondary limit waits one minute, doubling each time.
- A source that answers 401, 403, 404 or 410 is recorded in the poll status, logged once, and retried every 10 minutes. The other sources continue.
- On shutdown, requests are canceled and the daemon waits for the poller before closing the database.

## Security

- The token comes from the same per-organization lookup as sync and publish, re-read for each poll.
- The API host must be `api.github.com` with `github.com` in `allowed_hosts`, or be in `allowed_hosts` itself. Otherwise the poller does not start.
- Redirects are followed only on the same host. Page links from responses are never followed; only page numbers are used.
- Private, loopback and link-local addresses are refused when connecting, after DNS resolution, unless `--upstream-allow-private` is set.

## Differences between GitHub's behavior and the original spec

- `GET /commits/tags/<tag>` returns 422 for an annotated tag, so tags are resolved through `git/ref/tags` and `git/tags`.
- The pull request listing has no `since` parameter and no `merged_by`. One extra request per closed pull request finds the actor and the merge commit.
- Workflow runs have no `author_association` and cannot be listed by update time. Unfinished runs that drop off the first page are checked one by one every 5 minutes. A re-run of a run that had already finished is missed if more than 100 newer runs exist, except for the release workflow of a watched release.
- Repositories with issues disabled answer 410.
