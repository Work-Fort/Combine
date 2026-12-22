# Uploading web bundles on behalf of a job's owner

Status: approved by WorkFort (#nexus#1164), with the additions folded in below. Owner: Combine.

Bundles are generic web app bundles (#nexus#1203): this design uses the app ID that
replaces `game_id` (wi_273d5a7e), and ships in the same Proto release.

## Problem

Nexus runs jobs for many people and agents and uploads their output to Combine as web
bundles (Nexus `wi_bab208b8`). Today Combine checks only the caller: whoever holds
`bundle:upload` on `bundle:<project ID>/<app ID>` may upload. If Nexus held that
capability, anyone who can submit a Nexus job could get output uploaded to any app the
rule covers. Nexus would be a confused deputy. Who may upload to an app is Combine's
policy, so Combine must check the job's owner.

## Design

### 1. Delegation capability `bundle:upload-for-owner`

A new capability, following `arcade:act-for-player`:

- Global: only rules for repo `"*"` without branches may grant it.
- Explicit only: `"*"`, super admins and bootstrap admins don't have it. Only a rule that
  names it grants it.
- Protected like `agent-key:manage`: delegated policy editors can't grant it, keys and
  tokens carry it only with `policy:admin`, and principals holding it can't get keys
  minted by delegated admins.
- It grants nothing by itself. It only lets the caller name an owner.

Nexus gets this capability and **not** `bundle:upload`.

### 2. Typed owner in `BeginWebBundleUploadRequest` (Proto)

```proto
// The principal the upload is made for, such as the owner of a Nexus job. Set
// only by a service with bundle:upload-for-owner; the owner must hold
// bundle:upload on the app. Empty means the caller uploads for itself.
optional UploadOwner owner = N;

message UploadOwner {
  // "user" or "agent", as in Hive's team directory. Any other value is
  // refused.
  string kind = 1;
  // The OIDC subject of a person, or the principal ID of an agent.
  string id = 2;
}
```

The `X-Nexus-Job-Owner` header stays audit-only and never counts for authorization.

### 3. Authorization at Begin

| owner set | caller holds | result |
|---|---|---|
| no | `bundle:upload` on the app | allowed, as today |
| yes | `bundle:upload-for-owner` **and** the owner holds `bundle:upload` on the app | allowed |
| yes | anything else | 403 `forbidden`, the same answer as today |

An unknown, malformed or unauthorized owner, and a `kind` other than `user` or `agent`,
all get that same 403 `forbidden` with the same message. The answer never tells a caller
which subjects exist or hold `bundle:upload`. (A caller without the delegation capability
gets it too, before the owner is looked at.)

How the owner is checked: Combine has no credential of the owner, so it builds a policy
caller from the subject alone:

- Rules that name the owner's subject count, and so do Hive teams the owner is an
  effective member of (by principal, as team rules work today).
- Usernames, wildcards and OIDC groups don't count, because without a token Combine can't
  confirm them. Super admin and bootstrap status don't count either, because they need a
  person's credential.
- Projects and apps are granted to owners through subject or team rules, the normal way
  under Hive.

### 4. The upload session is bound

Begin stores the caller's principal and the owner in `web_bundle_uploads` (migration:
nullable columns `caller`, `owner_kind` and `owner_id`). A session with a NULL `caller`,
which began before the migration, can't be continued: file uploads and Complete refuse it
with 403 `forbidden`. Nothing is lost, since Nexus has no upload rule yet.

Every file upload and Complete:

1. must come from the same caller that began the session (new; today any holder of
   `bundle:upload` could continue it), and
2. checks the stored owner (or, without an owner, the caller) again against the current
   policy, so a revoked grant stops an upload that's in progress. The check reads only the
   in-memory policy and team snapshot, so it costs nothing per file.

**How soon a revocation takes effect.** The re-check is only as fresh as the snapshot:

| what changes | longest delay |
|---|---|
| a Combine policy rule (subject or team rule removed) | 1 second (the policy revision is checked once a second) |
| Hive team membership, Hive reachable | the Hive sync interval (setting `hive_sync_interval`, default 30 s) plus 1 second |
| Hive team membership, Hive unreachable | until the last good copy goes stale (setting `hive_team_stale_after`, default 24 h, at least 1 h); then every team grant stops |

To cut someone off at once during a Hive outage, remove or narrow the Combine rule.

The owner can't be changed after Begin.

### 5. Audit

Begin, Complete and promotion log `caller`, `owner` and `job_id`. A bundle's record
keeps the owner, so a later promotion shows whose output it was.

## Threat model: who names the owner

Settled in #nexus#1165 to #nexus#1184 and #nexus#1193 (option B, #nexus#1169).

- **Nexus never takes `owner` from anything the job's contents control.**
  - For a limited caller (`job_scope`), the owner is the caller's own authenticated
    principal.
  - A full-access caller (today `service-flow` and admins) names the owner in `job.owner`
    with `owner_kind` (`user` or `agent`). Nexus refuses a job with an `output_sink` and no
    valid owner and kind, so it never begins an upload without an owner (Nexus
    `wi_77fb1840`).
- **Flow is a deputy too.** A build runs in the Flow instance of the project that owns
  the app's repo, under Flow's one Nexus identity, `service-flow`. Flow names the
  authenticated principal who caused the build, and only one it recorded: the caller who
  triggered a manual build, or the approver of the merge gate for a build on a merged PR.
  A PR merged outside Flow, a schedule, or anything else without a recorded principal is
  refused (Flow `wi_ef136424`, #nexus#1180). `service-flow` gets **no** `bundle:upload`
  in Combine.
- **So the owner check is only as strong as Nexus's list of full-access callers.** That
  list is the trust anchor: keep it to Flow and admins in the Nexus policy.
- There is no `service` kind. A service never uploads for itself through Nexus.
- Combine refuses any `kind` other than `user` or `agent`, so a Hive agent ID and an OIDC
  subject can't be confused.

## Rollout

1. Proto: `UploadOwner` and the field (comments as above). No field changes elsewhere.
2. Combine: capability, Begin check, session binding, migration, docs and skill text.
   `feat` commit; nothing breaking, since today's behaviour without an owner is unchanged.
3. Nexus sends `owner` from the job (it may keep the header for its own logs).
4. Infrastructure adds the rule granting Nexus `bundle:upload-for-owner`, and only that
   capability (approved by WorkFort in #nexus#1164), once steps 1–3 are live. Combine
   confirms in #nexus when they are. **Until then Nexus has no upload rule at all**, so
   nothing is open meanwhile.

## Choices made

- **One capability per feature, not a general "act for anyone".** A Nexus key that leaks
  then can only upload bundles for owners who could upload themselves, not open apps or
  change repositories as them.
- **Re-check on every request and bind the session**, rather than one or the other:
  binding stops a session being taken over, and the re-check honours revocation.
- **Groups don't count for owners.** If teams turn out to be too narrow, a later design
  could trust groups that Hive reports, but not ones Nexus sends.

## Out of scope

- Who may submit jobs to Nexus (Nexus's own policy).
- Promoting or rolling back builds (`wi_8da1f3a6`).
