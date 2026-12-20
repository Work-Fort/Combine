// SPDX-License-Identifier: Apache-2.0
// The "Needs my attention" switch of the pull request index.
import { expect, test, type Page } from '@playwright/test';
import { installMockAPI } from './mock-api';
import { installMockFlow, type MockFlowOptions } from './mock-flow';

async function open(page: Page, path: string, opts?: MockFlowOptions) {
  await installMockAPI(page);
  const flow = await installMockFlow(page, opts);
  await page.goto(path);
  return flow;
}

const toggle = (page: Page) => page.getByRole('switch', { name: /Needs my attention/ });
const pulls = (page: Page) => page.locator('void-table[aria-label="Pull requests"] tbody tr');
const actions = (page: Page) => page.locator('void-table[aria-label="Pull requests that need my attention"] tbody tr');

test('on and off: lists Flow actions, disables the other filters, keeps the URL', async ({ page }) => {
  const flow = await open(page, '/combine?fort=main&page=2&status=all');
  await expect(toggle(page).locator('void-badge')).toHaveText('31');
  await expect(toggle(page)).not.toBeChecked();
  await expect(pulls(page).first()).toBeVisible();

  await toggle(page).click();
  await expect(page).toHaveURL(/attention=1/);
  await expect(page).not.toHaveURL(/page=/);
  await expect(toggle(page)).toBeChecked();
  await expect(actions(page)).toHaveCount(25);
  await expect(pulls(page)).toHaveCount(0);
  for (const q of flow.queries) expect(q).toBe('?needs_my_action=true&has_pr=true&limit=25&offset=0');

  await expect(page.getByRole('searchbox', { name: 'Search pull requests' })).toBeDisabled();
  await expect(page.getByRole('combobox', { name: 'Repository' })).toBeDisabled();
  await page.locator('void-segmented-control-item', { hasText: 'Merged' }).click({ force: true });
  await expect(page).toHaveURL(/status=all/);

  const row = (n: number) => actions(page).nth(n);
  await expect(row(0)).toContainText('approval');
  await expect(row(0)).toContainText('open');
  await expect(row(0).locator('void-row-text a')).toHaveAttribute('href', '/forts/main/combine/repos/combine/upstream/pulls/42');
  await expect(row(1).locator('void-row-text a')).toHaveAttribute('href', '/forts/main/combine/repos/org/tools/compare?head=fix%2Fstream-replay');
  await expect(row(2)).toContainText('assigned');
  await expect(row(2)).toContainText('approval');
  await expect(row(2).locator('void-row-text a')).toHaveAttribute('href', 'https://github.com/example/handbook/pull/9');
  await expect(row(3).locator('void-row-text a')).toHaveCount(0);

  await toggle(page).click();
  await expect(page).not.toHaveURL(/attention=/);
  await expect(pulls(page).first()).toBeVisible();
  await expect(page.getByRole('searchbox', { name: 'Search pull requests' })).toBeEnabled();
});

test('paging follows the total of Flow and returns from a page that emptied', async ({ page }) => {
  const flow = await open(page, '/combine?fort=main&attention=1');
  const range = page.locator('void-pagination .void-pagination-range');
  await expect(range).toHaveText('1–25 of 31');
  await page.locator('void-pagination').getByRole('link', { name: '2', exact: true }).click();
  await expect(page).toHaveURL(/page=2/);
  await expect(actions(page)).toHaveCount(6);
  expect(flow.queries.at(-1)).toContain('offset=25');

  await expect.poll(() => flow.sockets.length).toBe(1);
  flow.total = 20;
  flow.sockets[0].send(JSON.stringify({ type: 'dismiss', channel: 'wi_30', up_to_id: '7' }));
  await expect(actions(page)).toHaveCount(20);
  await expect(page).not.toHaveURL(/page=/);
  await expect(toggle(page).locator('void-badge')).toHaveText('20');
});

test('live: one refetch per burst, reconnects, closes when leaving the page', async ({ page }) => {
  const flow = await open(page, '/combine?fort=main');
  await expect.poll(() => flow.sockets.length).toBe(1);
  // The first query, then the one caused by the badge sent on connect.
  await expect.poll(() => flow.queries.length).toBe(2);

  flow.total = 32;
  for (let id = 1; id <= 5; id++) flow.sockets[0].send(JSON.stringify({ id: String(id), channel: `wi_${id}`, title: 'Assigned' }));
  await expect(toggle(page).locator('void-badge')).toHaveText('32');
  expect(flow.queries).toHaveLength(3);

  flow.total = 33;
  await flow.sockets[0].close();
  await expect.poll(() => flow.sockets.length).toBe(2);
  expect(flow.sockets[1].url()).toContain('since=5');
  await expect(toggle(page).locator('void-badge')).toHaveText('33');

  const closed = flow.closed;
  await page.locator('void-table[aria-label="Repositories"]').getByRole('link', { name: 'org/tools' }).click();
  await expect.poll(() => flow.closed).toBe(closed + 1);
});

test('empty state', async ({ page }) => {
  await open(page, '/combine?fort=main&attention=1', { total: 0 });
  await expect(page.locator('void-empty')).toContainText('Nothing needs your attention');
  await expect(toggle(page)).toBeChecked();
  await expect(toggle(page).locator('void-badge')).toHaveText('0');
  await expect(page.locator('void-pagination')).toHaveCount(0);
});

for (const c of [
  { name: 'Flow down', opts: { status: 502 }, note: 'Flow is unavailable right now' },
  { name: 'signed out', opts: { status: 401 }, note: 'Sign in again to see your Flow actions' },
  { name: 'no access', opts: { status: 403 }, note: "You don't have access to Flow" },
  { name: 'old Flow', opts: { old: true }, note: 'Needs Flow 0.81.0 or later' },
  { name: 'standalone', opts: {}, note: 'Only available in a WorkFort fort with Flow', path: '/combine?attention=1' },
]) {
  test(`${c.name}: the switch is disabled with a reason and the index works`, async ({ page }) => {
    const flow = await open(page, c.path ?? '/combine?fort=main&attention=1', c.opts);
    await expect(toggle(page)).toBeDisabled();
    await expect(toggle(page)).not.toBeChecked();
    await expect(page.locator('#cmb-attention-note')).toHaveText(c.note);
    await expect(pulls(page)).toHaveCount(25);
    await page.locator('void-segmented-control-item', { hasText: 'Merged' }).click();
    await expect(pulls(page)).toHaveCount(1);
    expect(flow.sockets).toHaveLength(0);
  });
}

for (const opts of [{}, { total: 0 }, { status: 502 }] as MockFlowOptions[]) {
  test(`no horizontal overflow at 390px ${JSON.stringify(opts)}`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, '/combine?fort=main&attention=1', opts);
    await expect(actions(page).or(pulls(page)).or(page.locator('void-empty')).first()).toBeVisible();
    for (const el of [page.locator('html'), page.locator('.cmb-pull-filters')]) {
      const { scrollWidth, clientWidth } = await el.evaluate((e) => ({ scrollWidth: e.scrollWidth, clientWidth: e.clientWidth }));
      expect(scrollWidth).toBeLessThanOrEqual(clientWidth);
    }
  });
}
