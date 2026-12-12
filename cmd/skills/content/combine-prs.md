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
