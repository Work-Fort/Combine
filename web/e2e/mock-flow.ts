// SPDX-License-Identifier: Apache-2.0
// A Flow behind Scope's proxy for Playwright: GET /v1/items, /ui/health and
// the notification stream of the fort "main".
// Health and stream frames are written from Proto's types, as Flow writes them.
import { create } from '@bufbuild/protobuf';
import { timestampNow } from '@bufbuild/protobuf/wkt';
import {
  NotificationDismissedSchema,
  NotificationSchema,
  ServiceManifestSchema,
  toWireJson,
  toWireJsonString,
} from '@workfort/proto';
import type { Page, WebSocketRoute } from '@playwright/test';

/** A workfort.common.v1.Notification frame, as Flow sends it. */
export function notificationFrame(id: string, channel: string, title: string): string {
  return toWireJsonString(NotificationSchema, create(NotificationSchema, { id, channel, title, urgency: 'passive', route: `/flow/items/${channel}`, sentAt: timestampNow() }));
}

/** A workfort.common.v1.NotificationDismissed frame, as Flow sends it. */
export function dismissFrame(channel: string, upToId: string): string {
  return toWireJsonString(NotificationDismissedSchema, create(NotificationDismissedSchema, { type: 'dismiss', channel, upToId }));
}

const MANIFEST = toWireJson(
  ServiceManifestSchema,
  create(ServiceManifestSchema, { name: 'flow', label: 'Flow', route: '/flow', status: 'ok', notificationPath: '/v1/notifications/subscribe' }),
);

export interface MockFlowOptions {
  total?: number;
  /** Answer /v1/items with this status instead of 200. */
  status?: number;
  /** Rows without `pr`, as Flow before v0.81.0 sends them. */
  old?: boolean;
}

const ROWS = [
  { title: 'Combine PR index: Needs-my-attention filter', action_kind: 'approval', pr: { number: 42, state: 'open', combine_repo: 'combine', combine_branch: 'feat/pr-index-attention' } },
  { title: 'Notification stream: replay dismissed rows', action_kind: 'assigned', pr: { combine_repo: 'org/tools', combine_branch: 'fix/stream-replay' } },
  { title: 'Docs for the self-hosted runner', action_kind: 'both', pr: { number: 9, state: 'open', repo: 'example/handbook', url: 'https://github.com/example/handbook/pull/9' } },
  { title: 'Item with an unsafe link', action_kind: 'assigned', pr: { number: 3, repo: 'example/legacy', url: 'javascript:alert(1)' } },
  {
    title: 'Share the LIKE escaper between the SQLite and PostgreSQL pull request, repository and review comment searches so that percent signs match literally',
    action_kind: 'approval',
    pr: { number: 57, state: 'merged', combine_repo: 'combine', combine_branch: 'refactor/share-like-escaper-between-the-sqlite-and-postgres-searches' },
  },
];

export async function installMockFlow(page: Page, opts: MockFlowOptions = {}) {
  const flow = {
    total: opts.total ?? 31,
    status: opts.status ?? 200,
    /** Queries of GET /v1/items. */
    queries: [] as string[],
    /** Notification stream connections, oldest first. */
    sockets: [] as WebSocketRoute[],
    closed: 0,
  };
  await page.route('**/forts/main/api/flow/**', (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace('/forts/main/api/flow', '');
    if (flow.status !== 200) return route.fulfill({ status: flow.status, body: 'service not found: flow' });
    if (path === '/ui/health') return route.fulfill({ json: MANIFEST });
    if (path !== '/v1/items') return route.fulfill({ status: 404, json: { error: 'not found' } });
    flow.queries.push(url.search);
    const offset = Number(url.searchParams.get('offset'));
    const count = Math.max(0, Math.min(Number(url.searchParams.get('limit')), flow.total - offset));
    const items = Array.from({ length: count }, (_, i) => {
      const n = offset + i;
      const { pr, ...row } = ROWS[n % ROWS.length];
      const item = { id: `wi_${n}`, ...row, updated_at: new Date(Date.now() - (n + 1) * 3_600_000).toISOString() };
      return opts.old ? item : { ...item, pr: { forge: 'github', ...pr } };
    });
    return route.fulfill({ json: { items, total: flow.total } });
  });
  await page.routeWebSocket('**/forts/main/api/flow/v1/notifications/subscribe*', (ws) => {
    flow.sockets.push(ws);
    ws.onClose(() => {
      flow.closed++;
    });
    ws.send(JSON.stringify({ type: 'badge', count: flow.total }));
  });
  return flow;
}
