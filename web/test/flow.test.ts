// SPDX-License-Identifier: Apache-2.0
import { create, type MessageInitShape } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import {
  NotificationDismissedSchema,
  NotificationSchema,
  SearchWorkItemsResponseSchema,
  ServiceManifestSchema,
  toWireJson,
  toWireJsonString,
  WorkItemPullRequestSchema,
} from '@workfort/proto';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  attentionLink,
  fetchAttention,
  flowBase,
  LIVE,
  manifestNotificationPath,
  MAX_FRAME_WARNINGS,
  readFrame,
  watchFlow,
} from '../src/lib/flow';

// Samples written from Proto's types, the way Flow writes them (wire.Marshal).
const notification = (id: string, body = 'Review the change') =>
  toWireJsonString(
    NotificationSchema,
    create(NotificationSchema, {
      id,
      channel: 'wi_1',
      title: 'Approval needed',
      body,
      urgency: 'active',
      route: '/flow/items/wi_1',
      sentAt: timestampFromDate(new Date('2026-12-21T12:00:00Z')),
      metadata: { action_kind: 'approval' },
    }),
  );
const dismiss = (upToId: string) =>
  toWireJsonString(NotificationDismissedSchema, create(NotificationDismissedSchema, { type: 'dismiss', channel: 'wi_1', upToId }));
const manifest = (notificationPath?: string) =>
  toWireJson(ServiceManifestSchema, create(ServiceManifestSchema, { name: 'flow', label: 'Flow', route: '/flow', status: 'ok', notificationPath }));

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('attentionLink', () => {
  const link = (pr: MessageInitShape<typeof WorkItemPullRequestSchema>) => attentionLink(create(WorkItemPullRequestSchema, pr));
  const url = 'https://github.com/example/tools/pull/5';

  it('prefers the upstream PR page, then the comparison, then the https URL', () => {
    expect(link({ combineRepo: 'org/tools', number: 5, combineBranch: 'feat/x', url })).toEqual({
      to: { kind: 'upstream-pull', repo: 'org/tools', number: 5 },
    });
    expect(link({ combineRepo: 'tools', combineBranch: 'refs/heads/feat/x', number: 0, url })).toEqual({
      to: { kind: 'compare', repo: 'tools' },
      query: { head: 'feat/x' },
    });
    expect(link({ number: 5, combineBranch: 'feat/x', url })).toEqual({ url });
    expect(link({ combineRepo: 'tools', url })).toEqual({ url });
  });

  it('links nowhere without a usable target', () => {
    for (const bad of [undefined, '', 'http://github.com/a/b/pull/1', 'javascript:alert(1)', '//github.com/a', 'nonsense']) {
      expect(link({ number: 5, url: bad })).toBeNull();
    }
    expect(link({})).toBeNull();
    expect(link({ combineRepo: '../admin', number: 5 })).toBeNull();
    expect(link({ combineRepo: 'tools', number: -1 })).toBeNull();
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

  // One page as Flow writes it today (rest_search.go), and as ProtoJSON.
  const row = {
    id: 'wi_1',
    title: 'Add types',
    action_kind: 'approval',
    updated_at: '2026-12-21T20:57:44.112368558Z',
    pr: { forge: 'github', repo: 'example/tools', number: 17, url: 'https://github.com/example/tools/pull/17', state: 'open', combine_repo: 'tools', combine_branch: 'feat/x' },
  };
  const today = JSON.stringify({
    items: [
      { ...row, instance_id: 'ins_1', instance_name: 'sdlc', current_step_id: 'stp_1', status: 'In review', is_terminal: false, priority: 'high', due_at: 'next week', action_urls_count: 2, url: '/flow/items/wi_1', created_at: '2026-12-20T10:00:00-06:00', later_field: 1 },
      // Not published yet: only a Combine branch.
      { id: 'wi_2', title: 'Branch only', action_kind: '', priority: 'normal', is_terminal: false, updated_at: '2026-12-21T00:00:00Z', pr: { combine_repo: 'tools', combine_branch: 'fix/y' } },
    ],
    total: 40,
  });
  const updatedAt = { ...timestampFromDate(new Date('2026-12-21T20:57:44Z')), nanos: 112368558 };
  const proto = toWireJsonString(
    SearchWorkItemsResponseSchema,
    create(SearchWorkItemsResponseSchema, {
      items: [
        {
          id: 'wi_1',
          title: 'Add types',
          actionKind: 'approval',
          isTerminal: false,
          updatedAt,
          pr: { forge: 'github', repo: 'example/tools', number: 17, url: 'https://github.com/example/tools/pull/17', state: 'open', combineRepo: 'tools', combineBranch: 'feat/x' },
        },
        { id: 'wi_2', title: 'Branch only', updatedAt: timestampFromDate(new Date('2026-12-21T00:00:00Z')), pr: { combineRepo: 'tools', combineBranch: 'fix/y' } },
      ],
      total: 40,
    }),
  );

  it.each([
    ['today', today],
    ['ProtoJSON', proto],
  ])('reads rows (%s)', async (_name, body) => {
    answer(body);
    const page = await load();
    expect(page).toMatchObject({
      total: 40,
      offset: 50,
      items: [
        {
          id: 'wi_1',
          title: 'Add types',
          actionKind: 'approval',
          updatedAt: { seconds: updatedAt.seconds, nanos: updatedAt.nanos },
          pr: { repo: 'example/tools', number: 17, state: 'open', combineRepo: 'tools', combineBranch: 'feat/x' },
        },
        { id: 'wi_2', actionKind: '', pr: { number: 0, state: '', combineRepo: 'tools', combineBranch: 'fix/y' } },
      ],
    });
    expect(page.items.map((i) => attentionLink(i.pr))).toEqual([
      { to: { kind: 'upstream-pull', repo: 'tools', number: 17 } },
      { to: { kind: 'compare', repo: 'tools' }, query: { head: 'fix/y' } },
    ]);
  });

  // A page past the end: the caller goes back to the last one.
  it('keeps the total of an empty page', async () => {
    answer(JSON.stringify({ items: [], total: 31 }));
    await expect(load()).resolves.toEqual({ items: [], total: 31, offset: 50 });
    // ProtoJSON leaves the empty list out.
    answer(toWireJsonString(SearchWorkItemsResponseSchema, create(SearchWorkItemsResponseSchema, { total: 31 })));
    await expect(load()).resolves.toEqual({ items: [], total: 31, offset: 50 });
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

  // Today's JSON always has `items`; Proto's JSON leaves out an empty list.
  it.each([
    ['today', JSON.stringify({ items: [], total: 0 })],
    ['ProtoJSON', toWireJsonString(SearchWorkItemsResponseSchema, create(SearchWorkItemsResponseSchema, { total: 0 }))],
  ])('an empty list (%s)', async (_name, body) => {
    answer(body);
    await expect(load()).resolves.toEqual({ items: [], total: 0, offset: 50 });
  });

  it.each([
    ['no items on a page that has some', JSON.stringify({ total: 51 })],
    ['no total', JSON.stringify({ items: [] })],
    ['nothing', '{}'],
    ['a row of the wrong type', JSON.stringify({ items: [{ id: 5, title: 'A', pr: {} }], total: 1 })],
    ['items that are not a list', JSON.stringify({ items: {}, total: 0 })],
  ])('rejects %s', async (_name, body) => {
    answer(body);
    await expect(load()).rejects.toMatchObject({ problem: 'unavailable' });
  });

  it('a network error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('failed')));
    await expect(load()).rejects.toMatchObject({ problem: 'unavailable' });
  });
});

describe('readFrame', () => {
  it('reads notifications and dismissals with the Proto types', () => {
    const n = readFrame(notification('wi_1:42'));
    expect(n).toMatchObject({ kind: 'notification', notification: { id: 'wi_1:42', channel: 'wi_1', urgency: 'active' } });
    expect(readFrame(dismiss('42'))).toMatchObject({ kind: 'dismiss', dismiss: { type: 'dismiss', channel: 'wi_1', upToId: '42' } });
  });

  it('accepts numeric IDs, as Proto asks during the move to strings', () => {
    expect(readFrame('{"id":42,"title":"A"}')).toMatchObject({ kind: 'notification', notification: { id: '42' } });
    expect(readFrame('{"type":"dismiss","up_to_id":7}')).toMatchObject({ kind: 'dismiss', dismiss: { upToId: '7' } });
  });

  it('ignores unknown fields and keeps ping, badge and unknown types local', () => {
    expect(readFrame('{"id":"1","later_field":true}')).toMatchObject({ kind: 'notification', notification: { id: '1' } });
    expect(readFrame('{"type":"ping"}')).toEqual({ kind: 'control', frame: { type: 'ping' } });
    expect(readFrame('{"type":"badge","count":3}')).toEqual({ kind: 'control', frame: { type: 'badge', count: 3 } });
    expect(readFrame('{"type":"later"}')).toEqual({ kind: 'other', type: 'later' });
  });

  it.each([
    ['not json', 'not JSON'],
    ['null', 'not an object'],
    ['[1]', 'not an object'],
    ['{"title":"no id"}', 'notification without an id'],
    ['{"id":"1","sent_at":"yesterday"}', 'not a workfort.common.v1.Notification'],
    ['{"id":1.5}', 'not a workfort.common.v1.Notification'],
    ['{"type":"dismiss","up_to_id":{}}', 'not a workfort.common.v1.NotificationDismissed'],
    ['{"type":3}', 'type is not a string'],
  ])('rejects %s', (data, reason) => {
    expect(() => readFrame(data)).toThrow(expect.objectContaining({ reason }));
  });
});

describe('manifestNotificationPath', () => {
  it('reads the ServiceManifest', () => {
    expect(manifestNotificationPath(manifest('/v1/notifications/subscribe'))).toBe('/v1/notifications/subscribe');
    expect(manifestNotificationPath(manifest())).toBe('');
    expect(manifestNotificationPath(manifest('ws://elsewhere/stream'))).toBe('');
    expect(manifestNotificationPath(null)).toBe('');
    expect(manifestNotificationPath({ notification_path: 5 })).toBe('');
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
  const health = (manifest: unknown, status = 200) =>
    vi.stubGlobal('fetch', vi.fn().mockImplementation(() => Promise.resolve(new Response(JSON.stringify(manifest), { status }))));

  beforeEach(() => {
    vi.useFakeTimers();
    FakeSocket.all = [];
    vi.stubGlobal('WebSocket', FakeSocket);
  });

  it('opens no connection when Flow advertises no path', async () => {
    health(manifest());
    const stop = watchFlow('/forts/main/api/flow', () => {});
    await vi.advanceTimersByTimeAsync(LIVE.maxBackoff * 3);
    expect(FakeSocket.all).toHaveLength(0);
    expect(fetch).toHaveBeenCalledTimes(1);
    stop();
  });

  it('debounces relevant messages, answers pings and ignores the rest', async () => {
    health(manifest('/v1/notifications/subscribe'), 503);
    const changed = vi.fn();
    const stop = watchFlow('/forts/main/api/flow', changed);
    await vi.advanceTimersByTimeAsync(0);
    const [s] = FakeSocket.all;
    expect(s.url).toMatch(/^ws:\/\/[^/]+\/forts\/main\/api\/flow\/v1\/notifications\/subscribe\?dismiss=true/);

    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    for (const m of [{ type: 'ping' }, { type: 'later' }, 'not json', 'null']) s.message(m);
    await vi.advanceTimersByTimeAsync(LIVE.debounce * 2);
    expect(changed).not.toHaveBeenCalled();
    expect(s.sent).toEqual(['{"type":"pong"}']);

    // Unreadable frames are logged; an unknown type is not.
    expect(warn.mock.calls).toEqual([
      ['combine: unreadable Flow notification frame: not JSON'],
      ['combine: unreadable Flow notification frame: not an object'],
    ]);

    for (const m of [notification('4'), dismiss('4'), { type: 'badge', count: 1 }]) s.message(m);
    await vi.advanceTimersByTimeAsync(LIVE.debounce);
    expect(changed).toHaveBeenCalledTimes(1);

    // A numeric ID still refreshes the list and becomes the resume point.
    s.message('{"id":5}');
    await vi.advanceTimersByTimeAsync(LIVE.debounce);
    expect(changed).toHaveBeenCalledTimes(2);
    s.onclose!();
    await vi.advanceTimersByTimeAsync(LIVE.minBackoff);
    expect(FakeSocket.all.at(-1)!.url).toContain('since=5');
    stop();
    expect(s.closed).toBe(true);
  });

  it('limits warnings about unreadable frames and never logs their content', async () => {
    health(manifest('/stream'));
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const stop = watchFlow('', () => {});
    await vi.advanceTimersByTimeAsync(0);
    const [s] = FakeSocket.all;
    for (let i = 0; i < 50; i++) s.message(`{"id":"${i}","body":"secret ${i}","sent_at":"never"}`);
    expect(warn).toHaveBeenCalledTimes(MAX_FRAME_WARNINGS + 1);
    expect(warn.mock.calls.at(-1)![0]).toMatch(/no longer logging/);
    expect(warn.mock.calls.flat().join('\n')).not.toMatch(/secret/);
    stop();
  });

  it('reconnects with a capped backoff until stopped', async () => {
    health(manifest('/stream'));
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
