# Remaining Work

Concise tracker for active Combine engineering slices. Configuration stays generic (CLI flags, `COMBINE_*` env vars, config YAML, and `--policy-file`).

## Done

- **Housekeeping & Multi-Arch Release CI:** Migrated to `mkws` workspace layout, updated `Dockerfile` (`golang:1.26-alpine` multi-arch + `git-lfs`), and configured automated semver tagging + `linux/amd64`/`linux/arm64` binary & GHCR releases.
- **Slice 1 — Headless `/ui/health` Manifest:** Aligned `GET /ui/health` to return HTTP `267` with the standard `HealthManifest` (`name`, `label`, `route`, `display`, `setup_mode`, `admin_only`, `ws_paths`) and verified `GET /v1/health`.
- **Slice 2a — Generic OIDC Authentication:** Replaced `Passport/go/service-auth` with `coreos/go-oidc/v3` + `go-jose/v4` (`--oidc-issuer`, `--oidc-client-id`, `--oidc-audiences`, `--oidc-groups-claim`, `--oidc-ca-cert`, `--jwks-cache-file`), resolving `preferred_username` -> `sub`, and updated `mcp-bridge` to use `--token-file` / `COMBINE_TOKEN_FILE` / `COMBINE_TOKEN`.
- **Slice 2b — Dedicated TLS 1.3 mTLS, Scoped Keys & SSH Mapping:** Added dedicated `--mtls-*` TLS 1.3 listener (`GetConfigForClient` + dynamic multi-root CA reload on both mTLS and OIDC HTTP client), `cbk_` scoped API keys (SHA-256 hashed at rest, `/api/v1/user/tokens`, `combine admin token`, Git HTTP Basic/Bearer auth, `--credentials-file` / mTLS in `mcp-bridge`), and `--ssh-user-ca` OpenSSH user certificate principal mapping + PQ KEX (`mlkem768x25519-sha256`) / P-384 SSH tests.
- **Slice 2c — Hot-Reloaded HuJSON Policy Engine:** Added `--policy-file` (`internal/infra/policy` parsing `"groups"` + `"combine"` with `hujson.Standardize` + `DisallowUnknownFields()`, `fsnotify` parent-dir watch + `SIGHUP`), default-deny enforcement across REST/Git/SSH/`pre-receive` + `cbk_` scope narrowing, and `combine policy check <policy-file> [tests-file]`.

## Remaining

- **Slice 3a — CAS Ref Updates & Reftable Storage:** Use compare-and-swap `git update-ref <ref> <new> <old>` in `internal/infra/git/merge.go` (returning `409` on race) and initialize bare repos with `--ref-format=reftable` (+ migration helper).
- **Slice 3b — High-Throughput Git Serve Config:** Disable inline GC (`receive.autogc=false`, `gc.auto=0`) and enable `pack.allowPackReuse=multi`, `core.commitGraph=true`, `core.multiPackIndex=true`, and bitmaps.
- **Slice 3c — Background `git maintenance` Job:** Add decoupled cron job in `internal/infra/jobs/` (`commit-graph`, `incremental-repack`, `multi-pack-index --bitmap`, reftable compaction) with Prometheus metrics.
- **Slice 4 — Bash-First CLI & Embedded Skills:** Add self-documenting `combine` CLI subcommands (`repos`, `issues`, `prs`, `reviews`, `skills`) alongside `mcp-bridge`.
