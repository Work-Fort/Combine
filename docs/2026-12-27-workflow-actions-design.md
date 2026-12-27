# Workflow Actions: Publishing, Opening and Merging Pull Requests for a Work Item

A service such as Flow publishes a branch, opens a pull request on the forge and merges through Combine. The contract is `combine/v1/workflow_action.proto` in Proto; its contract vectors run against the real handlers (`api_workflow_actions_test.go`).

## Who acts, and what is checked

The actor is whoever acts now. A Lead that uses the lasting access (forge grant) of a person acts as itself and is recorded as itself. Before each write, Combine checks:

1. the service's right for this one operation and team, and the actor's own rights (`delegation.Gate`);
2. the merge policy of the repository;
3. the grant: its revision and action, its owner's place in the team, whether the actor may use it;
4. on the forge: the account and its rights, and that the repository still has the same ID, owner and visibility;
5. the exact commit and target.

All of it is checked again when a call that waited in a queue runs.

**Agents.** Among agents, only a Lead of the repository's project can be acted for. Combine asks Hive's team directory (`GET /v1/directory/teams`, `lead_agent_ids` of exactly this project ID in exactly this team) on each call, when queued work runs, and once more right before each write. A stored copy counts only if Hive answers `304` to it at that moment. So:

- A Lead may be working on another project now. An agent that works on this project but isn't its Lead is refused with `DELEGATION_DENIED`.
- A Lead that was removed, disabled or moved while its work waited gets `CONSENT_MISSING`, and nothing is written. If Hive doesn't answer, it is `UNAVAILABLE` and can be tried again.
- An agent can read how its own operations ended also after it stopped being a Lead.
- `team:read` in Hive is enough. Combine doesn't read agent records: they have the names of projects, not their IDs.

## Operations

Each call is stored in `workflow_actions` before anything happens, under its `idempotency_key`. It is `PENDING`, `RUNNING`, `SUCCEEDED` or failed, and `POST .../operations/{id}/status` tells which to the same actor and work item. A call waits up to 20 seconds for the end; after that the answer has the operation in its present state.

- Repeating a call with the same key never writes twice. The same key with another body is `IDEMPOTENCY_CONFLICT`. After a failure that can go away, the same key tries again.
- Operations of one repository run one after the other.
- Publishing and opening the pull request are two operations. If the second fails, the branch stays.

**Lost answers.** Combine notes that it is about to write, then writes. If the answer is lost, or Combine stops, it looks for the result instead of writing again:

| Write | How it is found |
|---|---|
| Push | the branch is at the commit |
| New pull request | one between the two branches, by the account of the grant, opened since then |
| Merge on the forge | the pull request is merged at the expected head |
| Merge in Combine | the target branch has the merge since the noted commit |

Until it is found the answer is `OUTCOME_UNKNOWN`. If it still isn't there after two minutes, it didn't happen, and the same key may try again. If the head moved, it is `HEAD_CHANGED`. If the access is gone, so that nobody may look any more, it stays unknown.

## Publishing

- Exactly the reviewed commit is pushed, never with force: only forward, and only from where the branch was seen (`--force-with-lease` with the exact commit, after an ancestor check).
- The default branch of the forge, `main`, `master` and the branches that sync are never published. They change by a merge.
- `create_default_branch` is the one exception: the first push into a repository that Combine created empty with this grant. It needs `CREATE_REPOSITORY` and `PUSH_BRANCH`, and counts as a push to the main branch for the merge policy. If somebody was faster, it is `HEAD_CHANGED` and nothing is pushed.
- `policy_revision` is Flow's publication policy here. It is recorded and never refuses.
- Forks can't have a grant yet, so the target is always the repository of the grant.
- Title and text are sent as approved. Combine computes `content_sha256` again and refuses a difference. It only updates pull requests that the account of the grant opened.

## Merging

The order of the checks is: rights, `UPSTREAM_ONLY`, revision of the merge policy, merge policy, grant, head, review and checks. Then it merges with the forge's own condition on the head. A grant never passes the merge policy, and `HUMAN_ONLY` needs the person who started this merge, not a Lead with the person's access.

## Reviews and checks

`MERGE_POLICY_LEAD_APPROVES` needs a review of the exact commit and passed checks. This holds for merges into the main branch, by people and Leads, **on the older routes too** (`/pulls/{n}/merge` and `/upstream/prs/{n}/merge`).

**The review:**

- All routes, `workflow-actions/merge` included, need a recorded approval of exactly this commit by somebody other than the author of the pull request. `expected_head_sha` only names the commit and proves no review, and Flow doesn't yet guarantee one either. So the review must be recorded before Flow asks for the merge: on the forge for a pull request there, in Combine for one that is merged here.
- A review in Combine keeps the commit of the source branch at that moment (`pull_request_reviews.head_sha`). For a pull request on the forge, only its own reviews there count, from an owner, member or collaborator. A review of a pull request in Combine never counts for it, not even between the same branches at the same commit. If the reviews can't be read, nothing merges.
- The latest review of each person counts. If one asks for changes to this commit, nothing merges, on any of these routes.
- Reviews from before this version have no commit and don't count. Review again.

**The checks:**

- The checks that the branch rules of the forge require must be `success`, `neutral` or `skipped` for this commit.
- If the rules require none, every check that the commit has must have passed. Having none at all is fine.
- If the rules can't be read, or not in full, nothing merges: a passed check doesn't show that no required one is missing. The account must be allowed to read the rules, and a forge plan that doesn't show them blocks these merges.
- On GitHub, the rules are its rulesets and the older branch protection of the target branch (see [the forge port](2026-12-16-forge-port-design.md)). The checks of both are required, also for accounts that may bypass them on GitHub.
- To read the branch protection, the token needs GitHub's *Administration: read* permission, and its account must administer the repository. Rulesets alone don't need that. Without it, or if the plan has no branch protection for a private repository, nothing merges.
- A repository without an upstream has no checks.
- `workflow-actions/merge` wants the checks under every merge policy when it merges on the forge.

A missing review or check is `403` `merge_policy_denied`, or `MERGE_POLICY_DENIED` with a message that says which one. The same key works once it is there.

## Taking the right to publish away

`revoke-publication` takes everything but syncing out of a grant. A grant without syncing ends. It works for the owner of the grant also after they left the team, and with a merge policy that forbids everything, because it only takes something away. It is `SUCCEEDED` only when no write can happen any more, and `RUNNING` as long as a write that was sent could still arrive. Repeating the call shows the state now.

## Providers

All of this is written against the ports in `internal/domain/forge*.go`. `domain.ForgePRs` has three new methods: `CreatePullRequest`, `BranchHead` and `ListPullRequestReviews`. The shared suite in `forgetest` runs against the GitHub adapter and the fake.
