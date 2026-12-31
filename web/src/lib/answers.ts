// SPDX-License-Identifier: Apache-2.0
// Readers of the repository API's answers in wire form (workfort.combine.v1,
// repo_api.proto): 64-bit integers are strings, and empty strings, zeros,
// false and empty lists are left out. They give the shapes of ../types, and
// read plain JSON with numbers too.
import type {
  ForgeCheck,
  ForgeChecks,
  ForgeIssue,
  ForgeIssueComment,
  ForgeIssueList,
  ForgeJobLog,
  ForgePR,
  ForgePRList,
  IdentityRef,
  Issue,
  IssueComment,
  PullRequest,
  RedeliverFailedResult,
  RedeliverResult,
  Webhook,
} from '../types';

/** T as it may arrive: any field can be absent, and a number can be a string. */
export type Wire<T> = T extends number
  ? number | string
  : T extends (infer U)[]
    ? Wire<U>[]
    : T extends object
      ? { [K in keyof T]?: Wire<T[K]> }
      : T;

const int = (v: number | string | undefined): number => Number(v ?? 0);
const optInt = (v: number | string | undefined): number | undefined => (v === undefined ? undefined : Number(v));

const user = (u: Wire<IdentityRef> | undefined): IdentityRef => ({ id: u?.id ?? '', username: u?.username ?? '' });

export function readPullRequest(a: Wire<PullRequest>): PullRequest {
  return {
    ...a,
    number: int(a.number),
    title: a.title ?? '',
    body: a.body ?? '',
    source_branch: a.source_branch ?? '',
    target_branch: a.target_branch ?? '',
    status: a.status ?? 'open',
    author: user(a.author),
    merged_by: a.merged_by && user(a.merged_by),
    created_at: a.created_at ?? '',
    updated_at: a.updated_at ?? '',
  };
}

export const readPullRequests = (a: Wire<PullRequest>[]): PullRequest[] => a.map(readPullRequest);

export function readForgePR(a: Wire<ForgePR>): ForgePR {
  return {
    ...a,
    number: int(a.number),
    title: a.title ?? '',
    body: a.body ?? '',
    state: a.state ?? '',
    merged: a.merged ?? false,
    draft: a.draft ?? false,
    author: a.author ?? '',
    source_branch: a.source_branch ?? '',
    target_branch: a.target_branch ?? '',
    head_sha: a.head_sha ?? '',
    base_sha: a.base_sha ?? '',
    url: a.url ?? '',
  };
}

export function readForgePRList(a: Wire<ForgePRList>): ForgePRList {
  return {
    repo: a.repo ?? '',
    upstream: a.upstream ?? '',
    state: a.state ?? '',
    pull_requests: (a.pull_requests ?? []).map(readForgePR),
  };
}

export function readIssue(a: Wire<Issue>): Issue {
  return {
    number: int(a.number),
    title: a.title ?? '',
    body: a.body ?? '',
    status: a.status ?? 'open',
    author: user(a.author),
    labels: a.labels ?? [],
    created_at: a.created_at ?? '',
    updated_at: a.updated_at ?? '',
  };
}

export const readIssues = (a: Wire<Issue>[]): Issue[] => a.map(readIssue);

export function readIssueComment(a: Wire<IssueComment>): IssueComment {
  return { id: int(a.id), author: user(a.author), body: a.body ?? '', created_at: a.created_at ?? '' };
}

export const readIssueComments = (a: Wire<IssueComment>[]): IssueComment[] => a.map(readIssueComment);

export function readForgeIssueComment(a: Wire<ForgeIssueComment>): ForgeIssueComment {
  return { id: int(a.id), author: a.author ?? '', body: a.body ?? '', created_at: a.created_at ?? '' };
}

export function readForgeIssue(a: Wire<ForgeIssue>): ForgeIssue {
  return {
    number: int(a.number),
    title: a.title ?? '',
    body: a.body ?? '',
    state: a.state ?? '',
    author: a.author ?? '',
    labels: a.labels ?? [],
    url: a.url ?? '',
    created_at: a.created_at ?? '',
    updated_at: a.updated_at ?? '',
    comments: (a.comments ?? []).map(readForgeIssueComment),
  };
}

export function readForgeIssueList(a: Wire<ForgeIssueList>): ForgeIssueList {
  return { issues: (a.issues ?? []).map(readForgeIssue), next_cursor: a.next_cursor ?? '' };
}

function readForgeCheck(a: Wire<ForgeCheck>): ForgeCheck {
  return {
    ...a,
    name: a.name ?? '',
    state: a.state ?? '',
    status: a.status ?? '',
    check_id: int(a.check_id),
    run_id: optInt(a.run_id),
    job_id: optInt(a.job_id),
  };
}

export function readForgeChecks(a: Wire<ForgeChecks>): ForgeChecks {
  const s = a.summary ?? {};
  return {
    repo: a.repo ?? '',
    upstream: a.upstream ?? '',
    sha: a.sha ?? '',
    summary: { total: int(s.total), passed: int(s.passed), failed: int(s.failed), pending: int(s.pending), other: int(s.other) },
    checks: (a.checks ?? []).map(readForgeCheck),
  };
}

export function readForgeJobLog(a: Wire<ForgeJobLog>): ForgeJobLog {
  const job = a.job ?? {};
  return {
    repo: a.repo ?? '',
    job: { ...job, id: int(job.id), run_id: int(job.run_id), name: job.name ?? '', status: job.status ?? '' },
    steps: (a.steps ?? []).map((s) => ({ ...s, number: int(s.number), name: s.name ?? '', status: s.status ?? '' })),
    full: a.full ?? false,
    log: a.log ?? '',
    excerpt: a.excerpt ?? [],
    truncated: a.truncated ?? false,
  };
}

export const readWebhooks = (a: Wire<Webhook>[]): Webhook[] =>
  a.map((w) => ({
    id: int(w.id),
    url: w.url ?? '',
    events: w.events ?? [],
    content_type: w.content_type ?? '',
    format: w.format ?? '',
    active: w.active ?? false,
    created_at: w.created_at ?? '',
    updated_at: w.updated_at ?? '',
  }));

export const readRedeliverResult = (a: Wire<RedeliverResult>): RedeliverResult => ({
  success: a.success ?? false,
  response_status: int(a.response_status),
  error: a.error ?? '',
});

export const readRedeliverFailedResult = (a: Wire<RedeliverFailedResult>): RedeliverFailedResult => ({
  sent: int(a.sent),
  failed: int(a.failed),
  remaining: int(a.remaining),
});
