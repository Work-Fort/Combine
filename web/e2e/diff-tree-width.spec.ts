// SPDX-License-Identifier: Apache-2.0
// The diff's file-tree width is remembered, with and without Scope's bridge.
import { expect, test, type Page } from '@playwright/test';
import { installMockAPI } from './mock-api';
import { installPreferences, savedPreferences, type BridgeWindow } from './mock-preferences';

const FILES = '/combine/repos/combine/pulls/7?tab=files';

interface FakeWindow extends BridgeWindow {
  __frames: number[];
}

/** Records the tree's width in percent on every animation frame it exists. */
async function recordFrames(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as FakeWindow;
    w.__frames = [];
    const sample = () => {
      const size = document.querySelector<HTMLElement>('.cmb-tree-pane')?.style.getPropertyValue('--_void-splitter-size');
      if (size !== undefined) w.__frames.push(Number(size || NaN));
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  });
}

const separator = (page: Page) => page.locator('.cmb-diff-splitter > void-splitter-separator');
const width = (page: Page) => page.locator('.cmb-tree-pane').evaluate((el) => el.getBoundingClientRect().width);
const sizeOf = (page: Page) =>
  page.locator('.cmb-diff-splitter').evaluate((el) => (el as HTMLElement & { sizes: number[] }).sizes[0]!);

async function startDrag(page: Page, dx: number) {
  const box = (await separator(page).boundingBox())!;
  const x = box.x + box.width / 2;
  const y = box.y + 200;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + dx, y, { steps: 5 });
}

async function resize(page: Page) {
  await page.goto(FILES);
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '24');
  const before = await width(page);
  await startDrag(page, 150);
  await page.mouse.up();
  const resized = await width(page);
  expect(resized).toBeGreaterThan(before + 100);
  return { resized, size: await sizeOf(page) };
}

/** Expects the tree at this width, and no frame since recordFrames with another one. */
async function expectOnly(page: Page, { resized, size }: { resized: number; size: number }) {
  await expect(separator(page)).toHaveAttribute('aria-valuenow', String(Math.round(size)));
  expect(Math.abs((await width(page)) - resized)).toBeLessThan(1);
  await expect.poll(() => page.evaluate(() => (window as unknown as FakeWindow).__frames.length)).toBeGreaterThan(0);
  const frames = await page.evaluate(() => (window as unknown as FakeWindow).__frames);
  expect([...new Set(frames)]).toEqual([size]);
}

test('without the bridge, the tree width is kept until the page is loaded again', async ({ page }) => {
  await installMockAPI(page);
  const { size } = await resize(page);
  const tab = (name: string) => page.locator('void-tabs-trigger', { hasText: name });
  await tab('Checks').click();
  await expect(separator(page)).toHaveCount(0);
  await tab('Files changed').click();
  await expect(separator(page)).toHaveAttribute('aria-valuenow', String(Math.round(size)));

  // A double-click still restores the default width, not the kept one.
  await separator(page).dblclick();
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '24');
  await startDrag(page, 150);
  await page.mouse.up();
  await page.reload();
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '24');
});

test('tree width survives a reload with the bridge', async ({ page }) => {
  await installMockAPI(page);
  await installPreferences(page);
  const resized = await resize(page);
  const { size } = resized;
  expect(await savedPreferences(page)).toEqual({ diffTreeSize: size });
  await recordFrames(page);
  await page.reload();
  await expectOnly(page, resized);

  // A drag is written once, at its end and at once; a key press is debounced.
  await startDrag(page, -60);
  expect(await page.evaluate(() => (window as unknown as FakeWindow).__patches)).toEqual([]);
  await page.mouse.up();
  const dragged = await sizeOf(page);
  expect(dragged).toBeLessThan(size);
  await separator(page).press('ArrowRight');
  const pressed = await sizeOf(page);
  expect(await page.evaluate(() => (window as unknown as FakeWindow).__patches)).toEqual([
    { ns: 'combine', partial: { diffTreeSize: dragged }, immediate: true },
    { ns: 'combine', partial: { diffTreeSize: pressed }, immediate: false },
  ]);
});

test('tree width follows other sessions, except during a drag', async ({ page }) => {
  await installMockAPI(page);
  await installPreferences(page);
  await page.goto(FILES);
  const remote = (v: Record<string, unknown>) => page.evaluate((x) => (window as unknown as FakeWindow).__remote(x), v);
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '24');
  await remote({ diffTreeSize: 40 });
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '40');
  await remote({ diffTreeSize: 95 });
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '50');

  await startDrag(page, -100);
  const during = await sizeOf(page);
  await remote({ diffTreeSize: 15 });
  expect(await sizeOf(page)).toBe(during);
  await page.mouse.up();
  expect(await sizeOf(page)).toBe(during);

  // Leaving the files tab drops the subscription.
  const subscribers = () => page.evaluate(() => (window as unknown as FakeWindow).__subscribers.size);
  // The tree's, and the page's for the layout.
  expect(await subscribers()).toBe(2);
  await page.locator('void-tabs-trigger', { hasText: 'Checks' }).click();
  await expect(separator(page)).toHaveCount(0);
  expect(await subscribers()).toBe(1);
});

test('a broken bridge does not break the diff', async ({ page }) => {
  await installMockAPI(page);
  await page.addInitScript(() => {
    const fail = () => {
      throw new Error('broken bridge');
    };
    (window as unknown as FakeWindow).__WORKFORT_PREFERENCES__ = { get: fail, patch: fail, subscribe: fail };
  });
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.goto(FILES);
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '24');
  await separator(page).press('ArrowRight');
  await expect(separator(page)).toHaveAttribute('aria-valuenow', '25');
  await expect(page.locator('void-diff').first()).toBeVisible();
  expect(errors).toEqual([]);
});
