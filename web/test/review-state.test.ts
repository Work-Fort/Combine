// SPDX-License-Identifier: Apache-2.0
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { markViewed, syncReviewState, viewedAt, type Draft, type ReviewState } from '../src/lib/review-state';

const PATH = '/repos/org/r/pulls/3/review-state';
const draft = (id: string): Draft => ({ id, path: 'a.ts', side: 'right', line: 4, body: id });
const add = (id: string) => (s: ReviewState) => ({ ...s, drafts: [...s.drafts, draft(id)] });
const settle = () => new Promise((r) => setTimeout(r));

interface Call {
  method: string;
  url: string;
  body?: unknown;
  answer: (body?: unknown, status?: number) => Promise<unknown>;
}
let calls: Call[];
let shown: ReviewState[];
const last = () => shown.at(-1)!;
const ids = (s: ReviewState) => s.drafts.map((d) => d.id);
const sent = (call: Call) => ((call.body as { drafts?: { id: string }[] }).drafts ?? []).map((d) => d.id);

beforeEach(() => {
  calls = [];
  shown = [];
  vi.stubGlobal('fetch', (url: string, init: RequestInit) =>
    new Promise<Response>((resolve) => {
      calls.push({
        method: init.method!,
        url,
        body: init.body ? JSON.parse(init.body as string) : undefined,
        answer: (body = {}, status = 200) => {
          resolve(new Response(JSON.stringify(body), { status }));
          return settle();
        },
      });
    }),
  );
});
afterEach(() => vi.unstubAllGlobals());

const start = () => {
  const sync = syncReviewState(PATH, (s) => shown.push(s));
  sync.load();
  return sync;
};

describe('review state', () => {
  it('keeps the viewed files of one head', () => {
    const at = (s: ReviewState) => [viewedAt(s, 'h1'), viewedAt(s, 'h2')];
    let s: ReviewState = { head: '', viewed: [], drafts: [draft('d')] };
    s = markViewed('h1', 'b', true)(markViewed('h1', 'a', true)(s));
    expect(at(s)).toEqual([['a', 'b'], []]);
    s = markViewed('h1', 'a', false)(s);
    expect(at(s)).toEqual([['b'], []]);
    s = markViewed('h2', 'c', true)(s);
    expect(at(s)).toEqual([[], ['c']]);
    expect(ids(s)).toEqual(['d']);
  });

  it('reads the wire form and saves the whole state', async () => {
    const sync = start();
    expect(calls.map((c) => [c.method, c.url])).toEqual([['GET', `/api/v1${PATH}`]]);
    await calls[0]!.answer({ head_sha: 'h1', viewed_files: ['a'], drafts: [{ id: 'd1', path: 'a.ts', line: 4, side: 'left', body: 'x' }] });
    expect(last()).toEqual({ head: 'h1', viewed: ['a'], drafts: [{ id: 'd1', path: 'a.ts', line: 4, side: 'left', body: 'x' }] });
    expect(calls).toHaveLength(1);
    sync.change(markViewed('h1', 'b', true));
    expect(last().viewed).toEqual(['a', 'b']);
    expect(calls[1]).toMatchObject({
      method: 'PUT',
      url: `/api/v1${PATH}`,
      body: { head_sha: 'h1', viewed_files: ['a', 'b'], drafts: [{ id: 'd1', path: 'a.ts', line: 4, side: 'left', body: 'x' }] },
    });
  });

  it('adds early changes to the saved state instead of replacing it', async () => {
    const sync = start();
    sync.change(add('new'));
    expect(ids(last())).toEqual(['new']);
    expect(calls).toHaveLength(1);
    await calls[0]!.answer({ drafts: [draft('old')] });
    expect(ids(last())).toEqual(['old', 'new']);
    expect(sent(calls[1]!)).toEqual(['old', 'new']);
  });

  it('saves one at a time, the newest last', async () => {
    const sync = start();
    await calls[0]!.answer();
    for (const id of ['a', 'b', 'c']) sync.change(add(id));
    expect(calls).toHaveLength(2);
    await calls[1]!.answer();
    expect(calls).toHaveLength(3);
    expect(sent(calls[2]!)).toEqual(['a', 'b', 'c']);
    await calls[2]!.answer();
    expect(calls).toHaveLength(3);
  });

  it('keeps the state in memory when it is refused, and never saves over what it could not read', async () => {
    const sync = start();
    await calls[0]!.answer({ error: 'down' }, 503);
    sync.change(add('a'));
    expect(ids(last())).toEqual(['a']);
    expect(calls[1]!.method).toBe('GET');
    await calls[1]!.answer({ drafts: [draft('old')] });
    await calls[2]!.answer({ error: 'down' }, 503);
    expect(ids(last())).toEqual(['old', 'a']);
    sync.change(add('b'));
    expect(calls[3]!.method).toBe('PUT');
    expect(sent(calls[3]!)).toEqual(['old', 'a', 'b']);
  });

  it('sends a review after a running save, and no save before it is done', async () => {
    const sync = start();
    await calls[0]!.answer();
    sync.change(add('a'));
    let done!: () => void;
    const send = vi.fn((_: Draft[]) => new Promise<void>((r) => (done = r)));
    const submitted = sync.submit(send);
    await settle();
    expect(send).not.toHaveBeenCalled();
    await calls[1]!.answer();
    expect(send.mock.calls[0]![0].map((d) => d.id)).toEqual(['a']);
    sync.change(add('late'));
    await settle();
    expect(calls).toHaveLength(2);
    done();
    await submitted;
    expect(ids(last())).toEqual(['late']);
    expect(sent(calls[2]!)).toEqual(['late']);
  });

  it('saves nothing after a review with all drafts, and keeps them if it fails', async () => {
    const sync = start();
    await calls[0]!.answer({ drafts: [draft('a')] });
    await expect(sync.submit(() => Promise.reject(new Error('no')))).rejects.toThrow('no');
    expect(ids(last())).toEqual(['a']);
    await sync.submit(() => Promise.resolve());
    await settle();
    expect(ids(last())).toEqual([]);
    expect(calls).toHaveLength(1);
  });
});
