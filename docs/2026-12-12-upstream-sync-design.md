# Selective Upstream Sync & Branch Promotion Design (`v0.2.0`)

**Goal:** Use Combine as the primary local multi-agent Git forge and cross-repo scratchpad (`wip/*`, `integ/*`, `feat/*`), keeping Combine's local trunk synced cleanly from upstream GitHub (`GitHub -> Combine`), protecting local trunk from accidental agent divergence, and explicitly promoting only chosen feature branches back to GitHub (`Combine -> GitHub`) for normal PR review and CI.

All settings use generic flags, `COMBINE_*` environment variables, and per-repository API/CLI configuration.

---

## 1. Three-Part Architecture

1. **Inbound Trunk & Tag Sync (`GitHub -> Combine`):**
   - `POST /api/v1/repos/import`, `POST /api/v1/repos/{repo}/sync` (`dry_run`), and optional background `upstream-sync` cron (`--upstream-sync-schedule`, default `disabled`) pull allowlisted upstream branches (`main`/`master`) and newly created release tags (`v*`) into Combine using `UpdateRefCAS` fast-forward and create-only tag writes.
2. **Local Multi-Agent Scratchpad & Trunk Protection (`allow_trunk_push: false` default):**
   - Arbitrary working, integration, and feature branches stay 100% local inside Combine for cross-repo agent testing and local Combine PRs.
   - When `upstream_url` is set and `allow_trunk_push` is `false` (default), Combine rejects both direct agent pushes (`pre-receive`) and local PR merges (`handleMergePullRequest`) targeting allowlisted trunk branches or `HEAD`.
3. **Explicit PR Branch Promotion (`Combine -> GitHub`):**
   - Operators and agents explicitly promote a vetted branch via `POST /api/v1/repos/{repo}/upstream/publish` (`combine repos publish <repo> <branch> [--as <upstream-branch>]` or `publish_repo_branch` MCP tool).
   - Pushes **only** `refs/heads/<branch>:refs/heads/<target>` non-force using server-held credentials; refuses targeting trunk/default branches unless `allow_trunk_push: true` **and** caller holds `repo:admin`.

---

## 2. Data Model & Migrations (`007_upstream_sync.sql`)

SQLite and Postgres extend `repos` with:
- `upstream_url TEXT NOT NULL DEFAULT ''`
- `upstream_public_branches TEXT NOT NULL DEFAULT '[]'`
- `upstream_public_tags TEXT NOT NULL DEFAULT '[]'`
- `upstream_sync_mode TEXT NOT NULL DEFAULT 'off'` (`"off"` | `"manual"` | `"auto"`)
- `upstream_allow_trunk_push BOOLEAN NOT NULL DEFAULT 0 / FALSE`
- `upstream_last_sync_at`, `upstream_last_sync_status`, `upstream_last_sync_error`

---

## 3. Safeguards

### Wildcard Guard (Branches & Tags)
Every pattern in `upstream_public_branches` and `upstream_public_tags` requires a non-empty literal prefix before any glob metacharacter (`*`, `?`, `[`, `{`). Bare `*`, `**`, `*/*`, `?foo`, and `[a-z]*` are rejected; `main`, `master`, `v*`, and `release/*` are accepted.

### Credential-Host Pinning & SSRF Guard
- Configured via `--upstream-allowed-hosts` (`COMBINE_UPSTREAM_ALLOWED_HOSTS`, default `["github.com"]`) and `--upstream-allow-private` (`COMBINE_UPSTREAM_ALLOW_PRIVATE`, default `false`).
- `ValidateUpstreamURL` accepts `https://`, `ssh://`, or `git@host:path` (rejecting `file://`, `http://`, and inline HTTPS userinfo), verifies lowercase `host` is in `allowed_hosts`, and when `allow_private` is `false` resolves host IPs and rejects loopback, link-local, RFC1918, IPv6 ULA, CGNAT (`100.64.0.0/10`), multicast, and unspecified addresses.
- Server credentials (`--upstream-token-file` / `COMBINE_UPSTREAM_TOKEN_FILE` / `COMBINE_UPSTREAM_TOKEN`, re-read dynamically per sync/publish) are injected exclusively via process env (`GIT_CONFIG_COUNT`, `http.https://<host>/.extraHeader`) when `scheme == "https"` and `host` matches `--upstream-allowed-hosts` — never written to `.git/config` or `argv`. Optional `--upstream-ca-cert` sets `GIT_SSL_CAINFO`.
- Multi-org tokens: `--upstream-token-file` also accepts comma-separated `OWNER=PATH` entries (e.g. `Work-Fort=/run/secrets/gh-work-fort,Kazatronics=/run/secrets/gh-kazatronics,KazW=/run/secrets/gh-kazw,VoidableUI=/run/secrets/gh-voidableui`) alongside an optional bare default `PATH`. The owner is the first path segment of the upstream URL, matched case-insensitively; the selected file is re-read on every sync/publish, so `secret-sync` rotations apply without restart. A mapped owner whose file is unreadable fails the operation rather than falling back to another org's token.

### Safe Conflict Handling
- Inbound branch updates require `git merge-base --is-ancestor` (fast-forward only) and commit via `UpdateRefCAS`, returning `ErrUpstreamConflict` (HTTP `409 Conflict`) if local history diverged.
- Inbound tag updates are strictly create-only (`ZeroOID`); pre-existing tags with differing OIDs return `ErrUpstreamConflict` rather than silently overwriting.
- Upstream sync and publish serialize per repository via per-repo locks and report `combine_upstream_sync_runs_total`, `combine_upstream_sync_duration_seconds`, and `combine_upstream_publish_total`.
