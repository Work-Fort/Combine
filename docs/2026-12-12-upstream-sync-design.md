# Selective Upstream Sync & Branch Promotion Design (`v0.2.0`)

**Goal:** Use Combine as the primary local multi-agent Git forge and cross-repo scratchpad (`wip/*`, `integ/*`, `feat/*`), keeping Combine's local trunk synced cleanly from upstream GitHub (`GitHub -> Combine`), protecting local trunk from accidental agent divergence, and explicitly promoting only chosen feature branches back to GitHub (`Combine -> GitHub`) for normal PR review and CI.

All settings use generic flags, `COMBINE_*` environment variables, and per-repository API/CLI configuration.

---

## 1. Three-Part Architecture

1. **Inbound Trunk & Tag Sync (`GitHub -> Combine`):**
   - `POST /api/v1/repos/import`, `POST /api/v1/repos/{repo}/sync` (`dry_run`), and the automatic sync of `auto` repositories (see [Sync Modes](#sync-modes)) pull allowlisted upstream branches (`main`/`master`) and newly created release tags (`v*`) into Combine using `UpdateRefCAS` fast-forward and create-only tag writes.
2. **Local Multi-Agent Scratchpad & Trunk Protection (`allow_trunk_push: false` default):**
   - Arbitrary working, integration, and feature branches stay 100% local inside Combine for cross-repo agent testing and local Combine PRs.
   - When `upstream_url` is set and `allow_trunk_push` is `false` (default), Combine rejects both direct agent pushes (`pre-receive`) and local PR merges (`handleMergePullRequest`) targeting allowlisted trunk branches or `HEAD`.
3. **Explicit PR Branch Promotion (`Combine -> GitHub`):**
   - Operators and agents explicitly promote a vetted branch via `POST /api/v1/repos/{repo}/upstream/publish` (`combine repos publish <repo> <branch> [--as <upstream-branch>]` or `publish_repo_branch` MCP tool), and can delete a published feature branch again (see [Unpublishing a Feature Branch](#unpublishing-a-feature-branch)).
   - Pushes **only** `refs/heads/<branch>:refs/heads/<target>` using server-held credentials, fast-forward only by default; refuses targeting trunk/default branches unless `allow_trunk_push: true` **and** caller holds `repo:admin`.
   - A branch rewritten after publishing needs the opt-in `force_with_lease` (see [Force-Publish With a Lease](#force-publish-with-a-lease)).

---

## 2. Data Model & Migrations (`007_upstream_sync.sql`)

SQLite and Postgres extend `repos` with:
- `upstream_url TEXT NOT NULL DEFAULT ''`
- `upstream_public_branches TEXT NOT NULL DEFAULT '[]'`
- `upstream_public_tags TEXT NOT NULL DEFAULT '[]'`
- `upstream_sync_mode TEXT NOT NULL DEFAULT 'off'` (`"off"` | `"manual"` | `"auto"`)
- `upstream_allow_trunk_push BOOLEAN NOT NULL DEFAULT 0 / FALSE`
- `upstream_last_sync_at`, `upstream_last_sync_status`, `upstream_last_sync_error`

### Sync Modes

`upstream_sync_mode` (`--sync-mode` of `combine repos import` and `combine repos upstream`) decides who runs the inbound sync:

| Mode | Behaviour |
|---|---|
| `off` | Nothing syncs the repository automatically. |
| `manual` | Only `POST /api/v1/repos/{repo}/sync` (`combine repos sync <repo>`) syncs it. |
| `auto` | Combine also syncs it on its own, as below. A manual sync still works. |

An `auto` repository is synced:

1. **On release:** when the upstream event poller records a new `release` event (`published` or `ready`) that is not `backfill`, the repository is synced right after that poll, so the tag arrives within one poll interval (`upstream_events_poll_interval`). This needs `upstream_events`. A release seen again by a later poll does not sync again.
2. **On a schedule:** the `upstream-sync` job syncs every `auto` repository on the `upstream_sync_schedule` setting (default `@every 10m`; `disabled` turns it off; see [the settings design](2026-12-15-db-settings-design.md)). This brings branch updates and any release the poller missed, and also covers repositories without `upstream_events`.

Both run the same sync as the manual one, under the same per-repository lock, and only inbound: nothing is pushed to GitHub. A failure, such as a branch that cannot fast-forward, is recorded in `upstream_last_sync_status`/`upstream_last_sync_error` like any sync, logged, and counted in `combine_upstream_auto_syncs_total{trigger="release"|"schedule",result}`. There is no immediate retry: the next release or schedule tries again.

`011_force_publish.sql` adds `upstream_allow_trunk_force_push BOOLEAN NOT NULL DEFAULT 0 / FALSE` to `repos`, and the `force_publish_audit` table.

---

## 3. Safeguards

### Wildcard Guard (Branches & Tags)
Every pattern in `upstream_public_branches` and `upstream_public_tags` requires a non-empty literal prefix before any glob metacharacter (`*`, `?`, `[`, `{`). Bare `*`, `**`, `*/*`, `?foo`, and `[a-z]*` are rejected; `main`, `master`, `v*`, and `release/*` are accepted.

### Credential-Host Pinning & SSRF Guard
- Configured via `--upstream-allowed-hosts` (`COMBINE_UPSTREAM_ALLOWED_HOSTS`, default `["github.com"]`) and `--upstream-allow-private` (`COMBINE_UPSTREAM_ALLOW_PRIVATE`, default `false`).
- `ValidateUpstreamURL` accepts `https://`, `ssh://`, or `git@host:path` (rejecting `file://`, `http://`, and inline HTTPS userinfo), verifies lowercase `host` is in `allowed_hosts`, and when `allow_private` is `false` resolves host IPs and rejects loopback, link-local, RFC1918, IPv6 ULA, CGNAT (`100.64.0.0/10`), multicast, and unspecified addresses.
- Server credentials (the files in the `upstream_token_files` setting, or `COMBINE_UPSTREAM_TOKEN`, re-read dynamically per sync/publish) are injected exclusively via process env (`GIT_CONFIG_COUNT`, `http.https://<host>/.extraHeader`) when `scheme == "https"` and `host` matches `--upstream-allowed-hosts` — never written to `.git/config` or `argv`. With `--upstream-ca-cert` or a saved `ca_bundle`, `GIT_SSL_CAINFO` names a generated file with those certificates and the system's.
- Multi-org tokens: the `upstream_token_files` setting accepts comma-separated `OWNER=PATH` entries (e.g. `Work-Fort=/run/secrets/gh-work-fort,Kazatronics=/run/secrets/gh-kazatronics,KazW=/run/secrets/gh-kazw,VoidableUI=/run/secrets/gh-voidableui`) alongside an optional bare default `PATH`. The owner is the first path segment of the upstream URL, matched case-insensitively; the selected file is re-read on every sync/publish, so `secret-sync` rotations apply without restart. A mapped owner whose file is unreadable fails the operation rather than falling back to another org's token.

### Proxy and Extra Certificates
- In local mode, `PUT /api/v1/network` saves `http_proxy`, `https_proxy`, `no_proxy` and `ca_bundle` in `network_settings` (`015_network_settings.sql`). They have their own table because `setting_changes` keeps old values in readable form. `network_setting_changes` records who and when only.
- Every operation takes a snapshot of the settings when it starts (`internal/app/network`). Until something is saved, it follows the process environment.
- Combine itself decides whether the proxy applies, then gives git either the proxy or no proxy at all, without `no_proxy`. Otherwise git could read the list differently from the address check and connect directly to an unchecked host. For the same reason a redirect stays on the proxy, even to a `no_proxy` host.
- If the proxy applies, the upstream's name may fail to resolve, but must not resolve to a blocked address. The event poller checks this whenever it opens a connection, and for direct connections checks the dialed address.
- Certificate files live in `<data>/upstream-ca`, are named after their content and never change, so a running git keeps the one it started with. Files unused for a week are deleted.
- The proxy's credentials are removed from git's output before it is returned, stored or logged.

### Safe Conflict Handling
- Inbound branch updates require `git merge-base --is-ancestor` (fast-forward only) and commit via `UpdateRefCAS`, returning `ErrUpstreamConflict` (HTTP `409 Conflict`) if local history diverged.
- Inbound tag updates are strictly create-only (`ZeroOID`); pre-existing tags with differing OIDs return `ErrUpstreamConflict` rather than silently overwriting.
- Upstream sync and publish serialize per repository via per-repo locks and report `combine_upstream_sync_runs_total`, `combine_upstream_sync_duration_seconds`, `combine_upstream_publish_total` and `combine_upstream_unpublish_total`.

### Merge Policy
The [merge policy](2026-12-27-merge-policy-design.md) of a repository limits publishing on top of the rules below. With *human only*, a publish to trunk also needs a person. With *upstream only*, nothing is published to the upstream or deleted there. The inbound sync goes on under every policy.

### Force-Publish With a Lease
A feature branch rewritten after it was published (for example to reword commits) cannot be fast-forwarded on GitHub, so a plain publish returns `409 Conflict`. The caller can opt in to replacing it:

- `force_with_lease: "<sha>"` on `POST /api/v1/repos/{repo}/upstream/publish` and the `publish_repo_branch` MCP tool, or `combine repos publish --force-with-lease=<sha>`. The value is the full commit SHA the caller expects the upstream branch to be at. Empty, abbreviated, all-zero and non-SHA values return `400`; there is no plain force.
- Combine pushes with `--force-with-lease=refs/heads/<target>:<sha>`, so GitHub's branch changes only if it is still at that commit. Otherwise the result is `409` and the branch is unchanged. `dry_run` checks the lease without pushing.
- Feature branches need the same permission as a plain publish (`repo:admin` or `pr:write`).
- Trunk is refused with `403` by default. Here trunk means the default branch in Combine or on the upstream, anything matching `upstream_public_branches`, and any branch called `main` or `master`. If the upstream's default branch cannot be determined, every target counts as trunk. A trunk force-publish needs **all** of `allow_trunk_force_push: true`, `allow_trunk_push: true`, a `repo:admin` caller and the exact expected SHA.
- `allow_trunk_force_push` (`--allow-trunk-force-push`) is a per-repository setting that only `repo:admin` can change, through the same import and upstream settings calls as `allow_trunk_push`. GitHub's own branch protection still applies.

Each attempted force-push is recorded in `force_publish_audit`: actor, repository, upstream URL, source and target branch, old SHA, new SHA, start and finish times, and result. The record is written as `pending` before the push, and the push does not happen if that fails. Afterwards the result becomes `pushed`, `rejected` (upstream unchanged) or `error` (upstream state unknown); a record still `pending` means Combine stopped before it could store the outcome. Requests refused before the push are not recorded. Records have no foreign keys, so they outlive the repository, and nothing prunes them. They are read from the database; there is no API for them. The same fields are logged.

### Unpublishing a Feature Branch
When a published PR is replaced, its old branch can be deleted on the upstream without leaving Combine:

- `POST /api/v1/repos/{repo}/upstream/unpublish` with `{"upstream_branch": "<branch>", "expected_sha": "<sha>", "dry_run": false}`, the `unpublish_repo_branch` MCP tool, or `combine repos unpublish <repo> <upstream-branch> --expected-sha=<sha> [--dry-run]`.
- It deletes exactly that one branch on the upstream and never changes any branch in Combine.
- `expected_sha` is required and must be the full commit SHA. Missing, empty, abbreviated, all-zero and non-SHA values return `400`. Combine checks the branch with `ls-remote` and then pushes `:refs/heads/<branch>` with `--force-with-lease=refs/heads/<branch>:<sha>`. If the branch has moved, either check returns `409` and the branch is left as it is.
- Trunk is always refused with `403`, whatever the settings (`allow_trunk_push` and `allow_trunk_force_push` do not apply) and whoever the caller is. Trunk means the same as for force-publish: the default branch in Combine or on the upstream, anything matching `upstream_public_branches`, and `main` and `master`. If the upstream's default branch cannot be determined, every branch counts as trunk. Tags and other `refs/...` names return `400`. A name without `refs/` always means a branch.
- If the upstream has no such branch, the result is `200` with `already_gone: true`, and nothing changes. `dry_run` runs every check and changes nothing.
- It needs the same permission as publishing a feature branch: `repo:admin` or `pr:write`.
- The result's `commit` is the deleted SHA, which the CLI prints, so the branch can be restored by publishing a Combine branch at that commit with `--as <branch>`.
- Each deletion is recorded in `force_publish_audit`, as for force-publish: an empty source branch and new SHA, `old_sha` set to the deleted commit, and the result `deleted`, `rejected` or `error`. Refused, dry-run and already-gone requests are not recorded. The counter is `combine_upstream_unpublish_total{result}`.
- GitHub closes an open pull request when its head branch is deleted. GitHub's documentation describes this for deletion in the web UI ("deleting the branch closes the pull requests"), and a push that deletes the branch has the same effect. GitHub can restore the head branch of a closed PR. Combine makes no pull request calls; a comment such as "Replaced by #30" is posted separately, for example by Flow.

### Creating the Upstream Repository From Combine
A new project's GitHub repository can be created from Combine and tracked in the same step, instead of creating it on GitHub and then importing it:

- `POST /api/v1/repos` with `upstream` set to `OWNER/REPO`, the `create_repo` MCP tool with `upstream`, or `combine repos create <name> --upstream OWNER/REPO`. The tracking fields of import are accepted too: `project_name`, `public_branches` (default `["main"]`), `public_tags`, `sync_mode` (default `manual`), `allow_trunk_push`, `allow_trunk_force_push`, `upstream_events` and `release_workflow` (CLI: `--project`/`--project-name`, `--public-branch`, `--public-tag`, `--sync-mode`, `--allow-trunk-push`, `--allow-trunk-force-push`, `--upstream-events`, `--release-workflow`). Without `upstream`, the tracking fields return `400`, and creation is local-only as before.
- It needs `repo:admin` on the new repository **and** `repo:forge_admin` (`403` otherwise).
- `upstream` must be exactly `OWNER/REPO`: URLs, `.git` suffixes, whitespace and path segments return `400`. The upstream URL becomes `https://github.com/OWNER/REPO.git`.
- Everything is checked before GitHub is called: the Combine name (`409` if it exists in the database or on disk), the upstream URL (host allowlist and SSRF guard), that a token for `OWNER` is readable (`502` otherwise), and the tracking fields.
- Combine then calls `POST /orgs/OWNER/repos` with the owner's token, `private` as given and `auto_init: false`, so the repository is empty and the first branch published to it becomes its default branch. The token needs the organization's *Administration: write* permission. If `OWNER/REPO` already exists the result is `409`, naming the `combine repos import` command to track it; a refused token returns `502`.
- The first sync of the empty repository succeeds with no branches or tags. When the first `public_branches` entry is a branch name, not a pattern, the Combine repository's `HEAD` points at it.
- If a step in Combine fails after GitHub created the repository, the local repository is removed and the error says that `OWNER/REPO` was created on GitHub, was not deleted, and can be tracked with `combine repos import <name> --upstream https://github.com/OWNER/REPO.git`. Combine never deletes repositories on GitHub.
- The result is `201` with `{"repo": ..., "sync": ...}`, as for import.
