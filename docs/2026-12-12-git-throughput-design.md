# High-Throughput Agent Git Optimizations Design

**Goal:** Eliminate ref-lock contention, inline garbage-collection stalls, and redundant packfile work when concurrent agents push, fetch, and merge pull requests against Combine repositories.

All behavior is configurable via generic CLI flags, `COMBINE_*` environment variables, or config YAML.

---

## 1. Slice 3a — Atomic CAS `update-ref` & `reftable` Ref Storage

### Compare-and-Swap PR Merges (`internal/infra/git/merge.go`)
- Previously, `MergeBranches` and `SquashBranches` ran `git merge-tree --write-tree base head` before reading `baseHash`/`headHash` and updated the base ref unconditionally via `git update-ref refs/heads/<base> <new>`.
- Under concurrent merges or pushes, a competing advance on the base branch could be silently overwritten.
- **Change:**
  1. Resolve `baseHash` and `headHash` first via `ShowRefVerify`, then run `git merge-tree --write-tree <baseHash> <headHash>` and `git commit-tree` against that consistent snapshot.
  2. Update the target ref with `git update-ref refs/heads/<base> <new> <baseHash>` (`updateRefCAS`).
  3. On CAS failure or stale-ref error, return typed `git.ErrRefConflict`, which `handleMergePullRequest` maps to HTTP `409 Conflict` so callers can retry safely.

### `reftable` Ref Storage (`--git-ref-format`)
- Eliminates `packed-refs` global lock contention and `O(refs)` rewrites during high-concurrency branch/PR traffic.
- Configured via `--git-ref-format` / `COMBINE_GIT_REF_FORMAT` / `git.ref_format` (default `"reftable"`, accepted values `"reftable"` or `"files"`). Requires Git >= 2.45 for `--ref-format=reftable` and Git >= 2.46 for `git refs migrate`.
- New bare repositories created by `CreateRepository` initialize with `git init --bare --ref-format=<format>`.
- Imported/cloned repositories (`ImportRepository`) migrate to the configured ref format via `git refs migrate --ref-format=<format>`.
- Operators can migrate existing repositories offline or online via:
  ```sh
  combine admin migrate-refs --repo <name> [--format reftable|files] [--apply-config=true]
  combine admin migrate-refs --all [--format reftable|files] [--apply-config=true]
  ```

---

## 2. Slice 3b — High-Throughput Git Serve Tuning

- Decouples heavy object/pack housekeeping from latency-sensitive `git-receive-pack` and `git-upload-pack` requests:
  - Per-invocation `-c` flags in `internal/infra/gitutil/service.go` (`ServeGitConfigArgs()`):
    - `receive.autogc=false`, `gc.auto=0`, `maintenance.auto=false` (never stall pushes on auto-GC)
    - `core.commitGraph=true`, `fetch.writeCommitGraph=false`
    - `core.multiPackIndex=true`
    - `pack.useBitmaps=true`, `pack.useBitmapBoundaryTraversal=true`, `pack.allowPackReuse=false` (in git 2.47.3 `multi` can crash `pack-objects` or send a broken pack on full clones; maintenance changes a stored `multi` to `false`)
    - `uploadpack.allowFilter=true`, `uploadpack.allowAnySHA1InWant=true`, `receive.advertisePushOptions=true`
  - Persisted via `git config --local` (never rewriting raw `config` via `go-git`'s encoder so `[extensions] refstorage = reftable` stays intact) on repository initialization, import, and `admin migrate-refs`: the above keys plus `repack.writeBitmaps=true`, `pack.writeBitmapHashCache=true`, and `pack.writeBitmapLookupTable=true`.

---

## 3. Slice 3c — Background `git maintenance` Job & Metrics

- Registered in `internal/infra/jobs/maintenance.go` (`"git-maintenance"`):
  - Configured via `--git-maintenance-schedule` (`COMBINE_JOBS_MAINTENANCE`, default `"@every 1h"`, `"disabled"`/`"off"` skips scheduling) and `--git-maintenance-workers` (`COMBINE_JOBS_MAINTENANCE_WORKERS`, default `2`).
  - Uses an atomic overlap guard so slow runs never pile up across cron ticks.
  - Per bare repository (`RunRepoMaintenance`):
    1. Runs `git -c maintenance.auto=false maintenance run --task=commit-graph --task=loose-objects --task=incremental-repack --task=pack-refs` (handles commit-graph chains, loose object packing, incremental geometric repacks, and reftable compaction).
    2. When packfiles and refs exist, runs `git -c pack.writeBitmapHashCache=true -c pack.writeBitmapLookupTable=true multi-pack-index write --bitmap`.
- Exposes Prometheus metrics on the stats server (`/metrics`):
  - `combine_git_maintenance_runs_total{result="success|error|skipped"}`
  - `combine_git_maintenance_duration_seconds`
  - `combine_git_maintenance_in_progress`
