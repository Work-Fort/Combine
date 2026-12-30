# Forge Port Design

**Goal:** manage a repository's settings on its upstream code forge from Combine, in forge-neutral terms. GitHub is the reference adapter; Forgejo or Bitbucket slot in later by passing the same conformance suite.

Approved in #combine#317 (request), #combine#320 (proposal), #combine#322 (review) and #combine#323. This document covers all three phases. Phase 1 is implemented, and so is the event poller part of Phase 3.

## Phases

| Phase | Scope | Writes to the forge |
|---|---|---|
| 1 | The port, the GitHub read adapter, desired settings stored in Combine, the diff, the drift report | none |
| 2 | `apply`: make the forge match the desired settings, with tokens that have Administration write. Offline so far, see [the design](2026-12-30-forge-apply-design.md) | yes |
| 3 | Move the upstream event poller and the publish authentication behind the port | as today |

## The port

`internal/domain/forge.go` holds the port. It knows nothing about GitHub.

```go
type Forge interface {
    Kind() string
    Capabilities() ForgeCapabilities
    GetRepoSettings(ctx, ForgeRepoRef) (*ForgeRepoSettings, error)
    ListBranchRules(ctx, ForgeRepoRef) ([]ForgeBranchRule, error)
    ApplySettings(ctx, ForgeRepoRef, ForgeRepoSettings) error       // Phase 2
    ApplyBranchRules(ctx, ForgeRepoRef, []ForgeBranchRule) error    // Phase 2
    CreateRepo(ctx, ForgeCreateRepoRequest) (*ForgeCreatedRepo, error)
}
```

`CreateRepo` creates an empty repository (`create_repo` capability); it returns `ErrForgeRepoExists` when the name is taken. The GitHub adapter calls `POST /orgs/{owner}/repos`. There is deliberately no method to delete a repository. It backs `combine repos create --upstream`, described in the upstream sync design.

`ForgeRepoRef` is host, owner and name. The adapter resolves the token for a reference itself; the GitHub adapter uses Combine's existing per-owner upstream tokens (the `upstream_token_files` setting), re-read on every request.

### Capabilities and `ErrUnsupported`

`Capabilities()` says whether the adapter reads and writes settings and branch rules, and which fields it can express. Anything an adapter cannot do or express returns an error matching `domain.ErrUnsupported` (`*UnsupportedError` names the forge and the feature). It is never silently skipped: a desired rule a forge cannot express must fail loudly in Phase 2, not be applied in part. In Phase 1 every adapter except the in-memory fake returns `ErrUnsupported` from both write methods.

Other port errors: `ErrForgeRepoNotFound` (the forge has no such repository, or hides it), `ErrForgeAccessDenied` (the token may not read it). A paused token is a `*ForgeRateLimitError` with the time to wait until, a refused request a `*ForgeRefusedError` with a neutral reason, and a failing forge a `*ForgeUnavailableError`.

### Providers

`ForgeRepoFromURL` finds the repository an upstream URL names, and `ForgeRepoRef.Provider` its provider, from the web host. `cmd/forges.go` lists the adapters by provider (`ForgeAdapter`), and the backend uses the one of the repository. A repository whose provider has no adapter is refused. The backend gives adapters their connections, tokens and the check of the API host (`ForgeEnv`), so those rules are the same for every forge.

A test in `internal/domain` fails if the domain, the application or the HTTP API import the GitHub adapter.

### Events

`internal/domain/forge_events.go` is the port the upstream event poller reads: issues, pull requests, reviews, CI runs, releases and tags. The adapter makes the requests, including the conditional ones (`ForgeValidator`, stored by the poller) and the rate limit handling. The poller keeps the schedule, the stored state and what becomes an event.

## Data model

All fields are pointers: `nil` means *unknown* in live state and *not managed* in desired state. Each struct carries `unknown`, the fields the forge would not show. An unknown field is never reported as empty.

**Repository settings** (`ForgeRepoSettings`): `default_branch`, `description`, `homepage`, `topics`, `merge_methods` (any of `merge`, `squash`, `rebase`), `delete_branch_on_merge`.

**Branch rules** (`ForgeBranchRule`): `name`, `targets`, `require_pull_request`, `required_approvals`, `required_status_checks`, `block_force_push`, `block_deletion`, `linear_history`, `bypass_actors`.

- `targets` are branch name patterns (fnmatch style, `**` crosses `/`). `~DEFAULT_BRANCH` and `~ALL` are special; a leading `!` excludes.
- `bypass_actors` are `{type, id, mode}` with type `app`, `user`, `team`, `role`, `org_admin` or `deploy_key`, and mode `always` (default) or `pull_request`.
- `unmodeled` (reported only) names forge rules in force that the model cannot express, such as GitHub's `update` or `required_signatures` rule types, so they are visible rather than silently dropped.

Lists that are sets (topics, merge methods, targets, status checks, bypass actors) are compared sorted. Rules are matched by name.

## GitHub adapter (read)

`internal/infra/github/forge.go` extends the existing client, so requests keep its host pinning, redirect checks, rate-limit pacing and the configured proxy and CA bundle. Responses are cached by token, path and query; repeated reads send `If-None-Match` and reuse the cached body on `304`, which GitHub does not count against the rate limit.

- **Settings:** `GET /repos/{owner}/{repo}`. GitHub only returns the `allow_*_merge` and `delete_branch_on_merge` fields to tokens with admin rights; without them `merge_methods` and `delete_branch_on_merge` are unknown.
- **Branch rules:** rulesets, not the legacy branch protection API. `GET /repos/{owner}/{repo}/rulesets?includes_parents=true` (paged, at most 1000), then `GET .../rulesets/{id}` for each active branch ruleset, organisation rulesets included. Tag rulesets and rulesets in `evaluate` or `disabled` mode are not in force and are left out. Rule types map as `pull_request` → `require_pull_request` and `required_approvals`, `required_status_checks` → contexts, `non_fast_forward` → `block_force_push`, `deletion` → `block_deletion`, `required_linear_history` → `linear_history`; others become `unmodeled`. GitHub omits `bypass_actors` for tokens that may not administer the ruleset: they are unknown.
- **Required checks of the older branch protection:** `BranchProtectionChecks` reads `GET /repos/{owner}/{repo}/branches/{branch}/protection` for one branch, only to decide about a merge. They are not part of the branch rules above, so they are neither shown nor compared. It returns the names in `contexts` and `checks` together. A 404 that says `Branch not protected` or `Branch not found` means none. Any other 404 can also mean that the token may not see it, so it is `ErrForgeAccessDenied`, like 401 and 403.
- **Errors:** 404 → `ErrForgeRepoNotFound`; 401/403 → `ErrForgeAccessDenied`. A token that may not list rulesets makes the whole rule list unknown (`ForgeState.unknown = ["branch_rules"]`) rather than empty.

## Conformance suite

`internal/infra/forge/forgetest` is a reusable suite. A harness arranges the fixture (`FixtureSettings`, `FixtureRules`) on a repository and provides an admin forge, optionally a restricted one (a token without admin rights), and a missing repository. The suite checks kind and capabilities, reading the fixture exactly, bypass actors unknown (not empty) for the restricted token, `ErrForgeRepoNotFound` for the missing repository, a canceled context, the checks of the branch protection (`FixtureProtection`), and the write methods: either `ErrUnsupported` as the capabilities say, or a round trip.

Both the in-memory fake (`internal/infra/forge/fake`, also run read-only and with a missing field) and the GitHub adapter (against an `httptest` GitHub serving recorded responses from `internal/infra/github/testdata/forge`) pass it.

## Desired state

Table `forge_desired_revisions` (sqlite and postgres migration `016`), like `policy_revisions`: each change is a new immutable revision `(repo_id, revision)` with the settings JSON, author, note and time; the newest wins. Rows go with their repository (`ON DELETE CASCADE`).

```yaml
settings:                 # optional; omitted fields are not managed
  description: My project
  merge_methods: [merge, rebase]
branch_rules:             # optional; the complete list, [] means none
  - name: protect-trunk
    targets: ["~DEFAULT_BRANCH"]
    require_pull_request: true
    required_approvals: 1
    bypass_actors:
      - {type: app, id: "123456"}
```

## Lockout guard

When desired branch rules are set, Combine refuses (HTTP 422, `ErrForgeLockout`) a rule that would stop it publishing, once Phase 2 applies it:

- **Which branches:** feature branches, which Combine always publishes (a rule whose targets match a probe feature branch name, such as `~ALL`, `*` or `feat/**`); and, when the repository has `upstream_allow_trunk_push`, the trunk: the default branch (`~DEFAULT_BRANCH`, the desired `default_branch` and Combine's own; `main` and `master` stand for it while it is unknown) and the upstream public branches.
- **What blocks:** requiring pull requests, approvals or status checks; blocking force pushes on feature branches, and on the trunk when `upstream_allow_trunk_force_push` is on. Deletion and linear history rules do not block publishing.
- **Unless:** the rule's `bypass_actors` lists one of Combine's publish identities with mode `always`.

Combine's publish identities come from the `forge_publish_identity` setting: comma-separated `[owner=]type:id`, e.g. `app:123456` or `work-fort=app:123456,user:4242`. Entries with an owner apply to that owner's repositories only, matching the per-owner tokens. If it is empty, a blocking rule is refused with an error that says to set it.

A super admin may store rules the guard refuses with `allow_lockout` (CLI `--allow-lockout`); see [Policy](#policy).

## API, CLI and MCP

| Action | REST | CLI | MCP | Permission |
|---|---|---|---|---|
| Live settings | `GET /api/v1/repos/{repo}/forge` | `combine repos forge get <repo>` | `get_repo_forge` | `repo:read` |
| Desired settings | `GET .../forge/desired` | `combine repos forge desired <repo>` | `get_repo_forge_desired` | `repo:read` |
| Set desired | `PUT .../forge/desired` `{"settings": {...}, "note": "...", "allow_lockout": false}` | `... desired <repo> --set-file <yaml\|json> [--allow-lockout]` | `set_repo_forge_desired` | `repo:forge_admin`; super admin for trunk bypass lists and `allow_lockout` |
| Diff | `GET .../forge/diff` | `combine repos forge diff <repo>` | `diff_repo_forge` | `repo:read` |
| History | `GET .../forge/history` | `combine repos forge history <repo>` | `list_repo_forge_history` | `repo:read` |

The diff lists every managed field with status `match`, `differs`, `unknown` (the forge would not show it), `missing` (a desired rule the forge lacks) or `extra` (a forge rule the desired list lacks, when rules are managed). `drifted` counts `differs`, `missing` and `extra`; `unknown` never counts as drift. Request bodies are decoded strictly, so misspelt fields are refused.

## Policy

The usual split between admins and super admins (Kaz, #combine#325):

- **`repo:forge_admin`** is a new capability, **admin-only by default**. A `"*"` capability grants it only in a rule for every repository and branch (`"repo": "*"` without `branches`), which is how administrators are configured; per-repository rules, such as a Lead's `"*"` on their project's repositories, must name it explicitly. Bootstrap admins hold it. Without a policy it requires a Combine administrator.
- **Admins hold it.** The local seed (`internal/app/localseed`) creates the protected `admin` group (empty) with a rule granting `repo:forge_admin` on `*`, and the policy examples grant `"*"` on `*` to `group:admin`. Infrastructure sits in `admin`. Leads do not get it by default; a `policy:admin` holder may grant it per repository.
- **It is privileged.** It counts in `isPrivileged`/`NamesPrivileged`, like `"*"`, `policy:*` and `agent-key:manage`: a delegated admin with only `policy:onboard` can neither add nor remove a rule that grants it, and the groups, teams and principals of such rules are protected.
- **Super admins only.** A super admin is someone listed in the `super_admin` group (or configured as a bootstrap super admin) **and** signed in as a person with an unscoped credential (`Policy.IsSuperAdmin`). Being human grants nothing by itself, and neither does `admin` membership. Reserved for super admins:
  - **changing the `bypass_actors` of a branch rule on a trunk**: a desired rule whose targets match the default branch or an upstream public branch (the branches the lockout guard treats as trunk, whether or not trunk pushes are allowed) and whose bypass list differs from the rule of the same name in the previous revision. An unset list and an empty one differ; removing the whole rule is not reserved;
  - **overriding the lockout guard** with `allow_lockout`.

  Others get HTTP 403 with `ErrSuperAdminRequired` ("change requires super admin: ...") and nothing is stored. Each such attempt, refused or applied, is recorded in the super admin audit trail (`SuperAdminAuditStore`, `combine policy audit`) with the repository, the reason, the lockout it overrode and the new desired revision.

## Drift report

A scheduled job, `forge_drift_schedule` (default `@every 1h`, `disabled` turns it off), computes the diff of every repository with desired settings and exports `combine_forge_drift{repo}`, the number of drifted fields. Repositories whose check fails have no series in that run; the error is logged and shown as `last_report` in `forge diff`. It is report only and never changes the forge.

## Out of scope for Phase 1

Applying settings to GitHub, new tokens or token scopes, and moving the event poller (done since, see [Events](#events)) and publish authentication behind the port.
