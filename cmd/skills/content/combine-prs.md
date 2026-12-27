---
name: combine-prs
description: Pull request workflow, diff/file inspection, inline reviews, and atomic CAS merge retry semantics.
---

# Pull Request & Merge Workflow

1. **Inspect PR state and changes:**
   ```sh
   combine prs get org/repo 42 --json
   combine prs files org/repo 42
   combine prs diff org/repo 42
   combine prs commits org/repo 42
   ```

2. **Submit line-level review feedback:**
   ```sh
   combine reviews submit org/repo 42 \
     --state changes_requested \
     --body "Two small items inline." \
     --comment "internal/pkg/foo.go:88:right:Propagate context cancellation"
   ```

3. **Merge cleanly (atomic CAS ref update):**
   - Combine resolves the base branch commit hash before running `git merge-tree --write-tree` and updates the ref with compare-and-swap `git update-ref refs/heads/<base> <new> <old>`.
   - If the base branch moved concurrently during merge, Combine leaves the competing commit intact and returns HTTP `409 Conflict` (`target branch moved concurrently, retry merge`).
   - Re-check conflicts and retry safely:
     ```sh
     combine prs merge org/repo 42 --method merge
     ```
   - `403 merge_policy_denied`: the repository lets only a person (or nobody) merge. No right passes this, so don't retry: ask a person to merge.
   - `--head-sha <full-sha>` merges only if the source branch is still there; otherwise `409 head_sha_mismatch`.

# Upstream (GitHub) Pull Requests

Pull requests opened on a repository's GitHub upstream (Dependabot, external
contributors) are handled through Combine, which uses the repository's upstream
token. Reading needs `pr:read`; `update`, `review` and `close` need `pr:write`, `merge`
needs `pr:merge`, on the pull request's target branch.

1. **Inspect:**
   ```sh
   combine upstream prs list org/repo --state open
   combine upstream prs get org/repo 12 --json   # note head_sha
   combine ci checks org/repo --pr 12
   ```

2. **Review, pinned to the head you read:**
   ```sh
   combine upstream prs review org/repo 12 --event approve --head-sha <sha>
   combine upstream prs review org/repo 12 --event request-changes --body "Please pin the version."
   ```

3. **Merge, pinned to the reviewed head:**
   ```sh
   combine upstream prs merge org/repo 12 --head-sha <full-sha> --delete-branch
   ```
   - `409 head_sha_mismatch` (with the actual `head_sha`): the PR moved, or was merged at another head. Re-review.
   - `409 not_mergeable`: draft, closed, conflicts, failing checks or branch protection.
   - `403 merge_policy_denied`: only a person, or only the upstream's maintainers, may merge. Don't retry.
   - `400 merge_method_not_allowed`: pick a method the repository allows (default: first of merge, squash, rebase).
   - `424 forge_access_denied`: the upstream token lacks `pull_requests:write` (or `contents:write` to delete branches).
   - Retrying a merge that went through returns `already_merged: true`. Auto-sync repositories sync the base branch right after (`base_synced`).

4. **Close without merging:**
   ```sh
   combine upstream prs close org/repo 12 --comment "Superseded by #13"
   ```

5. **Change the base branch, title or body:**
   ```sh
   combine upstream prs update org/repo 12 --base master
   combine upstream prs update org/repo 12 --title "New title" --body "New description"
   ```
   - Fields you leave out stay as they are; `--body ""` clears the body.
   - `--base` needs `pr:write` on the new base branch too. `403 forbidden` names the branch.
   - `400 invalid_request`: nothing to change, or GitHub refused it (no such branch, or a new base for a closed pull request).

Review bodies, comments and commit messages are posted verbatim. `--on-behalf-of`
(or the `X-WorkFort-Actor` header) is recorded in Combine's audit log only.
