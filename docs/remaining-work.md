# Remaining Work

Concise tracker for active Combine engineering slices. Configuration stays generic (CLI flags, `COMBINE_*` env vars, config YAML, and `--policy-file`).

## Done

- **Housekeeping & Multi-Arch Release CI:** Migrated to `mkws` workspace layout, updated `Dockerfile` (`golang:1.26-alpine` multi-arch + `git-lfs`), and configured automated semver tagging + `linux/amd64`/`linux/arm64` binary & GHCR releases.
- **Slice 1 — Headless `/ui/health` Manifest:** Aligned `GET /ui/health` to return HTTP `267` with the standard `HealthManifest` (`name`, `label`, `route`, `display`, `setup_mode`, `admin_only`, `ws_paths`) and verified `GET /v1/health`.
- **Slice 2a — Generic OIDC Authentication:** Replaced `Passport/go/service-auth` with `coreos/go-oidc/v3` + `go-jose/v4` (`--oidc-issuer`, `--oidc-client-id`, `--oidc-audiences`, `--oidc-groups-claim`, `--oidc-ca-cert`, `--jwks-cache-file`), resolving `preferred_username` -> `sub`, and updated `mcp-bridge` to use `--token-file` / `COMBINE_TOKEN_FILE` / `COMBINE_TOKEN`.
- **Slice 2b — Dedicated TLS 1.3 mTLS, Scoped Keys & SSH Mapping:** Added dedicated `--mtls-*` TLS 1.3 listener (`GetConfigForClient` + dynamic multi-root CA reload on both mTLS and OIDC HTTP client), `cbk_` scoped API keys (SHA-256 hashed at rest, `/api/v1/user/tokens`, `combine admin token`, Git HTTP Basic/Bearer auth, `--credentials-file` / mTLS in `mcp-bridge`), and `--ssh-user-ca` OpenSSH user certificate principal mapping + PQ KEX (`mlkem768x25519-sha256`) / P-384 SSH tests.
- **Slice 2c — Hot-Reloaded HuJSON Policy Engine:** Added `--policy-file` (`internal/infra/policy` parsing `"groups"` + `"combine"` with `hujson.Standardize` + `DisallowUnknownFields()`, `fsnotify` parent-dir watch + `SIGHUP`), default-deny enforcement across REST/Git/SSH/`pre-receive` + `cbk_` scope narrowing, and `combine policy check <policy-file> [tests-file]`.
- **Slice 3a — CAS Ref Updates & Reftable Storage:** Added atomic `git update-ref <ref> <new> <old>` (`ErrRefConflict` -> HTTP `409 Conflict`) in `internal/infra/git/merge.go`, `--git-ref-format` (`reftable` default, `files` option) across repo init and import, and `combine admin migrate-refs [--repo|--all]`.
- **Slice 3b — High-Throughput Git Serve Config:** Disabled inline GC (`receive.autogc=false`, `gc.auto=0`, `maintenance.auto=false`) and enabled `pack.allowPackReuse=multi`, `core.commitGraph=true`, `core.multiPackIndex=true`, and bitmaps across Git service invocations and local repo config.
- **Slice 3c — Background `git maintenance` Job & Metrics:** Added decoupled cron job (`"git-maintenance"`, `--git-maintenance-schedule`, `--git-maintenance-workers`) running incremental `commit-graph`, `loose-objects`, `incremental-repack`, `pack-refs`, and `multi-pack-index write --bitmap` with overlap guard and `combine_git_maintenance_*` Prometheus metrics.
- **Slice 4 — Bash-First CLI, Embedded Skills & Dependency Audit:** Added shared `internal/infra/apiclient` (mTLS, `--credentials-file`, `--token-file`, `COMBINE_TOKEN` — zero raw `--token` flags), Bash-first `combine repos|issues|prs|reviews` commands, embedded `combine skills list|show`, aligned `mcp-bridge` PR/review payloads, and migrated `internal/infra/jwk` from `go-jose/v3` to `go-jose/v4`.
- **Slice 5 (`v0.2.0`) — Selective Upstream Sync & Branch Promotion:** Added `007_upstream_sync.sql` (SQLite + Postgres), `POST /api/v1/repos/import`, inbound trunk/tag sync (`POST /api/v1/repos/{repo}/sync` + optional `--upstream-sync-schedule`), local trunk protection (`allow_trunk_push: false` default across `pre-receive` and PR merge), explicit single-branch promotion (`POST /api/v1/repos/{repo}/upstream/publish` + `combine repos publish` + `publish_repo_branch` MCP tool), `--upstream-allowed-hosts` + private/CGNAT SSRF guard, and empty-prefix wildcard rejection on branches and tags.

## Remaining

- None planned; optional future Scope federated web UI remote.
