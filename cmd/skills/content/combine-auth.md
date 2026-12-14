---
name: combine-auth
description: Authentication (OIDC, TLS 1.3 mTLS, cbk_ scoped keys, SSH user CA) and database-backed authorization policy.
---

# Combine Authentication & Policy Validation

## Authentication Methods

- **People / UI (`--oidc-*`):** OIDC Bearer JWTs validated on the main HTTP listener with disk-cached discovery & JWKS (`--jwks-cache-file`). Identity resolves `preferred_username` -> `sub`.
- **Agents & Services (`--mtls-*`):** Dedicated TLS 1.3 mTLS listener (`GetConfigForClient` + `SIGHUP` CA bundle reload). Identity extracts a single-label DNS SAN under `--mtls-san-suffix` (or `Subject.CommonName`).
- **Scoped API Keys (`cbk_`):** Generated via `POST /api/v1/user/tokens` or `combine admin token create --username <user> --name <label> --scopes repo:read,repo:write`, stored SHA-256 hashed at rest.
- **Git over SSH (`--ssh-user-ca`):** Validates OpenSSH user certificates against hot-reloaded CA public keys alongside registered SSH public keys.

## Authorization Policy

Combine enforces default-deny rules from `"groups"` and `"combine"` across REST, Git HTTP, Git SSH, `pre-receive`, and `cbk_` scope narrowing. The policy is stored in the database as numbered revisions and changes take effect without a restart.

Which policy is active, in order:

1. The latest database revision.
2. `--policy-file` (deprecated), only while the database has no revision.
3. Default deny with only the bootstrap admins, when `--bootstrap-admin` is set.
4. No policy: legacy collaborator checks. The policy API stays closed.

`--bootstrap-admin` / `COMBINE_BOOTSTRAP_ADMINS` (comma-separated usernames or subjects) always hold every capability.

## Admin Tiers

| Capability | May do |
|---|---|
| `policy:read` | View the policy and revisions; dry-run checks |
| `policy:onboard` | Edit ordinary groups and non-privileged rules |
| `policy:admin` | Everything, including import and rollback |

`policy:*` capabilities only work in rules with `"repo": "*"` and no `branches`.

A group is protected if it is `admin` or a rule grants it `*`, `policy:admin`, or `policy:onboard`. `policy:onboard` callers get `403` if they try to change a protected group, any membership of themselves, a bootstrap admin or a protected group's member, or any rule that grants `*` or `policy:*`, names one of those principals or groups, names `"*"`, or names a group the caller is in.

## Managing Policy

These take the usual client flags (`--server`, `--token-file`, ...; see `combine-cli`).

```sh
combine policy import /path/to/permissions.hujson   # policy:admin, replaces everything
combine policy export
combine policy revisions
combine policy rollback 3                           # policy:admin

# Group and rule edits need a database policy to exist.
combine policy groups create bots
combine policy groups add-member bots new-agent
combine policy rules add rule.json                  # {"repo":..,"principals":[..],"capabilities":[..]}
combine policy rules list                           # shows indexes and the revision
combine policy rules delete 2 --expected-revision 7

combine policy check-live --username new-agent --capability repo:write --repo work/app --branch feat/x
```

On the server host, `combine admin policy import <file>` writes the database directly, for first-time setup or recovery.

## Offline Validation

```sh
combine policy check /path/to/permissions.hujson
combine policy check /path/to/permissions.hujson /path/to/policy-tests.json
```
