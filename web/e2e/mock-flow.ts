// SPDX-License-Identifier: Apache-2.0
// A Flow behind Scope's proxy for Playwright: GET /v1/items, /ui/health and
// the notification stream of the fort "main".
import type { Page, WebSocketRoute } from '@playwright/test';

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
    if (path === '/ui/health') return route.fulfill({ json: { name: 'flow', status: 'ok', notification_path: '/v1/notifications/subscribe' } });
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
