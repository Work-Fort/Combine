// SPDX-License-Identifier: Apache-2.0
// The rules of the WorkFort design guide that Combine applies itself.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const REPO = '/combine/repos/combine';

async function expectTabCount(page: Page, label: string, count: number) {
  const tab = page.locator('void-tabs-trigger', { hasText: label });
  await expect(tab.locator('.cmb-count')).toHaveText(String(count));
  await expect(tab).toHaveText(`${label} ${count}`);
}

test.describe('TestDesignGuideLayoutStatesAndTabCounts', () => {
  for (const { name, path, heading } of [
    { name: 'home', path: '/combine', heading: 'Repositories' },
    { name: 'repository overview', path: REPO, heading: 'combine' },
    { name: 'issues', path: `${REPO}/issues`, heading: 'Issues' },
    { name: 'webhooks', path: `${REPO}/webhooks`, heading: 'Webhooks' },
    { name: 'issue', path: `${REPO}/issues/14`, heading: undefined },
    { name: 'upstream issue', path: `${REPO}/upstream/issues/61`, heading: undefined },
    { name: 'server settings', path: '/combine/settings', heading: 'Server settings' },
  ]) {
    test(`${name} uses the full width`, async ({ page }) => {
      await page.setViewportSize({ width: 2560, height: 1080 });
      await installMockAPI(page);
      await page.goto(path);
      await expect(page.getByRole('heading', { level: 1, name: heading, exact: true })).toBeVisible();
      const view = page.locator('void-page');
      await expect(view).toHaveCount(1);
      await expect(view).toHaveAttribute('width', 'full');
      // The page is as wide as the space it is in, not a column in the middle.
      const gap = await view.evaluate((el) => el.parentElement!.clientWidth - el.getBoundingClientRect().width);
      expect(gap).toBeLessThanOrEqual(1);
    });
  }

  test('home shows sync, CI and review states as a dot and a word', async ({ page }) => {
    await installMockAPI(page);
    await page.goto('/combine');

    const repos = page.locator('void-table[aria-label="Repositories"]');
    await expect(repos.locator('void-state[color="success"]', { hasText: /^sync ok$/ }).first()).toBeVisible();
    const failed = repos.locator('void-state[color="error"]', { hasText: /^sync error$/ });
    await expect(failed.first()).toHaveAttribute('title', 'authentication failed');

    const pulls = page.locator('void-table[aria-label="Pull requests"]');
    const column = async (name: string) => {
      const heads = await pulls.locator('thead th').allTextContents();
      expect(heads).toContain(name);
      return pulls.locator(`tbody td:nth-child(${heads.indexOf(name) + 1})`);
    };
    await expect((await column('CI')).locator('void-state', { hasText: /^(passing|failing|pending)$/ }).first()).toBeVisible();
    await expect((await column('Review')).locator('void-state[color="warning"]', { hasText: /^changes requested$/ }).first()).toBeVisible();
    await expect((await column('Status')).locator('void-state', { hasText: /^open$/ }).first()).toBeVisible();
    await expect(pulls.locator('void-badge')).toHaveCount(0);
    await expect(repos.locator('void-badge', { hasText: /sync/ })).toHaveCount(0);
  });

  test('pull request tabs end with a count, without brackets', async ({ page }) => {
    const state = createState();
    await installMockAPI(page, state);
    await page.goto(`${REPO}/pulls/7`);
    await expectTabCount(page, 'Commits', 2);
    await expectTabCount(page, 'Files changed', 7);
    await expect(page.locator('void-tabs-list')).not.toContainText(/[()[\]]/);
  });

  test('upstream pull request tabs end with a count, without brackets', async ({ page }) => {
    await installMockAPI(page);
    await page.goto(`${REPO}/upstream/pulls/42`);
    await expectTabCount(page, 'Files changed', 4);
    await expect(page.locator('void-tabs-list')).not.toContainText(/[()[\]]/);
  });
});
