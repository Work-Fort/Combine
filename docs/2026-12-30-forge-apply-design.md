# Applying desired forge settings

**Goal:** Phase 2 of the [forge port](2026-12-16-forge-port-design.md): make a
repository on its forge match the desired settings in Combine, without ever writing
something that nobody reviewed.

This is the offline part, cleared in #workfort-architecture#2482. The hold on real
writes (#combine#323) stays.

| Part | Where |
|---|---|
| Types, port and planner | `internal/domain/forge_apply.go` |
| Applier, reconciling, ports for the journal and audit | `internal/domain/forge_applier.go` |
| Fake forge with faults | `internal/infra/forge/fake/apply.go` |
| Conformance suite | `internal/infra/forge/forgetest/apply.go` |
| Proto | the draft below; not in `Work-Fort/Proto` yet |

There is no route, command, MCP tool, SSH command or migration, and the GitHub adapter
doesn't implement the new port. `TestForgeApplyIsOffline` fails if that changes.

## How it works

1. **Preview.** `PREVIEW` reads the forge and plans. The answer has the operations and a
   plan token. Nothing is written.
2. **Review.** A person looks at the operations.
3. **Apply.** `APPLY` sends the token back. Combine takes the lock of the repository,
   reads everything again, plans again and compares the tokens. Only the same plan is
   written.
4. **Read back.** Combine reads the forge again. An operation counts as applied only if
   the forge then shows it.

### Requests

- The mode is `PREVIEW` or `APPLY`. Anything else is refused, a missing mode too. There
  is no `dry_run` flag, whose default would write.
- `expected_desired_revision` must be positive and the newest desired revision, for both
  modes.
- `APPLY` needs the plan token.

### The plan token

The token is a hash (`fap1:` and SHA-256) of:

- the ID of the repository in Combine;
- the upstream: the forge, its own ID of the repository, and the name. A repository that
  was deleted and created again, or renamed, is another one;
- the desired revision;
- the fingerprint of the live state, with inherited rules and everything that Combine
  doesn't manage;
- the operations, and the lockout that they override, if any.

It is no secret and gives no rights. Combine never trusts the token's content: it
calculates its own and compares.

### The live state

`ForgeDiff` matches rules by name and drops what the model can't express, so nothing is
written from it. `ForgeLiveState` keeps, for each rule:

- **the forge's ID.** Rules are changed and deleted by ID only;
- **the owner:** `repository`, `inherited`, or unknown. An adapter says `repository` only
  if the forge does. For GitHub that means `source_type: Repository` and a `source` that is
  this repository;
- **opaque fields** that an update must send back unchanged;
- **lossy parts** that an update could not keep.

### What is refused before any write

| Reason | When |
|---|---|
| `invalid_mode`, `invalid_request` | see above |
| `revision_mismatch` | the expected revision isn't the newest one |
| `writes_disabled` | the switch below is off |
| `drift` | the plan would not be the reviewed one |
| `lockout` | the rules after the plan would lock Combine out, without an approval |
| `ambiguous_rule_name` | a name stands for two rules, also if only case or spaces differ, or a desired rule has the name of an inherited one |
| `unknown_ownership` | the forge doesn't say who defines a rule, or a rule has no ID of its own |
| `lossy_rule` | one of the repository's own rules has unknown, unmodeled or lossy parts |
| `unknown_live_state` | the forge can't be read, or hides a managed field or the list of rules |
| `unsupported` | the forge can't express a managed field |
| `invalid_desired_settings` | the stored settings aren't valid |
| `unreconciled_writes` | an earlier write is still unclear |
| `unavailable` | the lock, journal, audit trail or desired settings don't work |

The checks of rules cover all of the repository's own rules as soon as rules are managed,
also those that would not change. An **inherited rule** is never changed or deleted, so it
may be lossy. It still counts for names and in the fingerprint.

### What a write contains

- A field that is **missing** isn't managed: it isn't sent as a change, and the forge
  keeps its value. An **empty list** clears. The same holds for the whole list of rules.
- Order: new rules, changed rules, settings, deleted rules. Protection is added before
  it is taken away. The apply stops at the first operation that isn't confirmed.
- Each operation has the state that it was planned for. The adapter compares again and
  refuses if the object has changed.

### The lockout guard

The guard of `SetForgeDesired` runs again on the rules *as they would be on the forge*.
A desired rule that doesn't manage `require_pull_request` can lock Combine out because the
forge's rule has it. If the default branch changes, the guard also looks at inherited
and unmanaged rules, because `~DEFAULT_BRANCH` moves.

It uses the publish identities and trunk settings of now, not of when the revision was
stored.

## Outcomes

| Outcome | Meaning |
|---|---|
| `PLANNED` | not tried |
| `APPLIED` | the forge accepted it, and it was read back with everything else unchanged |
| `FAILED` | the forge certainly didn't make the change |
| `UNKNOWN` | it may have been made |

An adapter wraps `ErrForgeWriteRejected` only if it is certain, for example for a 403, 404
or 422. A timeout, a lost connection and a 5xx are `UNKNOWN`. So is a write that the forge
accepted, if it can't be read back or shows something else.

`after` is only ever what the forge said after the writes. It is missing for a preview
and if reading failed. It is never calculated from the plan.

## Unclear writes

Before the first write, Combine stores all operations as `UNKNOWN`. The record goes away
only when every outcome is certain and the audit entry is written. So a crash also leaves
a record, and the repository takes no `APPLY` while there is one.

**Reconcile** reads the forge and never writes to it. For each unknown operation it finds:

- the change is there: `APPLIED`;
- the object is as it was before: `FAILED`;
- neither: it stays `UNKNOWN` and the record stays. Someone looks at the live state and
  sends its fingerprint as `accept_live_fingerprint`. That unlocks the repository without
  saying that the write was made.

After that, a new preview is needed if anything changed. A request that was delayed on the
way could still arrive after reconciling. Where a forge offers a precondition, such as a
version or `If-Match`, the adapter must use it.

## Audit

Every request makes an entry, also a refused one: `refused` (with the reason), `previewed`,
`started`, `completed`, `incomplete` and `reconciled`. It has the actor, mode, expected
revision, token, binding, overridden lockout and the outcome of each operation. If
`started` can't be written, nothing is applied. Adapters must keep credentials and
response bodies out of their errors, because entries contain them.

## Before writes go live

None of this exists yet.

1. **A switch.** `repo:forge_admin` says who may ask; it is **not an off switch**. Applying
   needs a setting of the server and one of the repository, both off by default. The
   applier takes them together as `WritesEnabled`. A preview doesn't need them.
2. **A stored approval of lockouts.** See the next section.
3. **A durable journal and lock.** The lock must work across processes, for example an
   advisory lock in Postgres, and cover the change of the desired revision too. If two
   repositories in Combine can have the same upstream, the lock and the record must be
   per upstream.
4. **The merge ceiling.** A plan can change the default branch, so whoever calls the
   applier must ask it. `TestBranchWritersCheckMergeCeiling` has an exception for the
   applier that must go then.
5. **The GitHub adapter:** `source_type`, `source`, IDs and raw parameters of rulesets,
   uncached reads, writes without retries, and `RunApply`. The fields that the current
   mapping drops, such as the integration of a status check, are opaque if an update can
   send them back, and lossy if not. Rulesets that are disabled or only evaluated must be
   listed too, as lossy, since their names count.
6. **Tokens** with "Administration: write", and the end of the hold #combine#323.

### Migration: approval of a lockout

`SetForgeDesired` checks `allow_lockout`, writes an audit entry and forgets it.
`ForgeDesiredRevision` and migration `016` don't store it. It must not be guessed from the
note, the author or the audit trail: those describe what happened and decide nothing.

A later migration, for SQLite and Postgres with the next free number, adds to
`forge_desired_revisions`:

| Column | Type | Meaning |
|---|---|---|
| `allow_lockout` | boolean, not null, default false | a holder of `repo:forge_admin` approved the lockouts of this revision |
| `allow_lockout_by` | text, not null, default `''` | the ID of that person or agent |

- Existing revisions get `false`, also those that were stored with an override. Someone
  who still wants that stores a new revision.
- It is written in the same transaction as the revision and never changed afterwards. A
  new revision starts with `false`.
- `ForgeApplyInputs.LockoutApproval` is filled from these columns only, and the planner
  checks that the repository and the revision are the ones it plans.

## Proto draft

For `proto/workfort/combine/v1/forge_apply.proto`. It uses the messages of `forge.proto`.
The routes are proposals; none exists.

```proto
syntax = "proto3";

package workfort.combine.v1;

import "google/protobuf/timestamp.proto";
import "workfort/combine/v1/forge.proto";

option go_package = "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1;combinev1";

// Making a repository on its forge match the desired settings.
//
// REST (Combine), under /api/v1/repos/{repo}:
//   POST .../forge/apply            ApplyForgeRequest -> ApplyForgeResponse
//   POST .../forge/apply/reconcile  ReconcileForgeApplyRequest -> ReconcileForgeApplyResponse
//
// A refusal is an error with a ForgeApplyRefusal, and nothing was written. An answer
// with operations that aren't APPLIED is no error: read every outcome.

enum ForgeApplyMode {
  // Refused, like every unknown value.
  FORGE_APPLY_MODE_UNSPECIFIED = 0;
  // Plans and writes nothing.
  FORGE_APPLY_MODE_PREVIEW = 1;
  // Writes the reviewed plan.
  FORGE_APPLY_MODE_APPLY = 2;
}

enum ForgeApplyOutcome {
  FORGE_APPLY_OUTCOME_UNSPECIFIED = 0;
  // Not tried.
  FORGE_APPLY_OUTCOME_PLANNED = 1;
  // Read back from the forge.
  FORGE_APPLY_OUTCOME_APPLIED = 2;
  // Certainly not made.
  FORGE_APPLY_OUTCOME_FAILED = 3;
  // May have been made. Reconcile before the next apply.
  FORGE_APPLY_OUTCOME_UNKNOWN = 4;
}

enum ForgeApplyOperationKind {
  FORGE_APPLY_OPERATION_KIND_UNSPECIFIED = 0;
  FORGE_APPLY_OPERATION_KIND_CREATE_RULE = 1;
  FORGE_APPLY_OPERATION_KIND_UPDATE_RULE = 2;
  FORGE_APPLY_OPERATION_KIND_UPDATE_SETTINGS = 3;
  FORGE_APPLY_OPERATION_KIND_DELETE_RULE = 4;
}

enum ForgeRuleOwnership {
  // The forge doesn't say. Applying is refused.
  FORGE_RULE_OWNERSHIP_UNSPECIFIED = 0;
  FORGE_RULE_OWNERSHIP_REPOSITORY = 1;
  // Defined by an organization or another parent. Never changed or deleted.
  FORGE_RULE_OWNERSHIP_INHERITED = 2;
}

enum ForgeApplyRefusal {
  FORGE_APPLY_REFUSAL_UNSPECIFIED = 0;
  FORGE_APPLY_REFUSAL_INVALID_MODE = 1;
  FORGE_APPLY_REFUSAL_INVALID_REQUEST = 2;
  FORGE_APPLY_REFUSAL_REVISION_MISMATCH = 3;
  FORGE_APPLY_REFUSAL_WRITES_DISABLED = 4;
  FORGE_APPLY_REFUSAL_DRIFT = 5;
  FORGE_APPLY_REFUSAL_LOCKOUT = 6;
  FORGE_APPLY_REFUSAL_AMBIGUOUS_RULE_NAME = 7;
  FORGE_APPLY_REFUSAL_UNKNOWN_OWNERSHIP = 8;
  FORGE_APPLY_REFUSAL_LOSSY_RULE = 9;
  FORGE_APPLY_REFUSAL_UNKNOWN_LIVE_STATE = 10;
  FORGE_APPLY_REFUSAL_UNSUPPORTED = 11;
  FORGE_APPLY_REFUSAL_INVALID_DESIRED_SETTINGS = 12;
  FORGE_APPLY_REFUSAL_UNRECONCILED_WRITES = 13;
  FORGE_APPLY_REFUSAL_UNAVAILABLE = 14;
}

message ApplyForgeRequest {
  // Required.
  ForgeApplyMode mode = 1;
  // Required and positive. Must be the newest desired revision.
  int64 expected_desired_revision = 2;
  // Required for APPLY: ForgeApplyPlan.token of the reviewed preview.
  string plan_token = 3;
}

message ApplyForgeResponse {
  // Never UNSPECIFIED.
  ForgeApplyMode mode = 1;
  ForgeApplyPlan plan = 2;
  // In the order of plan.operations.
  repeated ForgeApplyOperationResult results = 3;
  // What the plan was made for.
  ForgeLiveState before = 4;
  // What the forge said after the writes. Missing for PREVIEW, and if it could not
  // be read. Never calculated.
  ForgeLiveState after = 5;
}

// What a plan is for. A change of any field makes the plan stale.
message ForgeApplyBinding {
  int64 repo_id = 1;
  ForgeUpstreamIdentity upstream = 2;
  int64 desired_revision = 3;
  string live_fingerprint = 4;
}

message ForgeUpstreamIdentity {
  // For example "github".
  string forge = 1;
  // The forge's own ID of the repository.
  string repo_id = 2;
  ForgeRepoRef ref = 3;
}

message ForgeApplyPlan {
  ForgeApplyBinding binding = 1;
  // Identifies the binding, the operations and lockout_override. Opaque.
  string token = 2;
  repeated ForgeApplyOperation operations = 3;
  // The lockout that the approval of this revision allows. Empty if there is none.
  string lockout_override = 4;
}

message ForgeApplyOperation {
  ForgeApplyOperationKind kind = 1;
  // Missing for settings and new rules.
  string rule_id = 2;
  string rule_name = 3;
  // The fields that are set.
  repeated string fields = 4;
  // Only the fields in `fields`. A missing one is kept, an empty list clears.
  ForgeRepoSettings settings = 5;
  ForgeBranchRule rule = 6;
  // What the operation replaces or deletes.
  ForgeRepoSettings before_settings = 7;
  ForgeLiveRule before_rule = 8;
}

message ForgeApplyOperationResult {
  ForgeApplyOutcome outcome = 1;
  // Why, unless it is PLANNED or APPLIED.
  string detail = 2;
}

message ForgeLiveState {
  ForgeUpstreamIdentity upstream = 1;
  ForgeRepoSettings settings = 2;
  repeated ForgeLiveRule rules = 3;
  // "branch_rules" if the rules could not all be read.
  repeated string unknown = 4;
  google.protobuf.Timestamp fetched_at = 5;
  string fingerprint = 6;
  // Names of the settings that Combine keeps, but can't express.
  repeated string opaque_settings = 7;
}

message ForgeLiveRule {
  string id = 1;
  ForgeRuleOwnership ownership = 2;
  // Who defines it, for example the organization.
  string source = 3;
  ForgeBranchRule rule = 4;
  // Names of the fields that an update keeps, but Combine can't express.
  repeated string opaque_fields = 5;
  // What an update could not keep. Such a rule is never written.
  repeated string lossy = 6;
}

message ReconcileForgeApplyRequest {
  // Optional: ForgeLiveState.fingerprint of a state that was reviewed and is accepted,
  // although it doesn't show whether a write was made.
  string accept_live_fingerprint = 1;
}

message ReconcileForgeApplyResponse {
  ForgeApplyPlan plan = 1;
  repeated ForgeApplyOperationResult results = 2;
  ForgeLiveState live = 3;
  // Whether the repository takes another apply.
  bool resolved = 4;
}

// Additions to messages of forge.proto, once the migration exists.
//
// message ForgeDesired {
//   // A holder of repo:forge_admin approved that this revision locks Combine out.
//   bool allow_lockout = 7;
//   string allow_lockout_by = 8;
// }
```
