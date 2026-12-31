// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { readForgeIssue, readForgeIssueList, readIssue, readIssueComment } from '../src/lib/answers';
import { readForgeChecks, readForgeJobLog, readForgePR, readForgePRList, readPullRequest, readPullRequests } from '../src/lib/answers';

describe('answers in wire form', () => {
  it('reads a pull request', () => {
    const pr = readPullRequest({
      number: '7',
      title: 'T',
      source_branch: 'f',
      target_branch: 'main',
      status: 'merged',
      mergeable: false,
      author: { id: 'u1', username: 'alice' },
      merged_by: { id: 'u2' },
      created_at: '2026-12-23T10:00:00Z',
      updated_at: '2026-12-23T10:00:00Z',
      head_sha: 'abc',
    });
    expect(pr).toMatchObject({ number: 7, body: '', status: 'merged', mergeable: false, merged_by: { id: 'u2', username: '' }, head_sha: 'abc' });
    expect(pr.merged_at).toBeUndefined();
    expect(readPullRequests([{ number: '2' }, { number: 3 }]).map((p) => p.number)).toEqual([2, 3]);
    expect(readPullRequest({ number: '2' }).mergeable).toBeUndefined();
  });

  it('reads issues and their comments', () => {
    expect(readIssue({ number: '4', title: 'T', status: 'in_progress', author: { username: 'alice' } })).toMatchObject({
      number: 4,
      body: '',
      status: 'in_progress',
      author: { id: '', username: 'alice' },
      labels: [],
    });
    expect(readIssueComment({ id: '9', body: 'Hi' })).toMatchObject({ id: 9, body: 'Hi', author: { username: '' } });
    expect(readForgeIssue({ number: '5', state: 'open', comments: [{ id: '1', author: 'octo' }] })).toMatchObject({
      number: 5,
      comments: [{ id: 1, author: 'octo', body: '' }],
    });
    expect(readForgeIssueList({})).toEqual({ issues: [], next_cursor: '' });
  });

  it('reads upstream pull requests', () => {
    expect(readForgePR({ number: '42', state: 'open', author: 'octo', mergeable: false })).toMatchObject({
      number: 42,
      state: 'open',
      merged: false,
      draft: false,
      body: '',
      mergeable: false,
    });
    expect(readForgePRList({ repo: 'app', state: 'open' }).pull_requests).toEqual([]);
    expect(readForgePRList({ pull_requests: [{ number: '1', draft: true }] }).pull_requests[0]).toMatchObject({ number: 1, draft: true });
  });

  it('reads checks: one that is not from GitHub Actions has no run or job', () => {
    const c = readForgeChecks({
      sha: 'abc',
      summary: { total: 2, passed: 1, failed: 1 },
      checks: [
        { name: 'test', state: 'failure', check_id: '2', run_id: '90000000001', job_id: '5' },
        { name: 'ext', state: 'success', check_id: '3' },
      ],
    });
    expect(c.summary).toEqual({ total: 2, passed: 1, failed: 1, pending: 0, other: 0 });
    expect(c.checks[0]).toMatchObject({ check_id: 2, run_id: 90000000001, job_id: 5 });
    expect(c.checks[1].run_id).toBeUndefined();
    expect(c.checks[1].job_id).toBeUndefined();
    expect(readForgeChecks({ sha: 'abc', summary: {} })).toMatchObject({ checks: [], summary: { total: 0 } });
  });

  it('reads a job log', () => {
    expect(readForgeJobLog({ repo: 'app', job: { id: '5', run_id: '9', name: 'test' }, steps: [{ number: 1, name: 'Set up' }] })).toEqual({
      repo: 'app',
      job: { id: 5, run_id: 9, name: 'test', status: '' },
      steps: [{ number: 1, name: 'Set up', status: '' }],
      full: false,
      log: '',
      excerpt: [],
      truncated: false,
    });
  });

  it('still reads plain JSON', () => {
    const plain = { repo: 'a', upstream: 'b', sha: 'c', summary: { total: 1, passed: 1, failed: 0, pending: 0, other: 0 }, checks: [{ name: 'x', state: 'success', status: 'completed', check_id: 1, run_id: 2, job_id: 3 }] };
    expect(readForgeChecks(plain)).toEqual(plain);
  });
});
