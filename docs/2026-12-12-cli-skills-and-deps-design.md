# Bash-First CLI, Embedded Skills, and Dependency Audit

**Goal:** Give agents and human operators a self-documenting Bash-first CLI (`combine repos|issues|prs|reviews`) plus embedded `combine skills` alongside the existing `combine mcp-bridge` stdio server, sharing a single authenticated HTTP/mTLS client and completing the post-Slice-2 `go.mod` cleanup.

All CLI and server configuration uses generic flags, `COMBINE_*` environment variables, and credentials/token files (zero secrets in `argv`).

---

## 1. Shared API Client (`internal/infra/apiclient`) & `mcp-bridge` Alignment

- Extracted common REST client construction into `internal/infra/apiclient`:
  - Shared flags: `--server-url`, `--credentials-file`, `--token-file`, `--client-cert`, `--client-key`, `--ca-cert` (fallback env vars: `COMBINE_SERVER_URL`, `COMBINE_CREDENTIALS_FILE`, `COMBINE_TOKEN_FILE`, `COMBINE_TOKEN`, `COMBINE_CLIENT_CERT`, `COMBINE_CLIENT_KEY`, `COMBINE_CA_CERT`).
  - Zero raw `--token` flag in `argv`.
  - When `--client-cert` / `--client-key` are configured, connects over TLS 1.3 mTLS (`auth.NewMTLSHTTPClient`); otherwise reads a `cbk_` key or OIDC Bearer JWT from `--credentials-file`, `--token-file`, or `COMBINE_TOKEN`.
  - Provides `Do` (raw response bytes + HTTP status) and `DoJSON` (extracts structured `*APIError` on status `>= 400`).
- Updated `cmd/mcpbridge/` to share `internal/infra/apiclient` and aligned PR/review JSON field names (`source_branch`, `target_branch`, `merge_method`, `state`) with Combine's HTTP API handlers while keeping legacy MCP parameter aliases accepted.

---

## 2. Bash-First CLI (`cmd/cli`)

- Added top-level Cobra resource commands registered on `combine`:
  - `combine repos` (`list`, `get`, `create`, `update`, `delete`)
  - `combine issues` (`list`, `get`, `create`, `update`, `comments`, `comment`)
  - `combine prs` (`list`, `get`, `create`, `update`, `merge`, `diff`, `commits`, `files`)
  - `combine reviews` (`list`, `submit`)
- Supports `--json` for machine-readable output (defaulting to concise `tabwriter` summaries / raw diffs) and `--body-file -` for streaming Markdown from `stdin`.
- Path helpers escape each `/` segment independently so nested repository names (e.g. `org/repo`) map cleanly to `/api/v1/repos/{repo:.+}`.

---

## 3. Embedded Agent Skills (`cmd/skills`)

- Added `combine skills list` and `combine skills show <name>` backed by `//go:embed content/*.md`:
  - `combine-cli`: Bash-first CLI discovery, output modes, and file/env/mTLS auth patterns.
  - `combine-prs`: Branch/PR workflow, inline reviews, and compare-and-swap `409 Conflict` merge handling.
  - `combine-auth`: OIDC, TLS 1.3 mTLS, `cbk_` scoped keys, SSH CA principals, and `--policy-file` / `combine policy check`.

---

## 4. Post-Slice-2 `go.mod` Dependency Audit

- **Removed:**
  - `github.com/go-jose/go-jose/v3`: migrated `internal/infra/jwk` to `github.com/go-jose/go-jose/v4` (already used by `internal/infra/auth`), removing the duplicate major version from `go.mod`.
- **Retained (verified direct/required usage):**
  - `github.com/charmbracelet/ssh`: required directly by `charm.land/wish/v2` SSH server handlers and middleware signatures.
  - `github.com/charmbracelet/keygen`: generates Ed25519 SSH host/client keypairs in `internal/config` and `internal/infra/ssh`.
  - `github.com/charmbracelet/git-lfs-transfer`: provides the SSH LFS transfer protocol handler in `internal/infra/gitutil`.
  - `github.com/charmbracelet/x/ansi`: provides ANSI escape stripping in `internal/infra/utils.Sanitize`.
