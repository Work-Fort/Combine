// SPDX-License-Identifier: Apache-2.0
// The sidebar, and the pages it leads to.
import { expect, test, type Page } from '@playwright/test';
import { createAdminState, installAdminAPI } from './mock-admin';
import { createState, installMockAPI } from './mock-api';

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900, phone: false },
  { name: 'phone', width: 390, height: 844, phone: true },
];

const sidebar = (page: Page) => page.locator('void-sidebar');
const links = (page: Page) => sidebar(page).locator('void-nav-links');
const link = (page: Page, name: string) => links(page).locator('a', { hasText: name });
const menu = (page: Page) => sidebar(page).locator('void-hamburger');
const heading = (page: Page, name: string) => page.getByRole('heading', { level: 1, name, exact: true });
const table = (page: Page, name: string) => page.locator(`void-table[aria-label="${name}"]`);

/** One row is selected: this one. */
async function expectSelected(page: Page, name: string) {
  await expect(sidebar(page)).toBeVisible();
  await expect(links(page).locator('a[aria-current="page"]')).toHaveCount(1);
  await expect(link(page, name)).toHaveAttribute('aria-current', 'page');
}

test.describe('TestCombineSidebarAndSplitPages', () => {
  for (const { name, phone, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      /** Follows a link of the sidebar, which a phone has behind the menu button. */
      async function follow(page: Page, label: string) {
        if (phone) await menu(page).click();
        await link(page, label).click();
        if (phone) await expect(links(page)).toBeHidden();
      }

      test('opens with the pull requests and their open count', async ({ page }) => {
        await installMockAPI(page);
        await page.goto('/combine');
        await expect(heading(page, 'Pull requests')).toBeVisible();
        await expect(table(page, 'Pull requests').locator('tbody tr')).toHaveCount(25);
        await expect(table(page, 'Repositories')).toHaveCount(0);
        await expectSelected(page, 'Pull requests');
        await expect(sidebar(page).locator('void-brand')).toHaveText('Combine');
        await expect(sidebar(page).locator('void-brand svg')).toBeVisible();
        await expect(link(page, 'Pull requests').locator('.cmb-count')).toHaveText('31');
        await expect(link(page, 'Repositories').locator('.cmb-count')).toHaveText('3');

        // The count is of the open ones, whatever the filters show.
        await page.goto('/combine?status=merged');
        await expect(table(page, 'Pull requests').locator('tbody tr')).toHaveCount(1);
        await expect(link(page, 'Pull requests').locator('.cmb-count')).toHaveText('31');
      });

      test('the repositories have their own page', async ({ page }) => {
        await installMockAPI(page);
        await page.goto('/combine');
        await follow(page, 'Repositories');
        await expect(page).toHaveURL(/\/combine\/repositories$/);
        await expect(heading(page, 'Repositories')).toBeVisible();
        await expectSelected(page, 'Repositories');
        await expect(table(page, 'Repositories').locator('tbody tr')).toHaveCount(3);
        await expect(table(page, 'Repositories').locator('thead th')).toHaveText(['Name', 'Default branch', 'Upstream', 'Sync', 'Updated']);
        await expect(table(page, 'Pull requests')).toHaveCount(0);
        await expect(link(page, 'Repositories').locator('.cmb-count')).toHaveText('3');
        await expect(page.getByRole('searchbox', { name: 'Filter repositories' })).toBeVisible();
        await expect(page.getByRole('button', { name: 'New repository' })).toBeVisible();
        await page.getByRole('button', { name: 'More actions' }).click();
        await expect(page.getByRole('menuitem')).toHaveText(['Import repository']);
        await page.keyboard.press('Escape');

        await page.goBack();
        await expect(heading(page, 'Pull requests')).toBeVisible();
        await expectSelected(page, 'Pull requests');
      });

      test('pages of a pull request and of a repository keep the sidebar', async ({ page }) => {
        await installMockAPI(page);
        await page.goto('/combine');
        await table(page, 'Pull requests').getByRole('link', { name: /#7 feat\(ui\)/ }).click();
        await expect(page).toHaveURL(/\/combine\/repos\/combine\/pulls\/7$/);
        await expect(page.locator('.cmb-pr-header')).toBeVisible();
        await expectSelected(page, 'Pull requests');

        await follow(page, 'Repositories');
        await table(page, 'Repositories').getByRole('link', { name: 'combine', exact: true }).click();
        await expect(heading(page, 'combine')).toBeVisible();
        await expectSelected(page, 'Repositories');

        for (const [path, selected] of [
          ['upstream/pulls/42', 'Pull requests'],
          ['issues', 'Repositories'],
          ['issues/14', 'Repositories'],
          ['webhooks', 'Repositories'],
          ['compare?base=master&head=feat%2Fcombine-ui', 'Repositories'],
          ['commits/a1b2c3d', 'Repositories'],
        ]) {
          await page.goto(`/combine/repos/combine/${path}`);
          await expect(page.locator('h1')).toBeVisible();
          await expectSelected(page, selected);
          expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
        }
      });

      test('Keys & tokens is in the sidebar, not under the title', async ({ page }) => {
        await installAdminAPI(page, createAdminState(false));
        for (const path of ['/combine', '/combine/repositories']) {
          await page.goto(path);
          await expect(page.locator('void-page-head h1')).toBeVisible();
          await expect(link(page, 'Keys & tokens')).toHaveCount(1);
          await expect(page.locator('void-page').getByText(/Keys & tokens|Server settings/)).toHaveCount(0);
        }
        await expect(link(page, 'Server settings')).toHaveCount(0);
        await follow(page, 'Keys & tokens');
        await expect(page).toHaveURL(/\/combine\/settings\?tab=keys$/);
        await expect(heading(page, 'Keys & tokens')).toBeVisible();
        await expectSelected(page, 'Keys & tokens');
      });

      test('an administrator also has Server settings', async ({ page }) => {
        await installAdminAPI(page);
        await page.goto('/combine');
        await expect(links(page).locator('a')).toHaveCount(4);
        await follow(page, 'Server settings');
        await expect(page).toHaveURL(/\/combine\/settings$/);
        await expectSelected(page, 'Server settings');
        for (const [tab, selected] of [['Policy', 'Server settings'], ['Setup grants', 'Server settings'], ['Keys & tokens', 'Keys & tokens']]) {
          await page.getByRole('tab', { name: tab, exact: true }).click();
          await expectSelected(page, selected);
        }
      });

      test('existing links still work', async ({ page }) => {
        await installMockAPI(page);
        for (const [path, title, selected] of [
          ['/combine?status=merged&repo=org/tools', 'Pull requests', 'Pull requests'],
          ['/combine/repos', 'Repositories', 'Repositories'],
          ['/combine/repos/combine', 'combine', 'Repositories'],
          ['/combine/repos/combine/pulls/7', 'feat(ui): Combine web UI with diff and review workspace', 'Pull requests'],
          ['/combine/settings', 'Server settings', 'Keys & tokens'],
        ]) {
          await page.goto(path);
          await expect(heading(page, title)).toBeVisible();
          await expectSelected(page, selected);
        }
        await page.goto('/combine?status=merged&repo=combine');
        await expect(page.locator('void-empty')).toContainText('No merged pull requests in combine');
        await page.goto('/combine?status=merged&repo=org/tools&q=lint');
        await expect(table(page, 'Pull requests').locator('tbody tr')).toHaveCount(1);
        await expect(page.getByRole('searchbox', { name: 'Search pull requests' })).toHaveValue('lint');
      });

      test('the counts follow changes', async ({ page }) => {
        const state = createState();
        await installMockAPI(page, state);
        await page.goto('/combine');
        await expect(link(page, 'Repositories').locator('.cmb-count')).toHaveText('3');
        state.repos.pop();
        state.pr.status = 'merged';
        await follow(page, 'Repositories');
        await expect(link(page, 'Repositories').locator('.cmb-count')).toHaveText('2');
        await expect(link(page, 'Pull requests').locator('.cmb-count')).toHaveText('30');
      });

      if (phone) {
        test('the menu button opens and closes the sidebar', async ({ page }) => {
          await installMockAPI(page);
          await page.goto('/combine');
          await expect(menu(page)).toBeVisible();
          await expect(menu(page)).toHaveAttribute('aria-expanded', 'false');
          await expect(links(page)).toBeHidden();

          await menu(page).click();
          await expect(menu(page)).toHaveAttribute('aria-expanded', 'true');
          // The page stays where it was, with the button in view.
          expect(await page.evaluate(() => window.scrollY)).toBe(0);
          await expect(menu(page)).toBeInViewport();
          for (const label of ['Pull requests', 'Repositories', 'Keys & tokens']) {
            await expect(link(page, label)).toBeVisible();
            expect((await link(page, label).boundingBox())!.height).toBeGreaterThanOrEqual(44);
          }
          await menu(page).click();
          await expect(links(page)).toBeHidden();

          await menu(page).click();
          await link(page, 'Repositories').focus();
          await page.keyboard.press('Escape');
          await expect(links(page)).toBeHidden();
          await expect(menu(page)).toBeFocused();

          // Also the page that is open already closes it.
          await menu(page).click();
          await link(page, 'Pull requests').click();
          await expect(links(page)).toBeHidden();
          await expect(menu(page)).toHaveAttribute('aria-expanded', 'false');
        });
      } else {
        test('the sidebar is beside the page, without a menu button', async ({ page }) => {
          await installMockAPI(page);
          await page.goto('/combine');
          await expect(menu(page)).toBeHidden();
          const bar = (await sidebar(page).boundingBox())!;
          const view = (await page.locator('void-page').boundingBox())!;
          expect(view.x).toBeGreaterThanOrEqual(bar.x + bar.width);
        });
      }
    });
  }
});
