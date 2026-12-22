# OIDC, mTLS, and HuJSON Policy Integration Design

**Goal:** Replace Passport (`Work-Fort/Passport/go/service-auth`) with generic OpenID Connect (OIDC) for people and UI callers, a dedicated TLS 1.3 mutual-TLS (mTLS) listener plus `cbk_` scoped API keys and SSH identity mapping for agents and services, and a hot-reloaded HuJSON policy file for fine-grained RBAC.

All deployment-specific values (OIDC issuer, CA bundles, SAN suffix, policy file path, SSH user CA) are configurable via CLI flags, `COMBINE_*` environment variables, or config YAML.

---

## 1. Authentication

### People / UI — OIDC Bearer JWT (Main Listener, `:23232`)
- Configured via `--oidc-issuer`, `--oidc-client-id`, `--oidc-audiences`, `--oidc-groups-claim` (default `"groups"`), `--oidc-ca-cert`, and `--jwks-cache-file` (`COMBINE_OIDC_*` / `COMBINE_JWKS_CACHE_FILE`).
- Uses `coreos/go-oidc/v3` + `go-jose/v4` with disk-cached discovery metadata and JWKS (`0600`), allowing Combine to validate tokens even when the IdP is temporarily unreachable.
- The identity's ID is `sub` and its username is `preferred_username`. A token without `preferred_username` keeps the stored username, or uses `sub` if there is none. Usernames cannot stand for another identity, and super admins are matched by `sub` only: see `combine skills show combine-auth`.
- Coarse groups from the configured `groups` claim are attached to the request `auth.Identity` (`AuthMethod: "oidc"`), while the caller is auto-provisioned in Combine's `identities` store.

### Agents & Services — Dedicated TLS 1.3 mTLS Listener (`--mtls-addr`, e.g. `:23234`)
- Configured via `--mtls-addr`, `--mtls-cert`, `--mtls-key`, `--mtls-client-ca`, and `--mtls-san-suffix`.
- Separate listener from the OIDC endpoint so browsers are never prompted for client certificates and agent client CAs remain isolated.
- `MTLSReloader` dynamically reloads server cert/key and client CA bundle on disk changes via `GetConfigForClient`.
- `ExtractMTLSIdentity` verifies the client certificate chain and extracts the single-label DNS SAN under `--mtls-san-suffix` (falling back to `Subject.CommonName` if `--mtls-san-suffix` is empty).

### Scoped API Keys (`cbk_`) & Zero-Argv CLI Auth
- Scoped API keys use the `cbk_` prefix, are stored SHA-256 hashed at rest (`api_keys` table with identity + optional scopes/expiry), and are accepted via `Authorization: Bearer cbk_...` and Git HTTP Basic password for non-mTLS callers.
- `combine` CLI commands and `combine mcp-bridge` read tokens from `--credentials-file`, `--token-file`, or `COMBINE_TOKEN` / `COMBINE_TOKEN_FILE` environment variables — never via raw secret CLI flags in `argv`.

### SSH Identity Mapping (`:23231`)
- Optional `--ssh-user-ca` verifies OpenSSH user certificates (`ssh.CertChecker`) and maps the first valid principal to the canonical identity username, alongside existing registered DB SSH public keys and `initial_admin_keys`.

### Public Endpoints
`/v1/health` and `/ui/health` bypass authentication middleware on both HTTP and mTLS listeners.

---

## 2. Authorization (`permissions.hujson`)

- **Shared Policy File (`--policy-file`):**
  - Unknown top-level keys (e.g. `"hive"`, `"channels"`, `"acls"`, `"nexus"` for sibling services) are ignored, while `"groups"` and `"combine"` are strictly validated (`DisallowUnknownFields()`).
  - `"groups"` maps group names to member lists (used for mTLS, `cbk_`, and SSH principals, and merged with OIDC token `groups`).
  - `"combine"` holds ordered rules:
    ```hujson
    {
      "groups": {
        "admin": ["alice"],
        "agent-build": ["agent-alpha-claude"],
      },
      "combine": [
        {"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
        {"repo": "workfort/*", "principals": ["group:agent-build"], "capabilities": ["repo:read", "repo:write", "pr:read", "pr:write", "issue:read", "issue:write"], "branches": ["agent/*", "feat/*", "fix/*"]},
      ],
    }
    ```
  - Capabilities: `repo:read`, `repo:write`, `repo:admin`, `pr:read`, `pr:write`, `pr:merge`, `issue:read`, `issue:write`, `webhook:admin`, `key:manage`, `repo:forge_admin` (admin-only by default: `"*"` grants it only in rules for every repository and branch; see `2026-12-16-forge-port-design.md`), `bundle:upload` (web bundles; granted like `repo:forge_admin`, and `repo` matches `bundle:<project ID>/<app ID>`), `bundle:read` (files and manifests of web bundles, for Pylon; granted like `bundle:upload`), `bundle:promote` (which build of a web bundle is live on a channel, for Flow; granted like `bundle:upload`), `bundle:act-for-user` (acting on behalf of a user it names, such as reading web bundles; for Pylon alone, in rules for every repository, and never granted by `"*"`), and `"*"`.
  - Optional `branches` glob slice constrains write/merge refs (`refs/heads/<branch>`); omitted or empty matches all branches.
  - Default deny when `--policy-file` is set; enforced across REST `/api/v1/*`, Git HTTP, Git SSH, and MCP bridge.
  - Hot-reloaded via `fsnotify` on the parent directory (handling atomic renames with SHA-256 `lastHash` deduplication) and `SIGHUP`.
  - Validated offline via `combine policy check <policy-file> [tests-file]`, resolving `"groups"` by `"username"` (or `"subject"`).
- **Fallback Mode:** When `--policy-file` is unset, existing DB owner/collaborator/admin access rules remain active.

---

## 3. Bounded Delivery Slices

- **Slice 2a:** Add `internal/infra/auth` OIDC provider (`coreos/go-oidc/v3`, `go-jose/v4`), wire `--oidc-*` / `--jwks-cache-file`, remove `Passport/go/service-auth`, update `mcpbridge` (`--token-file` / `COMBINE_TOKEN`) and E2E OIDC stub.
- **Slice 2b:** Add dedicated TLS 1.3 `--mtls-*` listener, `cbk_` scoped API keys, and `--ssh-user-ca` SSH principal mapping.
- **Slice 2c:** Add `internal/infra/policy` HuJSON parser/reloader/evaluator, enforcement across REST/Git/SSH, and `combine policy check`.
