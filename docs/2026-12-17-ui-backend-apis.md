# UI backend APIs: structured diffs, refs, commits, compare

Read APIs for the Combine web UI. All are additive; existing responses keep
their fields and defaults.

## Answers in wire form

The routes that Flow calls answer with the messages of
`workfort/combine/v1/repo_api.proto`, as ProtoJSON with snake_case names:
issues, issue comments, `/repos/{repo}/pulls` (list, get, create, update,
merge), `/upstream/publish`, `/ci/checks`, the JSON form of
`/ci/jobs/{id}/log`, `/upstream/prs` (list, get, update, review, merge, close), and `/upstream/issues`
(list, get, comment, close, reopen; `upstream_issues.proto`).

- 64-bit integers are strings: `number`, comment and review `id`, `check_id`,
  `run_id`, `job_id`, `pr`, `local_pull_requests_merged`. Counts, such as
  `summary.failed`, stay numbers.
- Empty strings, zeros, `false` and empty lists are left out. `mergeable` is
  sent when known, also when `false`.
- Lists of issues, comments and pull requests are still JSON arrays, of these
  messages. Times are in UTC.
- Errors are unchanged, and so are the routes without a message in Proto, such
  as `GET /pulls`, reviews, diffs, commits, files, and CI re-runs, cancels and
  dispatches.

## Structured diff JSON

Shared by local pull request diffs, compare diffs, single-commit diffs and
upstream pull request diffs (`domain.StructuredDiff`):

```json
{
  "base_sha": "…", "head_sha": "…", "merge_base_sha": "…",
  "truncated": false, "total_files": 2,
  "files": [{
    "path": "b.txt", "old_path": "a.txt", "status": "renamed",
    "is_binary": false, "is_truncated": false, "additions": 1, "deletions": 1,
    "old_sha": "…", "new_sha": "…",
    "hunks": [{
      "header": "@@ -1,3 +1,3 @@ func x", "old_start": 1, "old_lines": 3, "new_start": 1, "new_lines": 3,
      "lines": [{"type": "context", "old_line": 1, "new_line": 1, "content": "a"},
                {"type": "del", "old_line": 2, "content": "b"},
                {"type": "add", "new_line": 2, "content": "c"}]
    }]
  }]
}
```

- `status` is `added`, `modified`, `deleted` or `renamed` (copies are `added`
  with `old_path`). `content` has no sigil and no line break.
- Nothing is dropped silently. A file over a cap keeps its counts, gets
  `is_truncated: true` and no hunks; `truncated` is set on the diff. Files
  beyond the file cap are counted in `total_files` only.
- Default caps: 1000 files, 3000 lines / 512 KiB per file, 20000 lines /
  4 MiB per diff. `?path=<file>` scopes a diff to one file (new or old path);
  `?path=<file>&full=true` loads it up to 50000 lines / 10 MiB.

## Endpoints

| Route | Capability | Notes |
| --- | --- | --- |
| `GET /repos/{repo}/pulls/{n}/diff` | `pr:read` | `text/plain` by default; JSON with `?format=json` or `Accept: application/json` (preferred over `text/plain`). |
| `GET /repos/{repo}/pulls/{n}` | `pr:read` | Adds `base_sha`, `head_sha`, `merge_base_sha`. |
| `GET /repos/{repo}/pulls/{n}/files` | `pr:read` | Adds `old_path`, `is_binary`, `is_truncated`. |
| `GET /repos/{repo}/blobs/lines?ref=&path=&start=&end=` | `repo:read` | At most 500 lines; `ref` defaults to the default branch. |
| `GET /repos/{repo}/branches` | `repo:read` | `[{name, sha, is_default}]` |
| `GET /repos/{repo}/tags` | `repo:read` | `[{name, sha}]`, annotated tags peeled. |
| `GET /repos/{repo}/paths?ref=&q=&limit=` | `repo:read` | `{ref, commit_sha, paths, truncated}`: the files in all folders, without submodules. `q` keeps the paths that contain it (case-insensitive); limit 500, max 5000; `truncated` when more files match. |
| `GET /repos/{repo}/commits?ref=&path=&page=&limit=` | `repo:read` | `{ref, page, limit, has_more, commits}`; limit 30, max 100. With `path`, only commits that changed this file or folder. |
| `GET /repos/{repo}/commits/{sha}` | `repo:read` | `{commit, diff}` against the first parent or the empty tree. |
| `GET /repos/{repo}/compare?base=&head=&mode=` | `repo:read` | `base` defaults to the default branch, `mode` to `three_dot` (422 `no_merge_base` without common history); lists up to 250 commits plus `total_commits`. |
| `GET /pulls?status=&repo=&q=&page=&limit=` | `pr:read` per repo | Pull requests of every readable repository, newest update first; entries carry `repo`. `status` open (default), closed, merged or all; `repo` keeps one repository; `q` keeps pull requests whose title, source or target branch or author username contains it (case-insensitive); limit 50, max 200. Open entries carry their branch tips as `base_sha`/`head_sha`, as `GET /repos/{repo}/pulls/{n}` does. Entries also carry `review_state` (changes_requested when a reviewer's latest verdict asks for changes, else approved, else commented; absent without reviews). Open entries of repositories with a GitHub upstream that the caller may `repo:read` carry `ci_state`, the summary of the head's forge checks: failing when a check failed, else pending, else success; `unknown` when Combine has not read them from the forge yet or cannot, absent when the commit has no checks. The list never waits for the forge: it carries the last known state, and unknown or outdated ones (finished states after 10 minutes, failing and check-less ones after 2, pending after 30 seconds) are refreshed in the background for the next request. `GET /repos/{repo}/ci/checks` and workflow runs seen by the upstream poller refresh them too, and they are stored in the database across restarts. The body stays a JSON array; the `X-Total-Count` header holds the number of matches across all pages. |
| `GET /repos/{repo}/upstream/prs/{n}/diff` | `pr:read` | Local three-dot diff when both commits are synced, else built from the forge's per-file patches. |

`GET /repos` and `GET /repos/{repo}` add `default_branch`.

## Persisted pull request commits

Merging or closing a pull request stores the target and source tips
(`pull_requests.base_sha`, `head_sha`; migration 018), so diffs, files and
SHAs of merged or closed pull requests keep working after the source branch
is deleted. Reopening clears them; open pull requests always use the live
branch tips.
