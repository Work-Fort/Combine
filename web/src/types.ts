// SPDX-License-Identifier: Apache-2.0
// Response shapes of the Combine REST API (internal/infra/httpapi).

export interface Repo {
  name: string;
  description: string;
  project_name: string;
  private: boolean;
  mirror: boolean;
  hidden: boolean;
  upstream_url?: string;
  upstream_sync_mode?: string;
  upstream_last_sync_at?: string;
  upstream_last_sync_status?: string;
  upstream_last_sync_error?: string;
  allow_squash_merge: boolean;
  allow_merge_commit: boolean;
  allow_rebase_merge: boolean;
  created_at: string;
  updated_at: string;
  default_branch?: string;
  /** The addresses to clone from. Older servers don't send them. */
  http_url?: string;
  ssh_url?: string;
}

/** The caller (GET /user), as far as the UI needs it. */
export interface CurrentUser {
  username?: string;
  /** The caller may manage the policy and the server settings. */
  policy_admin: boolean;
}

export interface IdentityRef {
  id: string;
  username: string;
}

export type PullStatus = 'open' | 'closed' | 'merged';

export interface PullRequest {
  number: number;
  title: string;
  body: string;
  source_branch: string;
  target_branch: string;
  status: PullStatus;
  merge_method?: string;
  mergeable?: boolean;
  author: IdentityRef;
  merged_by?: IdentityRef;
  created_at: string;
  updated_at: string;
  merged_at?: string;
  closed_at?: string;
  base_sha?: string;
  head_sha?: string;
  merge_base_sha?: string;
}

export interface RepoPullRequest extends PullRequest {
  repo: string;
  /** Sum of the reviews; absent without reviews. */
  review_state?: ReviewState;
  /** CI summary of an open pull request's head on the upstream forge; absent without checks. */
  ci_state?: CIState;
}

/** The summarized CI state of a commit; unknown until Combine has read it from the forge. */
export type CIState = 'success' | 'failing' | 'pending' | 'unknown';

export interface Commit {
  sha: string;
  short_sha?: string;
  message: string;
  author: string;
  author_email?: string;
  date: string;
  parents?: string[];
}

export interface Branch {
  name: string;
  sha: string;
  is_default: boolean;
}

export interface Tag {
  name: string;
  sha: string;
}

export interface CommitList {
  ref: string;
  page: number;
  limit: number;
  has_more: boolean;
  commits: Commit[];
}

export type LineType = 'context' | 'add' | 'del';

export interface DiffLine {
  type: LineType;
  old_line?: number;
  new_line?: number;
  content: string;
}

export interface DiffHunk {
  header: string;
  old_start: number;
  old_lines: number;
  new_start: number;
  new_lines: number;
  lines: DiffLine[];
}

export type FileStatus = 'added' | 'modified' | 'deleted' | 'renamed';

export interface DiffFile {
  path: string;
  old_path?: string;
  status: FileStatus;
  is_binary: boolean;
  is_truncated: boolean;
  additions: number;
  deletions: number;
  old_sha?: string;
  new_sha?: string;
  hunks?: DiffHunk[] | null;
}

export interface StructuredDiff {
  base_sha?: string;
  head_sha?: string;
  merge_base_sha?: string;
  truncated: boolean;
  total_files: number;
  files: DiffFile[];
}

export interface CommitDetail {
  commit: Commit;
  diff: StructuredDiff;
}

export interface Compare {
  base_ref: string;
  head_ref: string;
  mode: 'three_dot' | 'two_dot';
  base_sha: string;
  head_sha: string;
  merge_base_sha?: string;
  total_commits: number;
  commits: Commit[];
  diff: StructuredDiff;
}

export interface BlobLines {
  ref: string;
  resolved_sha: string;
  path: string;
  total_lines: number;
  is_binary: boolean;
  eof: boolean;
  lines: { line: number; content: string; truncated?: boolean }[];
}

export type ReviewState = 'approved' | 'changes_requested' | 'commented';
export type Side = 'left' | 'right';

export interface ReviewComment {
  id: number;
  path: string;
  line: number;
  side: Side;
  body: string;
  created_at: string;
}

export interface Review {
  id: number;
  author: IdentityRef;
  state: ReviewState;
  body: string;
  comments: ReviewComment[] | null;
  created_at: string;
}

export interface ForgePR {
  number: number;
  title: string;
  body: string;
  state: string;
  merged: boolean;
  draft: boolean;
  author: string;
  source_branch: string;
  target_branch: string;
  head_sha: string;
  base_sha: string;
  merge_sha?: string;
  url: string;
  head_repo?: string;
  mergeable?: boolean;
  mergeable_state?: string;
  created_at?: string;
  updated_at?: string;
  merged_at?: string;
}

export interface ForgePRList {
  repo: string;
  upstream: string;
  state: string;
  pull_requests: ForgePR[];
}

export type IssueStatus = 'open' | 'in_progress' | 'closed';

export interface Issue {
  number: number;
  title: string;
  body: string;
  status: IssueStatus;
  author: IdentityRef;
  labels: string[];
  created_at: string;
  updated_at: string;
}

export interface IssueComment {
  id: number;
  author: IdentityRef;
  body: string;
  created_at: string;
}

/** An issue on the upstream forge. */
export interface ForgeIssue {
  number: number;
  title: string;
  body: string;
  state: string;
  author: string;
  labels: string[];
  url: string;
  created_at: string;
  updated_at: string;
  /** Only the answer for a single issue has them. */
  comments: ForgeIssueComment[];
}

export interface ForgeIssueComment {
  id: number;
  author: string;
  body: string;
  created_at: string;
}

export interface ForgeIssueList {
  issues: ForgeIssue[];
  /** Empty on the last page. */
  next_cursor: string;
}

export interface ForgeCheck {
  name: string;
  state: string;
  status: string;
  conclusion?: string;
  check_id: number;
  run_id?: number;
  job_id?: number;
  html_url?: string;
  app?: string;
  started_at?: string;
  completed_at?: string;
}

export interface ForgeChecks {
  repo: string;
  upstream: string;
  sha: string;
  summary: { total: number; passed: number; failed: number; pending: number; other: number };
  checks: ForgeCheck[];
}

export interface ForgeJobLog {
  repo: string;
  job: { id: number; run_id: number; name: string; status: string; conclusion?: string; html_url?: string };
  steps: { number: number; name: string; status: string; conclusion?: string }[];
  full: boolean;
  log: string;
  excerpt: string[] | null;
  truncated: boolean;
}

/** A repository of container images in a Factory registry. */
export interface ImageRepository {
  factory_id: string;
  image_repo_id: string;
  namespace_id: string;
  name: string;
  full_name: string;
}

export interface ImageRepositoryList {
  repositories: ImageRepository[];
}

export interface ImageTag {
  name: string;
  pull_ref: string;
  /** It can't be moved or deleted. */
  protected: boolean;
}

export interface ImagePlatform {
  digest: string;
  os: string;
  architecture: string;
  variant: string;
  size_bytes: number;
}

/** What the client that pushed an image wrote about it. Nobody checked it. */
export interface UntrustedClientMetadata {
  annotations: Record<string, string>;
  labels: Record<string, string>;
  import_source_ref?: string;
  import_source_digest?: string;
}

export interface ContainerImage {
  factory_id: string;
  image_repo_id: string;
  namespace_id: string;
  digest: string;
  media_type: string;
  size_bytes: number;
  pushed_at?: string;
  pushed_by: string;
  pull_ref: string;
  tags: ImageTag[];
  platforms: ImagePlatform[];
  client_metadata?: UntrustedClientMetadata;
}

export interface ContainerImagePage {
  images: ContainerImage[];
  next_page_token: string;
}

/** What Combine verified about the build that published an image. */
export interface BuildReceipt {
  receipt_id: string;
  commit_sha: string;
  build_job_id: string;
  attempt: number;
  workflow_ref: string;
  workflow_revision: string;
  builder_identity: string;
  factory_id: string;
  image_repo_id: string;
  namespace_id: string;
  digest: string;
  verified_at?: string;
}

/** A webhook of a repository (RepoWebhook). */
export interface Webhook {
  id: number;
  url: string;
  events: string[];
  content_type: string;
  format: string;
  active: boolean;
  created_at: string;
  updated_at: string;
}

/** The outcome of sending one delivery again. The receiver may have refused it. */
export interface RedeliverResult {
  success: boolean;
  /** HTTP status of the receiver, 0 without an answer. */
  response_status: number;
  error: string;
}

/** What became of the failed deliveries that were sent again. */
export interface RedeliverFailedResult {
  sent: number;
  failed: number;
  /** Left for another call. */
  remaining: number;
}
