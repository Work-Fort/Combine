// SPDX-License-Identifier: Apache-2.0
// Product rule: an action row never shows more than four controls, at any
// width. Secondary and destructive actions go in the "More actions" menu.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const PULL = '/combine/repos/combine/pulls/7';
const UPSTREAM = '/combine/repos/combine/upstream/pulls/42';
const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900, wide: true },
  { name: 'mobile', width: 390, height: 844, wide: false },
];

const ROWS =
  'void-toolbar, void-actions, void-alert-actions, void-compose-input-actions, void-diff-actions, void-page-head, void-section-head, .cmb-compare-form, .cmb-token-file, .cmb-setting-value, td';

/**
 * The visible controls of each action row. A composite control (a segmented
 * control, a combobox) is one control, and the items of a menu are not in the row.
 */
async function rowControls(page: Page) {
  return page.locator(ROWS).evaluateAll((rows) => {
    const COMPOSITE = 'void-segmented-control, void-combobox, void-select, void-input, void-compose-input-field, void-switch, void-checkbox';
    const SELECTOR = `${COMPOSITE}, void-button, button, a[href], select, input, textarea`;
    return rows
      .map((row) => {
        const controls = [...row.querySelectorAll(SELECTOR)].filter((el) => {
          const outer = el.parentElement?.closest(`${COMPOSITE}, void-button`);
          if (outer && row.contains(outer)) return false;
          return !el.closest('void-dropdown-menu-content') && el.checkVisibility({ visibilityProperty: true });
        });
        // Forms and table cells hold several lines by design: count their fullest line.
        const lines = controls.map((el) => {
          const { top, height } = el.getBoundingClientRect();
          const middle = top + height / 2;
          return controls.filter((other) => {
            const r = other.getBoundingClientRect();
            return r.top <= middle && middle <= r.bottom;
          }).length;
        });
        return {
          row: `${row.localName}.${row.className} ${row.textContent?.trim().slice(0, 60)}`,
          count: row.matches('td, .cmb-setting-value') ? Math.max(0, ...lines) : controls.length,
        };
      })
      .filter((r) => r.count > 0);
  });
}

async function expectMaxFour(page: Page) {
  const rows = await rowControls(page);
  expect(rows.length).toBeGreaterThan(0);
  expect(rows.filter((r) => r.count > 4)).toEqual([]);
}

const bar = (page: Page) => page.locator('void-toolbar.cmb-merge');
const barCount = async (page: Page) => (await rowControls(page)).find((r) => r.row.startsWith('void-toolbar.cmb-merge'))?.count;
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });

/** The menu ends the line of the buttons instead of wrapping onto its own. */
async function expectMenuAtEnd(page: Page) {
  const menu = (await button(page, 'More actions').boundingBox())!;
  const first = (await bar(page).locator('void-button').first().boundingBox())!;
  const row = (await bar(page).boundingBox())!;
  expect(menu.y).toBeCloseTo(first.y, 0);
  expect(menu.x + menu.width).toBeCloseTo(row.x + row.width, 0);
}

test.describe('TestActionBarsMaxFourControlsAndOverflowMenu', () => {
  for (const { name, wide, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      for (const view of [
        { name: 'pull detail', path: PULL, merge: 'Merge pull request', close: 'Close pull request' },
        { name: 'upstream pull', path: UPSTREAM, merge: 'Merge on upstream', close: 'Close pull request on upstream' },
      ]) {
        test(`${view.name}: at most four controls, also while confirming`, async ({ page }) => {
          await installMockAPI(page);
          await page.goto(view.path);
          await expect(button(page, view.merge)).toBeVisible();
          expect(await barCount(page)).toBe(wide ? 3 : 2);
          await expectMenuAtEnd(page);
          await expectMaxFour(page);

          await button(page, view.merge).click();
          await expect(button(page, 'Confirm merge')).toBeVisible();
          expect(await barCount(page)).toBe(wide ? 4 : 3);
          await expectMenuAtEnd(page);
          await expectMaxFour(page);
          await button(page, 'Cancel').click();
          await expect(button(page, view.merge)).toBeFocused();

          await button(page, 'More actions').click();
          await expect(page.getByRole('menuitem').last()).toHaveText(view.close);
          await expect(page.locator('void-dropdown-menu-item').last()).toHaveAttribute('destructive', '');
          await expectMaxFour(page);
          await page.getByRole('menuitem', { name: view.close, exact: true }).click();
          await expect(button(page, 'Confirm close')).toBeVisible();
          expect(await barCount(page)).toBe(3);
          await expectMaxFour(page);

          // Nothing in the bar is cut off or widens the page.
          expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
        });

        test(`${view.name}: the menu and the close flow work from the keyboard`, async ({ page }) => {
          await installMockAPI(page);
          await page.goto(view.path);
          const more = button(page, 'More actions');
          const item = page.getByRole('menuitem', { name: view.close, exact: true });

          // Tab enters the toolbar, and the arrow keys move along it.
          if (wide) {
            await bar(page).locator('select').focus();
            await page.keyboard.press('Tab');
          } else await button(page, view.merge).focus();
          await expect(button(page, view.merge)).toBeFocused();
          await page.keyboard.press('ArrowRight');
          await expect(more).toBeFocused();

          // Edit details comes first, after the merge methods where they are in the menu, and the destructive action last.
          const edit = page.getByRole('menuitem', { name: 'Edit details', exact: true });
          const toEdit = async () => {
            if (wide) return;
            await expect(page.getByRole('menuitemradio').first()).toBeFocused();
            for (let i = await page.getByRole('menuitemradio').count(); i > 0; i--) await page.keyboard.press('ArrowDown');
          };
          await page.keyboard.press('Enter');
          await toEdit();
          await expect(edit).toBeFocused();
          await page.keyboard.press('ArrowDown');
          await expect(item).toBeFocused();
          await page.keyboard.press('Escape');
          await expect(item).toBeHidden();
          await expect(more).toBeFocused();

          await page.keyboard.press('ArrowDown');
          await toEdit();
          await expect(edit).toBeFocused();
          await page.keyboard.press('ArrowDown');
          await expect(item).toBeFocused();
          await page.keyboard.press('Enter');
          await expect(button(page, 'Cancel')).toBeFocused();
          await page.keyboard.press('Enter');
          await expect(button(page, 'Confirm close')).toHaveCount(0);
          await expect(more).toBeFocused();

          await page.keyboard.press('Enter');
          await toEdit();
          await expect(edit).toBeFocused();
          await page.keyboard.press('ArrowDown');
          await expect(item).toBeFocused();
          await page.keyboard.press('Enter');
          await expect(button(page, 'Cancel')).toBeFocused();
          await page.keyboard.press('ArrowLeft');
          await expect(button(page, 'Confirm close')).toBeFocused();
          await page.keyboard.press('Enter');
          await expect(page.locator('.cmb-pr-header void-state', { hasText: /^Closed$/ })).toBeVisible();
          await expect(bar(page)).toHaveCount(0);
        });
      }

      test('every tab of a repository keeps its rows to four controls', async ({ page }) => {
        await installMockAPI(page);
        for (const tab of ['code', 'pulls', 'issues', 'commits', 'refs', 'images']) {
          await page.goto(`/combine/repos/combine?tab=${tab}`);
          await page.waitForLoadState('networkidle');
          await expectMaxFour(page);
        }
      });

      test('every other view keeps its rows to four controls', async ({ page }) => {
        const state = createState();
        state.settings = [
          { key: 'upstream_token_files', value: 'a=/a,b=/b', source: 'database', description: 'Token files' },
        ] as typeof state.settings;
        await installMockAPI(page, state);
        for (const path of [
          '/combine',
          '/combine/repositories',
          '/combine/repos/combine',
          '/combine/repos/combine/compare?base=master&head=feat%2Fcombine-ui',
          '/combine/repos/combine/commits/a1b2c3d',
          `${PULL}?tab=files`,
          `${PULL}?tab=checks`,
          '/combine/repos/combine/issues',
          '/combine/repos/combine/issues/14',
          '/combine/repos/combine/upstream/issues/61',
          '/combine/repos/combine/webhooks',
          '/combine/settings',
        ]) {
          await page.goto(path);
          await page.waitForLoadState('networkidle');
          await expectMaxFour(page);
        }
        await page.goto('/combine/repos/combine?tab=images');
        const tags = page.getByRole('list', { name: 'Tags' }).first().getByRole('listitem');
        await expect(tags).toHaveCount(2);
        const [first, second] = [(await tags.nth(0).boundingBox())!, (await tags.nth(1).boundingBox())!];
        // Each tag has a copy button, so tags never share a line.
        expect(second.y).toBeGreaterThanOrEqual(first.y + first.height);

        await page.goto('/combine/settings');
        await button(page, 'Edit upstream_token_files').click();
        await expect(button(page, 'Save')).toBeVisible();
        await expectMaxFour(page);
      });

      test('checks: re-runs of many failed runs go in the overflow menu', async ({ page }) => {
        const state = await installMockAPI(page);
        const failedRun = (id: number) => ({ name: `job-${id}`, state: 'failure', status: 'completed', conclusion: 'failure', check_id: id, run_id: id, job_id: id });
        await page.route('**/ci/checks*', (route) =>
          route.fulfill({
            json: { repo: 'combine', upstream: 'Work-Fort/Combine', sha: 'x', summary: { total: 5, passed: 0, failed: 5, pending: 0 }, checks: [1, 2, 3, 4, 5].map(failedRun) },
          }),
        );
        await page.goto(`${PULL}?tab=checks`);
        await expect(button(page, 'Re-run failed jobs (run 1)')).toBeVisible();
        await expectMaxFour(page);
        await page.locator('.cmb-checks').getByRole('button', { name: 'More actions' }).click();
        // The other four re-runs, and Run workflow.
        await expect(page.getByRole('menuitem')).toHaveCount(5);
        await page.getByRole('menuitem', { name: 'Re-run failed jobs (run 4)' }).click();
        await expect(page.getByText('Re-run requested (1 of 3).')).toBeVisible();
        expect(state.reruns).toBe(1);
      });
    });
  }

  test('a conflicting pull request says why it cannot be merged', async ({ page }) => {
    const state = createState();
    state.pr.mergeable = false;
    await installMockAPI(page, state);
    await page.goto(PULL);
    await expect(page.getByText('Merge conflicts must be resolved before merging.', { exact: true })).toBeVisible();
    await expect(button(page, 'Merge pull request')).toBeDisabled();
  });

  test('a closed pull request can be reopened', async ({ page }) => {
    const state = createState();
    state.pr.status = 'closed';
    await installMockAPI(page, state);
    await page.goto(PULL);
    await button(page, 'Reopen pull request').click();
    await expect(button(page, 'Merge pull request')).toBeVisible();
  });

  test('a commit without checks says so', async ({ page }) => {
    await installMockAPI(page);
    await page.route('**/ci/checks*', (route) =>
      route.fulfill({ json: { repo: 'combine', upstream: 'Work-Fort/Combine', sha: 'x', summary: { total: 0, passed: 0, failed: 0, pending: 0 }, checks: [] } }),
    );
    await page.goto(`${PULL}?tab=checks`);
    await expect(page.getByRole('heading', { name: 'No checks have run for this commit yet.' })).toBeVisible();
  });
});
