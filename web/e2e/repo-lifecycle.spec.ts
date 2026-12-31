// SPDX-License-Identifier: Apache-2.0
// Product rule: what `combine repos create|import|sync|update|delete` does can
// also be done in the web UI, from action bars of at most four controls.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 390, height: 844 },
];
const REPO = '/combine/repos/combine';
const DELETE_WARNING = 'Deleting this repository permanently removes its Git history, pull requests, and issues. This cannot be undone.';

const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });
const heading = (page: Page, name: string) => page.getByRole('heading', { level: 1, name, exact: true });
/** The open dialog. Its role is on an element in the shadow root, which the form isn't a descendant of. */
const openDialog = (page: Page) => page.locator('void-dialog[open]');
const actions = (page: Page) => page.locator('void-page-head void-actions');

async function choose(page: Page, item: string) {
  await actions(page).getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: item, exact: true }).click();
  await expect(page.getByRole('dialog')).toBeVisible();
  return openDialog(page);
}

/** The action bar holds exactly these controls, on one line, and the page isn't widened. */
async function expectBar(page: Page, names: string[]) {
  const controls = actions(page).locator('void-button:visible');
  await expect(controls).toHaveCount(names.length);
  expect(names.length).toBeLessThanOrEqual(4);
  const tops: number[] = [];
  for (const [i, name] of names.entries()) {
    await expect(controls.nth(i)).toHaveAccessibleName(name);
    tops.push(Math.round((await controls.nth(i).boundingBox())!.y));
  }
  expect(new Set(tops).size).toBe(1);
  // The page head as a whole, with its links, stays within the limit too.
  expect(await page.locator('void-page-head').locator('void-button:visible, a:visible').count()).toBeLessThanOrEqual(4);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
}

test.describe('TestRepoLifecycleMFEParity', () => {
  for (const { name, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      test('creates a repository from Repositories and opens it', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto('/combine/repositories');
        await expectBar(page, ['New repository', 'More actions']);

        await button(page, 'New repository').click();
        await expect(page.getByRole('dialog', { name: 'Create a repository' })).toBeVisible();
        const dialog = openDialog(page);
        await expect(dialog.getByLabel('Repository name')).toBeFocused();
        await expect(dialog.getByLabel('Upstream URL')).toHaveCount(0);
        // A name is required: nothing is sent without one.
        await dialog.getByRole('button', { name: 'Create repository' }).click();
        await expect(page.getByRole('dialog')).toBeVisible();
        expect(state.repoRequests).toEqual([]);

        await dialog.getByLabel('Repository name').fill('org/new');
        await dialog.getByLabel('Description').fill('A new one');
        await dialog.getByRole('switch', { name: 'Private repository' }).click();
        await dialog.getByRole('button', { name: 'Create repository' }).click();

        await expect(heading(page, 'org/new')).toBeVisible();
        await expect(page).toHaveURL(/\/combine\/repos\/org\/new$/);
        expect(state.repoRequests).toEqual([{ method: 'POST', path: '/repos', body: { name: 'org/new', description: 'A new one', private: true } }]);
        // Without an upstream there is nothing to sync.
        await expectBar(page, ['More actions']);
      });

      test('imports a repository from Repositories and opens it', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto('/combine/repositories');
        const dialog = await choose(page, 'Import repository');
        await expect(page.getByRole('dialog', { name: 'Import a repository' })).toBeVisible();
        await dialog.getByLabel('Repository name').fill('imported');
        await dialog.getByLabel('Upstream URL').fill('https://github.com/example/imported.git');
        // Enter submits, as in any form.
        await dialog.getByLabel('Description').press('Enter');

        await expect(heading(page, 'imported')).toBeVisible();
        expect(state.repoRequests).toEqual([
          {
            method: 'POST',
            path: '/repos/import',
            body: { name: 'imported', description: '', private: false, upstream_url: 'https://github.com/example/imported.git' },
          },
        ]);
        await expectBar(page, ['Sync now', 'More actions']);
      });

      test('changes the settings of a repository', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(REPO);
        const dialog = await choose(page, 'Repository settings');
        await expect(page.getByRole('dialog', { name: 'Repository settings' })).toBeVisible();
        await expect(dialog.getByLabel('Description')).toHaveValue('Git hosting and forge integration for WorkFort');
        // Only what the API can change: it has no field for the default branch.
        await expect(dialog.getByLabel('Default branch')).toHaveCount(0);
        await expect(dialog.getByRole('group', { name: 'Allowed merge methods' }).getByRole('checkbox')).toHaveCount(3);
        await expect(dialog.getByRole('checkbox', { name: 'Merge commit' })).toBeChecked();
        await expect(dialog.getByRole('checkbox', { name: 'Rebase' })).not.toBeChecked();

        await dialog.getByLabel('Description').fill('Changed');
        await dialog.getByRole('switch', { name: 'Private repository' }).click();
        await dialog.getByRole('checkbox', { name: 'Squash' }).click();
        await dialog.getByRole('checkbox', { name: 'Rebase' }).click();
        await dialog.getByRole('button', { name: 'Save changes' }).click();

        await expect(page.getByRole('dialog')).toHaveCount(0);
        await expect(page.locator('void-page-head p')).toHaveText('Changed');
        await expect(page.locator('.cmb-repo-facts')).toContainText('Private');
        // Only what changed is sent.
        expect(state.repoRequests).toEqual([
          { method: 'PATCH', path: '/repos/combine', body: { description: 'Changed', private: true, allow_squash_merge: false, allow_rebase_merge: true } },
        ]);

        // Cancel drops the edits.
        await choose(page, 'Repository settings');
        await dialog.getByLabel('Description').fill('Dropped');
        await dialog.getByRole('button', { name: 'Cancel' }).click();
        await expect(page.getByRole('dialog')).toHaveCount(0);
        await choose(page, 'Repository settings');
        await expect(dialog.getByLabel('Description')).toHaveValue('Changed');
        expect(state.repoRequests).toHaveLength(1);
      });

      test('deletes a repository once its name is typed', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(REPO);
        await expectBar(page, ['Sync now', 'More actions']);
        await actions(page).getByRole('button', { name: 'More actions' }).click();
        await expect(page.getByRole('menuitem')).toHaveText([...(name === 'mobile' ? [/^\s*Updated /, 'Open upstream'] : []), 'Copy clone address', 'Repository settings', 'Webhooks', 'Delete repository']);
        await expect(page.locator('void-dropdown-menu-item').last()).toHaveAttribute('destructive', '');
        await page.getByRole('menuitem', { name: 'Delete repository' }).click();

        await expect(page.getByRole('dialog', { name: 'Delete repository' })).toBeVisible();
        const dialog = openDialog(page);
        const confirm = dialog.getByRole('button', { name: 'Delete repository' });
        const typed = dialog.getByLabel('Type the repository name to confirm');
        await expect(dialog).toContainText(DELETE_WARNING);
        await expect(confirm).toBeDisabled();
        await typed.fill('combin');
        await typed.press('Enter');
        await expect(confirm).toBeDisabled();
        expect(state.repoRequests).toEqual([]);

        await typed.fill('combine');
        await confirm.click();
        await expect(heading(page, 'Repositories')).toBeVisible();
        await expect(page).toHaveURL(/\/combine\/repositories$/);
        await expect(page.locator('void-table[aria-label="Repositories"] tbody tr')).toHaveCount(2);
        expect(state.repoRequests).toEqual([{ method: 'DELETE', path: '/repos/combine' }]);
        // The closed dialog left nothing over the page.
        await button(page, 'New repository').click();
        await expect(page.getByRole('dialog', { name: 'Create a repository' })).toBeVisible();
      });

      test('a refused change says why and keeps the input', async ({ page }) => {
        const state = createState();
        state.refuseRepoChange = { status: 403, error: 'forbidden' };
        await installMockAPI(page, state);
        await page.goto('/combine/repositories');
        await button(page, 'New repository').click();
        const dialog = openDialog(page);
        await dialog.getByLabel('Repository name').fill('mine');
        await dialog.getByLabel('Description').fill('Kept');
        await dialog.getByRole('button', { name: 'Create repository' }).click();
        await expect(dialog.getByRole('alert')).toContainText('Permission denied');
        await expect(dialog.getByLabel('Repository name')).toHaveValue('mine');
        await expect(dialog.getByLabel('Description')).toHaveValue('Kept');

        await page.goto(REPO);
        await choose(page, 'Repository settings');
        await dialog.getByLabel('Description').fill('Kept too');
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(dialog.getByRole('alert')).toContainText('Permission denied');
        await expect(dialog.getByLabel('Description')).toHaveValue('Kept too');
        await dialog.getByRole('button', { name: 'Cancel' }).click();

        await choose(page, 'Delete repository');
        await dialog.getByLabel('Type the repository name to confirm').fill('combine');
        await dialog.getByRole('button', { name: 'Delete repository' }).click();
        await expect(dialog.getByRole('alert')).toContainText('Permission denied');
        await expect(dialog.getByLabel('Type the repository name to confirm')).toHaveValue('combine');
        await dialog.getByRole('button', { name: 'Cancel' }).click();

        await button(page, 'Sync now').click();
        await expect(page.getByRole('alert').filter({ hasText: 'Permission denied' })).toBeVisible();
        await expect(button(page, 'Sync now')).toBeEnabled();
        expect(state.repos).toHaveLength(3);
      });
    });
  }

  for (const [status, text] of [
    [200, 'Upstream sync completed.'],
    [202, 'Upstream sync started.'],
  ] as const) {
    test(`Sync now reports a ${status} answer`, async ({ page }) => {
      const state = createState();
      state.syncStatus = status;
      await installMockAPI(page, state);
      let answer = () => {};
      const held = new Promise<void>((resolve) => (answer = resolve));
      await page.route('**/repos/combine/sync', async (route) => {
        await held;
        await route.fallback();
      });
      await page.goto(REPO);
      await button(page, 'Sync now').click();
      await expect(button(page, 'Syncing…')).toBeDisabled();
      answer();
      await expect(page.getByRole('status').filter({ hasText: text })).toBeVisible();
      await expect(button(page, 'Sync now')).toBeEnabled();
      expect(state.repoRequests).toEqual([{ method: 'POST', path: '/repos/combine/sync', body: {} }]);
    });
  }

  test('a name that is taken is reported in the dialog', async ({ page }) => {
    await installMockAPI(page);
    await page.goto('/combine/repositories');
    await button(page, 'New repository').click();
    const dialog = openDialog(page);
    await dialog.getByLabel('Repository name').fill('combine');
    await dialog.getByRole('button', { name: 'Create repository' }).click();
    await expect(dialog.getByRole('alert')).toContainText('repository already exists');
    await expect(dialog.getByLabel('Repository name')).toHaveValue('combine');
  });

  test('at least one merge method must stay allowed', async ({ page }) => {
    const state = await installMockAPI(page);
    await page.goto(REPO);
    const dialog = await choose(page, 'Repository settings');
    await dialog.getByRole('checkbox', { name: 'Merge commit' }).click();
    await dialog.getByRole('checkbox', { name: 'Squash' }).click();
    await dialog.getByRole('button', { name: 'Save changes' }).click();
    await expect(page.getByRole('dialog')).toBeVisible();
    expect(state.repoRequests).toEqual([]);
  });

  test('Escape closes a dialog and gives focus back to the menu', async ({ page }) => {
    await installMockAPI(page);
    await page.goto(REPO);
    const dialog = await choose(page, 'Repository settings');
    await page.keyboard.press('Escape');
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(button(page, 'More actions').first()).toBeFocused();
  });
});
