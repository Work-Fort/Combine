---
name: combine-auth
description: Authentication (OIDC, TLS 1.3 mTLS, cbk_ scoped keys, SSH user CA) and database-backed authorization policy.
---

# Combine Authentication & Policy Validation

## Authentication Methods

- **People / UI (`--oidc-*`):** OIDC Bearer JWTs validated on the main HTTP listener with disk-cached discovery & JWKS (`--jwks-cache-file`). `--oidc-jwks-url` / `COMBINE_OIDC_JWKS_URL` fetches the keys from that URL without contacting the issuer; tokens must still match `--oidc-issuer` exactly, and the audience. The caller's ID is `sub` and their username is `preferred_username`; see [Usernames](#usernames). A token without `preferred_username` keeps the stored username.
- **Agents & Services (`--mtls-*`):** Dedicated TLS 1.3 mTLS listener (`GetConfigForClient` + `SIGHUP` CA bundle reload). Identity extracts a single-label DNS SAN under `--mtls-san-suffix` (or `Subject.CommonName`).
  - **Expiry:** a connection ends when the client certificate that opened it expires, with every request and stream on it, long clones included. Open a new one with the renewed certificate.
  - **Links (`--mtls-public-url` / `COMBINE_MTLS_PUBLIC_URL` / `mtls.public_url`):** links in responses to mTLS requests, such as Git LFS transfer links, use this URL first, then a matching `--http-internal-urls` entry, then `--http-public-url`. Falling back to the public URL logs one warning naming `mtls.public_url`. The `Host` header never becomes part of a link.
  - **Git LFS over mTLS:** `git-lfs` ignores `GIT_SSL_CERT`, `GIT_SSL_KEY` and `GIT_SSL_CAINFO` (and they override Git's own settings), so set the client certificate per URL in Git config instead; see the example below.
- **Scoped API Keys (`cbk_`):** Generated via `POST /api/v1/user/tokens` or `combine admin token create --username <user> --name <label> --scopes repo:read,repo:write`, stored SHA-256 hashed at rest. Admins manage the keys of agents through `/api/v1/api-keys`; see below.
- **Git over SSH (`--ssh-user-ca`):** Validates OpenSSH user certificates against hot-reloaded CA public keys alongside registered SSH public keys.

### Git and Git LFS over mTLS

Unset `GIT_SSL_CERT`, `GIT_SSL_KEY` and `GIT_SSL_CAINFO`, and configure the certificate for the mTLS URL, so that Git and `git-lfs` both present it:

```sh
MTLS_URL=https://combine.example.invalid:23234
git config --global http.$MTLS_URL/.sslCert   /path/to/client.crt
git config --global http.$MTLS_URL/.sslKey    /path/to/client.key
git config --global http.$MTLS_URL/.sslCAInfo /path/to/ca-bundle.pem
git clone $MTLS_URL/org/repo.git
```

## Admin API for Agents' Keys

Flow uses this API to give each local worker its own `cbk_` key. Every call needs `policy:admin` or `agent-key:manage`, with any credential, including a `cbk_` key scoped to one of them. `key:manage` is not enough, and without an active policy every call gets `403`.

| Call | Result |
|---|---|
| `POST /api/v1/api-keys` with `name`, `principal`, `scopes` and optional `expires_at` (RFC 3339) | `201` with the key's details and the plaintext `key`, which is never shown again |
| `GET /api/v1/api-keys?principal=<name>` | `200` with an array, `[]` for an unknown principal. Revoked keys have `revoked_at` |
| `DELETE /api/v1/api-keys/{id}` | `204`, or `404` if the key is unknown or already revoked |

```sh
curl -sS -X POST "$COMBINE_URL/api/v1/api-keys" -H @admin-auth-header -H 'Content-Type: application/json' \
  -d '{"name":"wi-1","principal":"local-worker-wi-1","scopes":["repo:read","repo:write"],"expires_at":"2027-01-01T00:00:00Z"}'
```

- `id` is a string here, but a number in `/api/v1/user/tokens`.
- `scopes` must name at least one known capability. `*` is refused.
- A new `principal` becomes an agent. Names of people, services, super admins and bootstrap principals get `409`.
- The key can do what its scopes and the rules for its principal both allow, so add a rule for it, for example for `local-worker-*`. It never gets team grants or super admin rights.
- Callers with `agent-key:manage` but not `policy:admin` only reach the keys of agents. Anyone else's look like they don't exist (`[]` or `404`). They get `403` for a `policy:*`, `agent-key:manage`, `bundle:act-for-user` or `bundle:upload-for-owner` scope, and `409` for an agent that the policy gives `*` or one of those.
- The daemon logs who created or revoked each key, with the principal and the key ID.

`POST /api/v1/user/tokens` needs `key:manage` and only makes keys for the caller. If the caller's credential has scopes without a `policy:*` capability, `agent-key:manage`, `bundle:act-for-user` or `bundle:upload-for-owner`, the new token cannot have it either: name explicit scopes, since a token without scopes has no limit.

## Local WorkFort Mode

`--local-mode` / `COMBINE_LOCAL_MODE` imports the seed at `--seed-file` / `COMBINE_SEED_FILE` (default `/seed/seed.json`, schema `workfort.local-seed/v1`) while the database has no policy. Without a valid seed the daemon exits and saves nothing. Later starts ignore the file, unless it is an update (below), and log `seed ignored: already initialized` if it is still there. To start over, use an empty database.

- The seed's issuer, key URL and audience are saved in the database, but are not part of `combine settings`. The `--oidc-*` flags win over them. They only count with `--local-mode`.
- `human.sub` is a super admin when signed in through OIDC. Their `cbk_` and SSH keys get every capability except `policy:*`, `agent-key:manage`, `bundle:act-for-user`, `bundle:upload-for-owner` and the `delegate:*` permissions.
- Services with the role `admin`, such as Flow, get `agent-key:manage`, `repo:read`, `pr:read`, `pr:write`, `issue:read` and `issue:write`, so they cannot push or merge. Servers seeded by an older version, which gave only `agent-key:manage`, keep their saved policy and key scopes.
- The service with the role `app-gateway` (deprecated name: `arcade-gateway`), such as Pylon, gets exactly `bundle:read` and `bundle:act-for-user`.
- A file with `"update": true` adds an app gateway to a server that is already set up. Besides `schema` and `service` it needs exactly one identity with the role `app-gateway` and one key; the rest is ignored. A new key replaces the one a seed gave before. Each key is applied once, so a revoked key stays revoked until the file has a new one. A bad update is logged and changes nothing. A server without a policy refuses an update and exits.
- Web bundles get 20GiB by default (`web_bundle_budget`), and app state is on (`--app-state-enabled=false` turns it off) with 5GiB for all users together (`web_app_state_budget`).
- `<principal_prefix>*`, such as `local-worker-*`, gets `repo:read`, `repo:write`, `pr:read`, `pr:write`, `issue:read` and `issue:write`.
- `--policy-file`, `--bootstrap-admin` and `--bootstrap-super-admin` are refused.

### Proxy and Certificates for Upstreams

`GET` and `PUT /api/v1/network` manage how Combine reaches GitHub. They need `policy:admin`, since whoever sets the proxy and certificates can intercept the upstream token, and answer `404` without `--local-mode`. There is no CLI command or MCP tool.

| Field | Meaning |
|---|---|
| `http_proxy`, `https_proxy` | `http://` or `https://` URL with a host, optionally `user:password@` (percent-encoded) and a port. No path, query or fragment. At most 2 KiB |
| `no_proxy` | Hosts, domains (with their subdomains), IP addresses and CIDR ranges to reach directly, separated by commas. At most 16 KiB |
| `ca_bundle` | PEM certificates to trust in addition to the system's and `--upstream-ca-cert`. At most 1 MiB |
| `http_proxy_has_credentials`, `https_proxy_has_credentials` | Only in responses; ignored in requests |

- `PUT` replaces everything, and an empty or missing field clears it. Responses never have the proxy's user name and password, so sending a `GET` result back drops them: always include them in a `PUT`.
- Invalid values get `400` and change nothing. The error does not repeat the value.
- Once saved, even empty, the settings replace the container's proxy variables for upstreams. Before that, the variables apply.
- The next Git import, sync, publish or mirror pull and the next request of the event poller use a change. Nothing needs a restart, and running Git operations finish with the old settings.
- With a proxy, the upstream's name need not resolve on the server. If it resolves to a private address, it is still refused. Direct connections, including to `no_proxy` hosts, get the full check.

## Authorization Policy

Combine enforces default-deny rules from `"groups"` and `"combine"` across REST, Git HTTP, Git SSH, `pre-receive`, and `cbk_` scope narrowing. The policy is stored in the database as numbered revisions and changes take effect without a restart.

Which policy is active, in order:

1. The latest database revision.
2. `--policy-file` (deprecated), only while the database has no revision.
3. Default deny with only the bootstrap principals, when `--bootstrap-super-admin` or `--bootstrap-admin` is set.
4. No policy: legacy collaborator checks. The policy API stays closed.

## Super Admins

A super admin holds every capability on every repository, whatever the rules say, even if the stored policy is broken. Super admins are:

- members of the policy group `super_admin` (a token's groups claim does not count), and
- people listed in `--bootstrap-super-admin` / `COMBINE_BOOTSTRAP_SUPER_ADMIN` (comma-separated).

Both take OIDC subjects only. A username grants nothing, because people may be able to change theirs. If an entry is the username of a known person, Combine logs a warning at startup and when a policy is saved, names the setting to fix, and gives the subject to use instead. `combine whoami` shows your own subject.

Only people qualify. The caller must be signed in through OIDC with a token issued to a person: a `type` claim must be `user` or `id-token`, and client credentials tokens are refused, including those with the subject `client-<client ID>`. mTLS certificates, `cbk_` keys (scoped or not) and SSH credentials never carry super admin rights, even for a listed subject; they get what the ordinary rules allow. To push with super admin rights, use Git over HTTPS with an OIDC token.

- Only a super admin can change the `super_admin` group or rules naming `group:super_admin`, including by import or rollback.
- Known agents and services cannot be added, and the last super admin cannot be removed unless `--bootstrap-super-admin` lists a person's subject. Entries that are usernames don't count.
- `combine admin policy import` cannot change the group. To create the first super admin, use `--bootstrap-super-admin`.
- `combine policy audit` lists super admin changes, refused policy changes and guarded forge settings changes (trunk `bypass_actors`, `--allow-lockout`).
- `combine whoami` (`GET /api/v1/user`) shows whether you are a super admin with the credential you are using.

`--bootstrap-admin` / `COMBINE_BOOTSTRAP_ADMINS` is deprecated. Its principals still hold every capability with any credential, but cannot change super admins. To migrate, list the OIDC subjects of the human operators in `--bootstrap-super-admin`, grant everyone else access through policy rules, then, as a `policy:admin` holder, run `combine policy check-live` for each bootstrap admin and capability they use. `allowed` still counts the old setting, so look at `allowed_by_rules`: it must be `true` before you drop the old setting.

## Usernames

Rules, groups and `--bootstrap-admin` may name a person by OIDC subject or by username. Since people may be able to choose their username at the issuer, Combine limits what one can match, on every transport and for the person's own `cbk_` and SSH keys:

- A sign-in with a username that is another identity's ID or username gets `403` with the reason. The person must change it at the issuer.
- A person's username matches no wildcards. Their subject does.
- A username that has the form of a subject (a UUID, or `client-` and a UUID), or that is the ID of a Hive team member, matches nothing.
- If a person changes their username to one that the policy already names, Combine logs a warning and keeps the old one. To rename someone in the policy, use their subject, or add the new username after they have signed in with it.
- If an agent connects with a client certificate and a person already uses its name, the agent gets the name. The person's stored username becomes `displaced-<random>` until they choose another.

Names that certificates or Combine itself give to agents and services match as before, including wildcards.

**Remaining limit:** Combine cannot tell whether a name in the policy that nobody has used yet is meant for a person or an agent. Someone signing in for the first time can take such a name if a rule spells it out. Name people by subject where you can, and connect an agent or create its key before adding its exact name to the policy.

## Wildcard Names

A rule principal or group member may end in `*`. `local-worker-*` matches every agent or service whose name starts with `local-worker-` and has at least one more character, on every transport. For people it is compared with the subject only:

```json
{"repo": "work/*", "principals": ["local-worker-*"], "capabilities": ["repo:read", "repo:write"], "branches": ["feat/*"]}
```

- Only one `*` is allowed, at the end of a name. `*` alone means everyone as a rule principal, and is refused as a group member.
- Teams and groups must be named in full: `team:eng-*` and `group:eng-*` are refused.
- Super admins must be named individually. Wildcards are refused in the `super_admin` group, `--bootstrap-super-admin` and `--bootstrap-admin`.
- Only `policy:admin` may add, change or remove a wildcard.
- A wildcard covers names that do not exist yet. End the prefix with `-`.
- A stored policy that already has a malformed entry still loads. The entry matches nothing, the policy API and `combine policy check` warn about it, and other edits still work.
- Before wildcards were supported, an entry such as `ci-*` matched only that literal name. If a stored policy has one, it takes effect on upgrade.

## Branch Limits

`branches` in a rule, or a `branch` scope in a grant, a bundle or its assignment, limits `repo:write` to matching branches:

- **Push:** only matching branches. Creating, moving or deleting a tag, or any other ref outside `refs/heads/`, is refused.
- **CI:** `combine ci dispatch` works on matching branches; without `--ref` that is the upstream's default branch. A tag, a commit or an unclear ref is refused. `rerun` and `cancel` work for runs of matching branches, not for runs of a tag, a fork, a deleted branch, or a branch that shares its name with a tag.
- **Git LFS locks:** creating and removing a lock works for matching branches; a tag or a request without a ref is refused. Removing also checks the ref that the lock was made for. `--force` needs `repo:admin` instead. Listing locks and uploading objects are not limited: an object changes nothing until a commit points to it, and that push is checked.

To allow tags, add a rule that gives `repo:write` without `branches`, or with the pattern `*`. No other pattern includes tags, not even `v*` or `**`. `"*"` capabilities follow the same rule; super admins and bootstrap admins are not limited.

`combine policy check-live` without `--branch` asks about any branch, so its answer says nothing about tags.

## Teams

Rules may name a Hive team as `team:<slug>` wherever they may name `group:<name>`. Hive owns the teams; Combine keeps a copy and gives each member what the rules grant the team.

Team grants are off until these are set (flag / environment):

- `--hive-url` / `COMBINE_HIVE_URL` (must be `https://`)
- `--hive-cert`, `--hive-key` / `COMBINE_HIVE_CERT`, `COMBINE_HIVE_KEY`: the client certificate for Hive, re-read on every check. Its principal needs `team:read` in Hive.
- `--hive-ca-cert` / `COMBINE_HIVE_CA_CERT`: optional CA bundle, added to the system roots.

Members are matched by what the credential proves, never by username:

| Credential | Matches |
|---|---|
| mTLS certificate | `agent` members, by certificate name |
| OIDC sign-in of a person | `user` members, by OIDC subject |
| `cbk_` API key, registered SSH key, LFS token | whoever created the key |
| SSH user certificate, OIDC token of an agent or service | nothing |

API keys and SSH keys created before Combine supported teams do not record their creator, and neither do keys from `combine admin token create`. They keep their direct and group grants but get no team grants: create a new key, or remove and re-add the SSH key.

- Teams are not groups. A `team:` value in a token's groups claim or a policy group with such a name never matches, and a team cannot be a group member.
- Teams never make anyone a super admin.
- Adding a team that Hive does not have is refused, as is adding any team before the first sync. If a team in the policy is deleted later, it grants nothing and the policy API returns a warning, but other edits still work.
- Give teams only rights that a delegated admin could grant (see Admin Tiers), because Hive decides who is in a team and Combine doesn't check who added them. Stronger rights belong to a group in Combine's own policy. Combine warns about every rule and bundle assignment that gives a team `*`, `policy:*`, `agent-key:manage`, `repo:forge_admin`, a web bundle right (`bundle:*`), `pr:merge`, `repo:admin`, `repo:write` without a limit to named repositories and work branches, or `webhook:admin` without a limit to named repositories.
  - It is only a warning: the policy is saved, and access stays the same. It appears with the other policy warnings, in `combine policy check` and in the log at a save. `PUT /api/v1/policy/shared` and its `validate` report it with the code `team_strong_rights`.
  - Hive's central assignments and the default and protected branches of repositories are not checked. `combine policy check` doesn't know the bundles, so it only checks rules.
- Combine checks Hive every 30 seconds. While checks fail, the last copy stays in force for 24 hours; then team grants stop everywhere, including in Git hooks. Direct grants and super admins are not affected, so keep one of those for recovery.

```sh
combine policy teams                                # sync status: state, last success, age, ETag, warnings
combine whoami                                      # includes the teams that count for your credential
combine policy check-live --subject new-agent --kind agent --capability repo:write --repo work/app
combine settings set hive_sync_interval 30s         # policy:admin; 5s to 15m
combine settings set hive_team_stale_after 24h      # 1h to 168h
```

## Shared Bundles

Hive owns named sets of permissions, called bundles, that every WorkFort service applies. With `--hive-url` set, Combine fetches them together with the teams and adds what they grant to its own rules. Nothing in a bundle takes access away.

A bundle reaches people and agents in two ways:

- **Central assignments** are made in Hive and need nothing in Combine's policy.
- **Combine's own assignments** are in the policy, beside `groups` and `combine`:

```json
"bundle_assignments": [
  {"id": "flow-readers", "bundle": "reader", "principals": ["team:flow", "group:bots"], "scope": {"repo": "flow*"}}
]
```

- `principals` work as in rules. `id` and `description` are optional.
- `scope` may have `repo`, `branch` and `bundle` patterns. It narrows the scope that a grant has in the bundle and never replaces it. A permission that a key cannot narrow is not granted: with a `repo` scope, `key:manage` is left out.
- A central assignment to a `group:` or `role:` name matches nobody. Hive sends the holders of a role by name.
- `revision_transfer:offer`, `:fetch`, `:import` and `:promote` (exact revisions between Forts) come only from a rule in Combine's own policy that names them. No bundle, `*` or super admin gives them, and `revision_transfer:fetch` needs repo `"*"`.
- Privileged permissions (`policy:*`, `agent-key:manage`, `repo:forge_admin`, `bundle:upload`, `bundle:read`, `bundle:promote`, `build_receipt:verify`) count only without any scope, and only if the bundle names them: `*:*:read` does not include `policy:read`.
- `bundle:act-for-user`, `bundle:upload-for-owner` and `delegate:*` permissions never come from a bundle. Name them in a rule.
- Adding an assignment of a bundle that Hive does not have is refused, as is adding any before the first fetch, or a scope for a privileged bundle. Only `policy:admin` may assign a privileged bundle.
- If Hive cannot be reached for longer than the bundles' `max_age` (15 minutes by default), their privileged grants stop until the next fetch. Ordinary ones keep working. Keep a super admin or a rule for recovery.
- The last copy survives a restart, with its age. Before the first fetch, only Combine's own rules apply.

The `hive-bundles` check of `GET /v1/health` shows the age of the copy. The log names every entry of a bundle that Combine refuses.

## App Access

A person who signed in through OIDC may open an app if they are a member of the Hive team that owns the app's project. Policy rules, super admin rights and API keys do not count.

- The team can open a channel of an app to every signed-in user: `POST /api/v1/bundles/visibility` with `visibility` set to `signed_in`, or `team` (the default) to close it. That covers the builds that are or were promoted on that channel, never other builds or channels. Only a release channel can be `signed_in`: `live` is one, any other channel is a test channel until the team sends `kind` (`WEB_BUNDLE_CHANNEL_KIND_RELEASE` or `WEB_BUNDLE_CHANNEL_KIND_TEST`; left out, it stays) in the same call. What would leave a test channel open gets `409 test_channel`. Any member can change it, only with their own sign-in.
- Projects are matched by Hive project ID, never by name. A project that Hive does not list looks the same as one the user has no access to.
- Access follows the team sync above: a removed member loses it at the next sync, and a copy older than `hive_team_stale_after` gives none. Without `--hive-url` nobody may open an app.
- With `--local-mode` and no `--hive-url`, `human.sub` from the seed counts as a member of every team, and nobody else as a member of any.
- `bundle:act-for-user` lets a service name the user it acts for, by OIDC subject. Give it to Pylon alone. Only a rule that names it grants it: `*`, super admins and bootstrap admins do not have it, and people cannot use it.

```json
{"repo": "*", "principals": ["pylon"], "capabilities": ["bundle:act-for-user"]}
```

## Listing the Builds of an App

`GET /api/v1/bundles/builds/{project_id}/{app_id}?page_size=&page_token=` returns every stored build of an app, newest upload first, each with its receipt (source SHA, job ID, digest, upload time) and `live_channels`. Page size: 50 by default, at most 500.

- `bundle:read` or `bundle:promote` on `bundle:<project ID>/<app ID>` is enough. So is being signed in as a member of the team that owns the project.
- A service with `bundle:read` and `bundle:act-for-user` can set `X-WorkFort-User-Subject` to read with that user's access.
- `404 not_found`: the project is unknown or hidden from the caller, or the app has no builds. `403`: the caller may see the project but holds neither right on the app.
- The cleanup removes old builds that were never promoted. Treat a build that is not listed as gone; do not retry.

## Listing Promoted Apps

`POST /api/v1/bundles/promoted` with a `ListPromotedWebBundlesRequest` returns what is live, one entry per app and channel, sorted by title. Page size: 50 by default, at most 500.

- Only for a person who signed in, by their own access, or a service with `bundle:act-for-user` that sets `X-WorkFort-User-Subject`. The service sees only apps for which it has `bundle:read`. Others get `403`.
- Set `all_projects` or `project_ids`, not both (`400`). With neither the list is empty.
- `team_ids`, `channel` and `title_query` (title or team display name) narrow the list before paging.

## Uploading Web Bundles for an Owner

A service with `bundle:upload-for-owner` may set `owner` when it begins a web bundle upload: `kind` is `user` (`id` is the OIDC subject) or `agent` (`id` is the principal ID). The owner must hold `bundle:upload` on `bundle:<project ID>/<app ID>`.

- Only a rule that names `bundle:upload-for-owner` grants it: `*`, super admins and bootstrap admins do not have it. It allows no upload without an owner, so do not add `bundle:upload` for the service.
- For the owner, only rules for their ID, for a policy group that lists it, or for their Hive team count. Usernames, wildcards, OIDC groups, and super admin or bootstrap rights do not.
- Every refusal is the same `403 forbidden`, whether the service, the owner or `kind` is the reason.

```json
{"repo": "*", "principals": ["nexus"], "capabilities": ["bundle:upload-for-owner"]},
{"repo": "bundle:prj_1/*", "principals": ["group:web-publishers"], "capabilities": ["bundle:upload"]}
```

## Calls on Behalf of Someone Else

The routes under `/api/v1/provisioning/` and `/api/v1/workflow-actions/` take a context that names a person, the issuer of their sign-in and a Hive team. Combine checks the service's right and the person's own rights on every call, repeats included.

- Grant the right per service, operation and team. Nothing else gives it: not `*`, admin status, a pattern, group, team, bundle or `bundle:act-for-user`. A new team needs its own grants, by hand or by an opt-in.
- To opt in, a `policy:admin` (not `policy:onboard`) enables operations for one service with `POST /api/v1/policy/setup-grants/rules/enable`. Combine then issues the grant for teams that Hive creates later; `workflow-*` operations are excluded. `/rules/disable` stops new grants only: issued ones work until `/grants/revoke` or `/grants/bulk-revoke`, which is final. `GET /rules` and `GET /grants` show both.

```jsonc
{"principals": ["flow"], "grants": [
  {"permission": "combine:delegate:repo-preview", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:repo-create", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:webhook-create", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:repo-conditional-delete", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:webhook-conditional-delete", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-start", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-status", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-cancel", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-resume", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-publish-branch", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-pr-open", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-pr-update", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-merge", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-status", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-revoke-publication", "scope": {"team": "tm_7"}}
]}
```

- `actor_issuer` must equal the `iss` of the person's tokens exactly. With only `--oidc-issuer` that has no slash at the end.
- `403` `DELEGATION_DENIED` never says which check failed; the reason is in the table `delegation_audit` and the log. `503` `UNAVAILABLE` means that Combine doesn't know the team or project yet: try again.
- Without an active policy these calls are refused. Among agents, only a Lead of the repository's project can be acted for, and only on `/api/v1/workflow-actions/`; Combine asks Hive each time, and again right before a write.
- `POST /api/v1/workflow-actions/publish-branch`, `/upstream-pull-requests`, `/upstream-pull-requests/update` and `/merge` act for a work item with a person's forge grant. The actor also needs `repo:write`, `pr:write` or `pr:merge`. `/operations/{id}/status` says how a call went, and `/revoke-publication` leaves a grant only syncing. Repeat a call with the same `idempotency_key` after `OUTCOME_UNKNOWN`. On `HEAD_CHANGED`, review the new commit first.
- With the merge policy "Lead approves", a merge into the main branch by any route needs passed checks and a recorded approval of exactly that commit by somebody other than the author. The `expected_head_sha` of `/workflow-actions/merge` is no approval. If the required checks can't be read, the merge is refused.
- `POST /api/v1/provisioning/preview` changes nothing. `blocked_reasons` says what stands in the way. `audience` counts everyone with access by the rules, administrators included. Its `digest` changes only if who has access, or how, changes.
- `POST /api/v1/provisioning/imports` starts an import of a `public_url` in the background and answers `202`; `/imports/{id}/status`, `/cancel` and `/resume` go with it, each with its own right. Combine reads the source without credentials (`SOURCE_NOT_PUBLIC` otherwise), and doesn't fetch LFS objects or submodules. In `WAITING_FOR_CONFIRMATION` the audience changed: resume with the new digest before `staged_until`. Start a replacement only after `staged_disposed_at`. Limits: the settings `import_max_size`, `import_max_duration` and `import_max_concurrent`.
- `POST /api/v1/provisioning/repos` and `/webhooks` create; `/repos/{id}/conditional-delete` and `/webhooks/{id}/conditional-delete` remove what the same key created, if nobody used or changed it. Repeat a call with the same `idempotency_key` to get the original answer, also after a timeout or `OUTCOME_UNKNOWN`. Never use a new key for that.
- The person that a repository was created for may make its first push, once: exactly one new branch, which becomes the default. It must go over HTTPS with their OIDC token; an SSH key, an API key or a certificate is refused, and that uses nothing up. Agents and other members can't, and neither can anyone if the merge policy is Upstream only.

## Admin Tiers

| Capability | May do |
|---|---|
| `policy:read` | View the policy and revisions; dry-run checks |
| `policy:onboard` | Edit ordinary groups and non-privileged rules that apply to no admin, also by saving the whole policy with `PUT /api/v1/policy/shared`; add policy tests |
| `policy:admin` | Everything on all repositories and branches, also what later versions add, without naming it or `*`; server settings (`combine settings`); the whole policy, including import and rollback, except changing super admins. Not included: what only a rule that names it gives (`bundle:act-for-user`, `bundle:upload-for-owner`, `delegate:*`, `revision_transfer:*`) |
| `agent-key:manage` | Create, list and revoke the API keys of ordinary agents; nothing in the policy |
| `bundle:act-for-user` | Open apps on behalf of a user (see App Access); for Pylon alone |
| `bundle:upload-for-owner` | Name the owner that a web bundle is uploaded for (see Uploading Web Bundles for an Owner); for Nexus alone |
| `delegate:repo-preview`, `delegate:repo-create`, `delegate:webhook-create`, `delegate:repo-conditional-delete`, `delegate:webhook-conditional-delete`, `delegate:import-start`, `delegate:import-status`, `delegate:import-cancel`, `delegate:import-resume`, `delegate:workflow-publish-branch`, `delegate:workflow-pr-open`, `delegate:workflow-pr-update`, `delegate:workflow-merge`, `delegate:workflow-status`, `delegate:workflow-revoke-publication` | Preview or create repositories, add webhooks, remove unused ones, start, read, cancel or resume imports, or publish, open pull requests, merge, read these actions and stop publishing on behalf of a person or a Lead, for one Hive team; none implies another (see Calls on Behalf of Someone Else); for Flow alone |

`policy:*`, `agent-key:manage`, `bundle:act-for-user` and `bundle:upload-for-owner` only work in rules with `"repo": "*"` and no `branches`.

A group is protected if it is `admin` or `super_admin`, or a rule grants it `*`, `policy:admin`, `policy:onboard`, `agent-key:manage`, `bundle:act-for-user`, `bundle:upload-for-owner`, a `delegate:*` permission, `repo:forge_admin`, `bundle:upload`, `bundle:read`, `bundle:promote` or `build_receipt:verify`, or it is assigned a bundle that may give any of these. A principal that such a rule or assignment names directly is protected too, and a wildcard such as `infra-*` protects every name it matches. Teams are protected the same way, including their members.

`policy:onboard` callers get `403` if they try to:

- change a protected group, any membership of themselves, of a bootstrap principal, of a protected principal or of a protected group's member;
- change a rule or bundle assignment that names one of those principals or groups, `"*"`, or a group or team that the caller is in;
- change a rule that grants `*`, `policy:*`, `agent-key:manage`, `bundle:act-for-user`, `bundle:upload-for-owner`, `repo:forge_admin`, `bundle:upload`, `bundle:read`, `bundle:promote`, `build_receipt:verify` or a `revision_transfer:*` permission, or an assignment of a bundle that may give any of these;
- change a rule or bundle assignment that gives one of the rights in the table below without its limits;
- add a member to a group that has one of these rights without its limits, or create a group with members under a name that such a rule or assignment already uses;
- change anything about a group that applies to an admin, other members included, or a rule or assignment for such a group or for a team with an admin in it;
- add, change or remove a wildcard;
- change or remove a policy test (adding one is allowed), or change a key of the document that Combine does not know. Comments may change.

| Right | A delegated admin may grant it |
|---|---|
| `pr:merge`, `repo:admin` | Never |
| `repo:write` | Only for named repositories **and** work branches |
| `webhook:admin` | Only for named repositories |

- **Named repositories:** the pattern starts with a letter or digit, such as `flow`, `flow*` or `work/*`. `*`, `**`, `?*`, `{flow,scope}` and no repository at all don't count.
- **Work branches:** there is at least one branch pattern, and every one starts with `feat/`, `fix/`, `refactor/`, `docs/`, `test/`, `chore/`, `perf/`, `ci/`, `build/`, `agent/` or `wip/`, such as `feat/*` or `fix/login`. `*`, `master` and `{feat/*,master}` don't count.
- **Never a work branch:** the default branch and the protected branches (`upstream_public_branches`) of any existing repository that the rule matches. Two patterns with wildcards are compared by how they start, so a change can be refused although no branch matches both. It is also refused if Combine cannot read the default branch.

For a bundle assignment, its scope and the scope of the bundle's grant count together. Existing rules keep working, but only `policy:admin` can change or remove those without these limits. Adding a member to a group counts as granting everything that rules and bundle assignments, central ones included, give the group after the change, and the same limits apply. Removing members from such a group and deleting it stay allowed, but adding them again, or creating the group again with members, needs `policy:admin`. Holding one of these rights doesn't make anyone a protected principal: `policy:onboard` callers can still add them to and remove them from other ordinary groups, and `agent-key:manage` callers can still create keys for them.

Otherwise, adding and deleting count as changes. Admins are the caller, bootstrap and super admins, and everyone who gets `*` (even for one repository), `policy:admin`, `policy:onboard` or `agent-key:manage` from a rule or bundle, by name, group, team or wildcard. A group applies to them before or after the change, also through a wildcard member. A rule that gives one of these to `"*"` makes nobody an admin here. Usernames and IDs of the same stored identity count as one. Combine knows the members of a sign-in (OIDC) group only for the caller, so for other admins it protects the group that the rule names.

To save the shared policy, `policy:onboard` callers must send `base_revision` (`400` without, `409` if it is not current), and the policy must already be in the database (`409`). A refused save stores nothing and is audited. Rollback and `PUT /api/v1/policy` need `policy:admin`.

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
combine policy check-live --username alice --human --capability policy:admin
```

`check-live` gives the answer that a real request would get, using the stored identities: `--human` asks about an OIDC sign-in, `--kind agent` about a client certificate, and neither about the caller's keys. If the sign-in would be refused because of the username, the answer is no and `note` says why. Only `policy:admin` holders see the `--bootstrap-admin` principals: for them the answer also has `bootstrap_admin` and `allowed_by_rules` (the answer without `--bootstrap-admin`), and `note` says when only `--bootstrap-admin` allows the request. For everyone else, `allowed` leaves `--bootstrap-admin` out.

On the server host, `combine admin policy import <file>` writes the database directly, for first-time setup or recovery.

## Offline Validation

```sh
combine policy check /path/to/permissions.hujson
combine policy check /path/to/permissions.hujson /path/to/policy-tests.json
```

The policy document can have `tests` of its own, which also run on every save and rollback: `{"principal": "docs-lead", "resource": {"repo": "docs"}, "allow": ["combine:repo:read"], "deny": ["combine:repo:admin"]}`. A policy that fails one is not saved. The check above runs them too, without teams and bundles from Hive.
