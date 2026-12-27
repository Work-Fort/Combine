# Database Settings Design

**Goal:** operational daemon settings live in the database and change without a restart. Flags, environment variables and the config file keep only what the daemon needs to start, to identify itself and its callers, and to limit where it sends secrets.

## Managed settings

| Key | Default | Accepted values |
|---|---|---|
| `git_maintenance_schedule` | `@every 1h` | schedule |
| `git_maintenance_workers` | `2` | 1 to 64 |
| `upstream_sync_schedule` | `@every 10m` | schedule |
| `mirror_pull_schedule` | `@every 10m` | schedule |
| `git_ref_format` | `reftable` | `reftable`, `files` |
| `upstream_events_poll_interval` | `1m0s` | `0` (off) or at least `10s` |
| `upstream_events_retention_days` | `30` | 0 (forever) to 36500 |
| `hive_sync_interval` | `30s` | `5s` to `15m` |
| `hive_team_stale_after` | `24h0m0s` | `1h` to `168h` |
| `ci_max_reruns` | `2` | 0 (no re-runs) to 10 (see `2026-12-16-forge-ci.md`) |
| `import_max_size` | `5GiB` | size on the disk of one import in the background |
| `import_max_duration` | `1h0m0s` | `1m` to `24h` |
| `import_max_concurrent` | `4` | 1 to 64 |
| `forge_drift_schedule` | `@every 1h` | schedule |
| `forge_publish_identity` | empty | comma-separated `[owner=]type:id` (see `2026-12-16-forge-port-design.md`) |
| `upstream_token_files` | empty | comma-separated `OWNER=PATH`, and at most one bare default `PATH`; absolute paths inside `upstream.token_dir` |

A schedule is a five-field cron expression, a descriptor such as `@daily`, `@every <duration>` of at least one minute, or `disabled` (`off` is accepted too). A `CRON_TZ=<zone> ` prefix is allowed. Schedules that can never run, such as 31 February, are rejected.

## Where a value comes from

1. `database`
2. `flag`
3. `environment`
4. `config_file`
5. `default`

Every response names the source. Nothing changes on upgrade: the five job and Git settings get no row until an administrator sets one, so existing flags and environment variables still apply, including values outside the bounds above. At startup the daemon warns about each one and says whether the database overrides it. These flags are deprecated, not removed.

`upstream_token_files` has no startup option. Its flag, `--upstream-token-file`, was imported into the database once, recorded in the audit as `startup-import`, and has been removed. The row holds paths, never tokens. If it is invalid, operations that need a token fail.

Paths must be inside `upstream.token_dir` (`--upstream-token-dir`, `COMBINE_UPSTREAM_TOKEN_DIR`; default `secrets` in the data path), also after following symlinks. Saving any other path is refused. A stored one is not used: operations for that owner fail and log an error, without falling back to the default token, and other owners are not affected.

The four event and Hive settings never had flags. Migrations `010` and `013` gave them rows, so their source is `database` even if nobody has changed them.

A value can be changed but not removed from the database, so there is no way back to a flag once a setting is saved.

If someone writes an invalid value straight into the table, the API reports it with an `error`. Job and Git settings then use the startup value or default and log an error. The event poller pauses and the Hive sync uses its default or nearest bound, as before.

## Interface

All of it needs `policy:admin` (super admins have it). As with the policy API, nobody has access while no policy is active.

| REST | CLI | MCP |
|---|---|---|
| `GET /api/v1/settings` | `combine settings list` | `list_settings` |
| `GET /api/v1/settings/{key}` | `combine settings get <key>` | |
| `PUT /api/v1/settings/{key}` with `{"value": "..."}` | `combine settings set <key> <value>` | `update_setting` |
| `GET /api/v1/settings/changes` | `combine settings changes` | `list_setting_changes` |

The bodies are the Proto types in `workfort/combine/v1/settings.proto`: the lists are `{"settings": [...]}` and `{"changes": [...]}`, and each setting has a `value_type` and, for a choice, its `allowed_values`. Values are always strings. An empty one is a value; a missing or `null` one is refused.

A refused call answers `ApiError` with a `code`: `invalid_request` or `invalid_setting` (`400`, nothing is saved), `forbidden` (`403`), `setting_not_found` (`404`) or `internal` (`500`).

`combine admin upstream-events` and `combine admin team-sync` still work on the server host and go through the same validation and audit, recorded as `offline-admin`.

## Audit

`014_setting_changes.sql` adds `setting_changes`: setting, old and new value, actor id and name, authentication method and time. The record commits in the same transaction as the change. The API returns the latest 500.

## Applying changes

`settings.Service` validates, saves and then calls its listeners before `PUT` returns:

- **Cron jobs:** a job whose schedule changed gets a new entry, then loses the old one. Other jobs keep their timing. A sweep that is already running finishes.
- **Maintenance workers:** read at the start of each sweep. A running sweep keeps its worker count.
- **Event poller and Hive sync:** woken up. A shorter Hive interval applies to the current wait.
- **Ref format:** read when a repository is created or imported. Existing repositories are not converted; use `combine admin migrate-refs`.

The daemon also compares the table with what it last applied every 5 seconds. This catches changes made by `combine admin` and by other daemons on the same database.

## Review of the remaining configuration

| Setting | Decision | Reason |
|---|---|---|
| `jobs.maintenance`, `jobs.maintenance_workers`, `jobs.upstream_sync`, `git.ref_format` | Move | Operational, as requested |
| `jobs.mirror_pull` | Move | Operational, same kind as the other schedules |
| `upstream.token_file` | Move | The list of GitHub orgs changes while Combine runs; the token files themselves stay on disk |
| `data_path`, `db.*` | Static | Needed to reach the database |
| `ssh.enabled`, `ssh.listen_addr`, `http.enabled`, `http.listen_addr`, `stats.*`, `mtls.addr` | Static | Listeners, opened at startup |
| `ssh.public_url`, `http.public_url` | Static | Tied to the listeners and to the server's identity |
| `ssh.max_timeout`, `ssh.idle_timeout` | Static | Fixed when the SSH listener is created; they protect it from idle connections |
| `name` | Static | Server identity |
| `ssh.key_path`, `ssh.client_key_path`, `http.tls_*`, `mtls.cert`, `mtls.key` | Static | Secret and certificate paths |
| `oidc.*`, `mtls.client_ca`, `mtls.san_suffix`, `ssh.user_ca` | Static | Decide who callers are |
| `hive.url`, `hive.cert`, `hive.key`, `hive.ca_cert` | Static | Source of team grants, and certificate paths |
| `upstream.allowed_hosts`, `upstream.allow_private`, `upstream.ca_cert`, `upstream.github_api_url` | Static | Limit where GitHub tokens are sent; an administrator at runtime must not widen them |
| `upstream.token_dir` | Static | Limits which files can be sent as a GitHub token; an administrator at runtime must not widen it |
| `bootstrap_super_admin`, `bootstrap_admins`, `initial_admin_keys` | Static | The operator can always recover access |
| `allow_keyless`, `anon_access` | Static | Decide who gets in without an account; see below |
| `policy_file` | Static | Deprecated fallback, already replaced by the database policy |
| `http.cors.*` | Static | Browser security boundary |
| `lfs.enabled`, `lfs.ssh_enabled` | Static | Decide which protocols are exposed |
| `log.*` | Static | Needed before the database opens |
| `testrun` | Static | Tests only |

## Anonymous and keyless access

`allow_keyless` and `anon_access` have rows in the same table but control access. They are startup settings, and this API, the CLI and MCP neither show nor change them. Changing them at runtime would need a new decision.

| Flag | Environment | Config file | Values | Default |
|---|---|---|---|---|
| `--allow-keyless` | `COMBINE_ALLOW_KEYLESS` | `allow_keyless` | `true`, `false` | `true` |
| `--anon-access` | `COMBINE_ANON_ACCESS` | `anon_access` | `no-access`, `read-only`, `read-write`, `admin-access` | `read-only` |

The order is the opposite of the managed settings:

1. flag, environment or config file
2. the existing database row, so that an upgrade changes nobody's access
3. the default, if there is no row

- **Invalid values:** any other startup value, even an empty one, stops the process. So does an unusable row when the daemon starts without a startup value. If a row becomes unusable while the daemon runs, access is denied.
- **Logs:** at startup the daemon logs each value and its source. It warns if a value other than the default comes from the database, and if a startup value overrides a different row.
- **Processes:** the daemon passes explicit values to Git hooks in their environment. Without one, every process reads the row each time, as before. `combine admin` does not see the daemon's flags, only the environment and config file; none of its commands checks these settings today.
- **Rows:** nothing writes them any more. They stay because they hold the values to preserve.
