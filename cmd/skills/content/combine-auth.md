---
name: combine-auth
description: Authentication (OIDC, TLS 1.3 mTLS, cbk_ scoped keys, SSH user CA) and HuJSON policy checks.
---

# Combine Authentication & Policy Validation

## Authentication Methods

- **People / UI (`--oidc-*`):** OIDC Bearer JWTs validated on the main HTTP listener with disk-cached discovery & JWKS (`--jwks-cache-file`). Identity resolves `preferred_username` -> `sub`.
- **Agents & Services (`--mtls-*`):** Dedicated TLS 1.3 mTLS listener (`GetConfigForClient` + `SIGHUP` CA bundle reload). Identity extracts a single-label DNS SAN under `--mtls-san-suffix` (or `Subject.CommonName`).
- **Scoped API Keys (`cbk_`):** Generated via `POST /api/v1/user/tokens` or `combine admin token create --username <user> --name <label> --scopes repo:read,repo:write`, stored SHA-256 hashed at rest.
- **Git over SSH (`--ssh-user-ca`):** Validates OpenSSH user certificates against hot-reloaded CA public keys alongside registered SSH public keys.

## Policy Evaluation (`--policy-file`)

When `--policy-file` points to a HuJSON permissions file, Combine enforces default-deny rules from `"groups"` and `"combine"` across REST, Git HTTP, Git SSH, `pre-receive`, and `cbk_` scope narrowing. Unknown sibling top-level keys are ignored.

Validate policy rules and test fixtures offline before rollout:

```sh
combine policy check /path/to/permissions.hujson
combine policy check /path/to/permissions.hujson /path/to/policy-tests.json
```
