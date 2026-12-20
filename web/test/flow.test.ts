// SPDX-License-Identifier: Apache-2.0
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { attentionLink, fetchAttention, flowBase, LIVE, watchFlow } from '../src/lib/flow';

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('attentionLink', () => {
  const url = 'https://github.com/example/tools/pull/5';

  it('prefers the upstream PR page, then the comparison, then the https URL', () => {
    expect(attentionLink({ combine_repo: 'org/tools', number: 5, combine_branch: 'feat/x', url })).toEqual({
      to: { kind: 'upstream-pull', repo: 'org/tools', number: 5 },
    });
    expect(attentionLink({ combine_repo: 'tools', combine_branch: 'refs/heads/feat/x', number: 0, url })).toEqual({
      to: { kind: 'compare', repo: 'tools' },
      query: { head: 'feat/x' },
    });
    expect(attentionLink({ number: 5, combine_branch: 'feat/x', url })).toEqual({ url });
    expect(attentionLink({ combine_repo: 'tools', url })).toEqual({ url });
  });

  it('links nowhere without a usable target', () => {
    for (const bad of [undefined, '', 'http://github.com/a/b/pull/1', 'javascript:alert(1)', '//github.com/a', 'nonsense']) {
      expect(attentionLink({ number: 5, url: bad })).toBeNull();
    }
    expect(attentionLink({})).toBeNull();
    expect(attentionLink({ combine_repo: '../admin', number: 5 })).toBeNull();
    expect(attentionLink({ combine_repo: 'tools', number: -1 })).toBeNull();
  });
});

describe('fetchAttention', () => {
  const answer = (body: string, status = 200) => vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, { status })));
  const load = () => fetchAttention(flowBase('my fort'), 25, 50);

  it('asks Flow through the fort proxy with the session', async () => {
    answer(JSON.stringify({ items: [{ id: 'wi_1', title: 'A', pr: {} }], total: 51 }));
    await expect(load()).resolves.toMatchObject({ total: 51, offset: 50, items: [{ id: 'wi_1' }] });
    expect(fetch).toHaveBeenCalledWith(
      '/forts/my%20fort/api/flow/v1/items?needs_my_action=true&has_pr=true&limit=25&offset=50',
      expect.objectContaining({ credentials: 'same-origin' }),
    );
  });

  it.each([
    ['signed out', '{}', 401, 'signed-out'],
    ['forbidden', '{}', 403, 'forbidden'],
    ['no Flow in the fort', 'service not found: flow', 502, 'unavailable'],
    ['an HTML fallback page', '<!doctype html>', 200, 'unavailable'],
    ['an unexpected body', 'null', 200, 'unavailable'],
    ['rows without pr', JSON.stringify({ items: [{ id: 'wi_1', title: 'A' }], total: 1 }), 200, 'outdated'],
  ])('%s', async (_name, body, status, problem) => {
    answer(body, status);
    await expect(load()).rejects.toMatchObject({ problem });
  });

  it('a network error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('failed')));
    await expect(load()).rejects.toMatchObject({ problem: 'unavailable' });
  });
});

describe('watchFlow', () => {
  class FakeSocket {
    static all: FakeSocket[] = [];
    onmessage?: (e: { data: string }) => void;
    onclose?: () => void;
    sent: string[] = [];
    closed = false;
    constructor(public url: string) {
      FakeSocket.all.push(this);
    }
    send(s: string) {
      this.sent.push(s);
    }
    close() {
      this.closed = true;
    }
    message(m: unknown) {
      this.onmessage?.({ data: typeof m === 'string' ? m : JSON.stringify(m) });
    }
  }
  const health = (manifest: object, status = 200) =>
    vi.stubGlobal('fetch', vi.fn().mockImplementation(() => Promise.resolve(new Response(JSON.stringify(manifest), { status }))));

  beforeEach(() => {
    vi.useFakeTimers();
    FakeSocket.all = [];
    vi.stubGlobal('WebSocket', FakeSocket);
  });

  it('opens no connection when Flow advertises no path', async () => {
    health({ name: 'flow' });
    const stop = watchFlow('/forts/main/api/flow', () => {});
    await vi.advanceTimersByTimeAsync(LIVE.maxBackoff * 3);
    expect(FakeSocket.all).toHaveLength(0);
    expect(fetch).toHaveBeenCalledTimes(1);
    stop();
  });

  it('debounces relevant messages, answers pings and ignores the rest', async () => {
    health({ notification_path: '/v1/notifications/subscribe' }, 503);
    const changed = vi.fn();
    const stop = watchFlow('/forts/main/api/flow', changed);
    await vi.advanceTimersByTimeAsync(0);
    const [s] = FakeSocket.all;
    expect(s.url).toMatch(/^ws:\/\/[^/]+\/forts\/main\/api\/flow\/v1\/notifications\/subscribe\?dismiss=true/);

    for (const m of [{ type: 'ping' }, { type: 'later' }, 'not json', 'null']) s.message(m);
    await vi.advanceTimersByTimeAsync(LIVE.debounce * 2);
    expect(changed).not.toHaveBeenCalled();
    expect(s.sent).toEqual(['{"type":"pong"}']);

    for (const m of [{ id: '4' }, { type: 'dismiss' }, { type: 'badge', count: 1 }]) s.message(m);
    await vi.advanceTimersByTimeAsync(LIVE.debounce);
    expect(changed).toHaveBeenCalledTimes(1);
    stop();
    expect(s.closed).toBe(true);
  });

  it('reconnects with a capped backoff until stopped', async () => {
    health({ notification_path: '/stream' });
    const stop = watchFlow('', () => {});
    await vi.advanceTimersByTimeAsync(0);
    // Connections that close before any message keep backing off.
    for (let i = 1; i <= 10; i++) {
      FakeSocket.all.at(-1)!.onclose!();
      await vi.advanceTimersByTimeAsync(LIVE.maxBackoff);
      expect(FakeSocket.all).toHaveLength(i + 1);
    }
    FakeSocket.all.at(-1)!.onclose!();
    await vi.advanceTimersByTimeAsync(LIVE.maxBackoff * 0.7);
    expect(FakeSocket.all).toHaveLength(11);
    await vi.advanceTimersByTimeAsync(LIVE.maxBackoff * 0.3);
    expect(FakeSocket.all).toHaveLength(12);

    // A silent connection is replaced.
    await vi.advanceTimersByTimeAsync(LIVE.silence + LIVE.maxBackoff);
    expect(FakeSocket.all).toHaveLength(13);
    expect(FakeSocket.all[11].closed).toBe(true);

    stop();
    await vi.advanceTimersByTimeAsync(LIVE.silence * 2);
    expect(FakeSocket.all).toHaveLength(13);
  });
});
