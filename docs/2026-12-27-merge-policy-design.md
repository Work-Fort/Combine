# Who May Merge: the Merge Policy of a Repository

Each repository can say who may merge into its main branch. Combine enforces it itself on every way to change that branch, because its routes can be called without Flow. The contract is `common/v1/merge_policy.proto` and `RepoMergePolicy` in `combine/v1/workflow_action.proto` in Proto.

It is not the choice of merge *methods* (`allow_squash_merge` and so on), which the code already calls merge policy (`SetMergePolicy`). In the code this one is the **merge ceiling** (`domain.MergeCeiling`).

## Policies

| Policy | Merge into the main branch | Push to the main branch | Publish to the upstream |
|---|---|---|---|
| Not set | usual rights | usual rights | usual rights |
| `MERGE_POLICY_LEAD_APPROVES` | a person or a Lead of the project, with the usual rights (needs a [review of the commit and passed checks](2026-12-27-workflow-actions-design.md#reviews-and-checks)) | a person or a Lead of the project, with the usual rights | main branch: a person or a Lead of the project, with the usual rights; other branches: usual rights |
| `MERGE_POLICY_HUMAN_ONLY` | a person with the usual rights | a person with the usual rights | main branch: a person with the usual rights; other branches: usual rights |
| `MERGE_POLICY_UPSTREAM_ONLY` | nobody, into any branch | nobody | nobody, any branch, deleting included |
| A value this version doesn't know | nobody, into any branch | nobody | nobody |

- **It is a ceiling and gives no rights.** The usual rights are checked as well, and nothing passes it: not `pr:merge`, not `repo:admin`, not a super admin, not `allow_trunk_push`.
- **A person** is somebody signed in directly through OIDC, whom Hive doesn't list as an agent. API keys, SSH keys and client certificates don't prove who holds them, so they never count, even if a person created them. Fields of a request, such as `on_behalf_of`, never count either.
- **A Lead** is an agent, proven by its certificate or by a key that it created, that Hive lists in `lead_agent_ids` of exactly the repository's project. The project must belong to one team, and the agent must be in it. Without a project only a person counts. The right to merge gives no right to push: a Lead who may push to the main branch has `repo:write` on it from another rule.
- **The main branch** is the default branch in Combine. With an upstream it is also the default branch there, `main`, `master` and everything in `upstream_public_branches`. If the upstream's default branch can't be read, every branch counts.
- **The sync from the upstream isn't a merge** and goes on. It copies whatever the upstream has, so under every policy but *not set* only a person may set, replace or clear `upstream_url`. A Lead with `repo:admin` can't.
- **The project decides who the Leads are**, so under every policy but *not set* only a person may link the repository to another project or to none. An agent could otherwise choose a project that it leads.

## Where it is enforced

`Backend.checkMergeCeiling` is the one check. It reads the policy from the database, not from a cache, and refuses if it can't.

- Local pull requests: `POST .../pulls/{number}/merge`. Under *human only*, `expected_head_sha` is required. It is checked whenever it is sent: `409 head_sha_mismatch` if the branch moved.
- Upstream pull requests: `POST .../upstream/prs/{number}/merge`, and deleting the merged branch.
- `git push` over HTTP and SSH, in the pre-receive hook. One refused ref refuses the whole push.
- `POST .../upstream/publish`, with or without `force_with_lease`, dry runs included, and `.../upstream/unpublish`.

For a Lead it asks Hive at that moment (`domain.ProjectLeadDirectory`), with `If-None-Match` and the ETag of the stored directory. Only a `304` for that ETag or a new directory counts. Work that waited in a queue is checked again when it runs.

The hook runs in a process of its own. The server first removes whatever its environment says about a caller and then passes one of `COMBINE_CALLER_IS_PERSON` and `COMBINE_CALLER_AGENT_ID`, or neither. If they are missing or contradict each other, the push counts as nobody's.

If Hive can't be asked, nothing is changed: `503` with the code `unavailable`, or a refused push. For queued work, `domain.QueuedLeadFailure` tells this (retryable, `UNAVAILABLE`) from a Lead who isn't one any more (permanent, `CONSENT_MISSING`).

A refusal is `403` with the code `merge_policy_denied`. `TestBranchWritersCheckMergeCeiling` reads the source and fails if a function changes a branch without the check.

## The first commit

As long as the default branch has no commit, every branch counts as the main branch, because the first one that is pushed becomes the default branch. So with *human only*, **only a person can make the first commit** of an empty repository: by pushing over HTTPS with their OIDC token. There is no exception for agents, because it would let an agent decide what the main branch starts with. Where an agent should start the repository, set *human only* after its first push.

## Reading and setting it

- `GET /api/v1/provisioning/repos/{repo_id}/merge-policy` needs `repo:read`.
- `PUT /api/v1/provisioning/repos/{repo_id}/merge-policy` with `merge_policy` and `expected_revision` needs a person who administers the repository, signed in directly. Nobody can do it for somebody else.
- `Repo` has `id`, `merge_policy` and `merge_policy_revision`; the last two are left out when no policy was ever set.

Refusals are a `ProvisioningError`:

| Case | Answer |
|---|---|
| No such repository, or not allowed (the answer doesn't say which) | 403 `DELEGATION_DENIED` |
| `merge_policy` missing or unknown, or a malformed body | 400 `INVALID_CONTEXT` |
| `expected_revision` missing or not the current one (0 if never set) | 409 `POLICY_REVISION_STALE` |
| The database can't be read or written | 503 `UNAVAILABLE` |

Changes are logged with the person, the old and the new policy (`audit=merge_policy`). `030_merge_ceiling.sql` adds the columns to `repos`. Only `SetMergeCeiling` writes them: other updates of a repository leave them alone, so that saving an older copy can't undo a change.

## What it doesn't cover

- **Direct rights on GitHub.** Combine only controls what goes through Combine. Somebody with write access to the GitHub repository can merge or push there, and the sync brings the result in. Set up branch protection or a ruleset on GitHub as well, and give agents no direct GitHub rights.
- **Deleting the repository.** A caller with `repo:admin` can delete it and create another one with the same name. That one has a new ID and no policy.
- **Access to the server's disk or database.**
