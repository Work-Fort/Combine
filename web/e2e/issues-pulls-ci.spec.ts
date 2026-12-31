// SPDX-License-Identifier: Apache-2.0
// Product rule: what `combine issues`, `combine upstream issues`, `combine prs
// create|update`, `combine upstream prs update` and `combine ci cancel|dispatch`
// do can also be done in the web UI, from action bars of at most four controls.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'narrow', width: 390, height: 844 },
];
const REPO = '/combine/repos/combine';
const PULL = `${REPO}/pulls/7`;
const UPSTREAM_PULL = `${REPO}/upstream/pulls/42`;
const EXACT = { exact: true } as const;

const button = (page: Page, name: string) => page.getByRole('button', { name, ...EXACT });
const heading = (page: Page, name: string) => page.getByRole('heading', { level: 1, name, ...EXACT });
const openDialog = (page: Page) => page.locator('void-dialog[open]');
const status = (page: Page) => page.locator('.cmb-pr-header void-state').first();

/** No action bar has more than four controls, and the page isn't widened. */
async function expectBars(page: Page) {
  const counts = await page.locator('void-toolbar, void-actions, void-page-head, void-section-head, void-dialog-actions, void-compose-input-actions').evaluateAll((bars) =>
    bars.map(
      (bar) =>
        [...bar.querySelectorAll('void-button, a[href], void-select, void-segmented-control')].filter(
          (el) => !el.closest('void-dropdown-menu-content') && el.checkVisibility({ visibilityProperty: true }),
        ).length,
    ),
  );
  expect(counts.length).toBeGreaterThan(0);
  expect(Math.max(...counts)).toBeLessThanOrEqual(4);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
}

/** Opens a dialog from the "More actions" menu of a part of the page. */
async function choose(page: Page, within: string, item: string, title: string) {
  await page.locator(within).getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: item, ...EXACT }).click();
  await expect(page.getByRole('dialog', { name: title })).toBeVisible();
  return openDialog(page);
}

/** Answers the checks request with these states, one run each. */
async function mockChecks(page: Page, states: string[]) {
  const count = (s: string) => states.filter((x) => x === s).length;
  await page.route('**/ci/checks*', (route) =>
    route.fulfill({
      json: {
        repo: 'combine',
        summary: { total: states.length, passed: count('success'), failed: count('failure'), pending: count('pending') },
        checks: states.map((state, i) => ({
          name: `job-${i + 1}`,
          state,
          status: state === 'pending' ? 'in_progress' : 'completed',
          check_id: String(i + 1),
          run_id: String(i + 1),
        })),
      },
    }),
  );
}

const checksBar = (page: Page) => page.locator('.cmb-checks > void-toolbar');
const barLabels = (page: Page) => checksBar(page).locator('void-button:visible').evaluateAll((all) => all.map((b) => b.getAttribute('aria-label') ?? b.textContent?.trim()));

test.describe('TestIssuesPRCreateAndCIActionsMFEParity', () => {
  for (const { name, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      test('creates a pull request and opens it', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(REPO);
        await button(page, 'New pull request').click();
        await expect(page.getByRole('dialog', { name: 'Create a pull request' })).toBeVisible();
        const dialog = openDialog(page);
        await expect(dialog.getByLabel('Target branch')).toHaveValue('master');
        await dialog.getByLabel('Title').fill('Add a page');
        await dialog.getByLabel('Description').fill('First line\nSecond line');
        // Without a source branch there is nothing to create.
        await expect(dialog.getByRole('button', { name: 'Create pull request' })).toBeDisabled();
        await dialog.getByLabel('Source branch').selectOption('feat/combine-ui');
        await expectBars(page);
        await dialog.getByRole('button', { name: 'Create pull request' }).click();

        await expect(heading(page, 'Add a page')).toBeVisible();
        await expect(page).toHaveURL(/\/pulls\/8$/);
        expect(state.changes).toEqual([
          {
            method: 'POST',
            path: '/repos/combine/pulls',
            body: { title: 'Add a page', body: 'First line\nSecond line', source_branch: 'feat/combine-ui', target_branch: 'master' },
          },
        ]);
      });

      test('edits a pull request, open or closed', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PULL);
        let dialog = await choose(page, '.cmb-pr-header', 'Edit details', 'Edit pull request');
        await expect(dialog.getByLabel('Description')).toHaveValue(/^Adds the SolidJS 2 MFE/);
        // The API can't change the target branch of Combine's own pull requests.
        await expect(dialog.getByLabel('Base branch')).toHaveCount(0);
        await dialog.getByLabel('Title').fill('Renamed');
        await expectBars(page);
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(heading(page, 'Renamed')).toBeVisible();
        await expect(page.getByRole('dialog')).toHaveCount(0);

        await page.locator('.cmb-merge').getByRole('button', { name: 'More actions' }).click();
        await page.getByRole('menuitem', { name: 'Close pull request' }).click();
        await button(page, 'Confirm close').click();
        await expect(button(page, 'Reopen pull request')).toBeVisible();
        await expectBars(page);
        dialog = await choose(page, '.cmb-pr-header', 'Edit details', 'Edit pull request');
        await dialog.getByLabel('Description').fill('');
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(page.getByText('No description provided.')).toBeVisible();
        // Only what changed is sent.
        expect(state.changes.map((c) => c.body)).toEqual([{ title: 'Renamed' }, { status: 'closed' }, { body: '' }]);
      });

      test('edits an upstream pull request and its base branch', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(UPSTREAM_PULL);
        const dialog = await choose(page, '.cmb-pr-header', 'Edit details', 'Edit pull request');
        await expect(dialog.getByLabel('Base branch')).toHaveValue('master');
        await dialog.getByLabel('Title').fill('Renamed upstream');
        await dialog.getByLabel('Base branch').fill('release');
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(heading(page, 'Renamed upstream')).toBeVisible();
        await expect(page.locator('.cmb-pr-header code', { hasText: /^release$/ })).toBeVisible();
        await expectBars(page);
        expect(state.changes).toEqual([
          { method: 'PATCH', path: '/repos/combine/upstream/prs/42', body: { title: 'Renamed upstream', base: 'release' } },
        ]);
      });

      test('lists, creates, edits, comments on, closes and reopens issues', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(REPO);
        await page.getByRole('link', { name: 'Issues', ...EXACT }).click();
        await expect(heading(page, 'Issues')).toBeVisible();
        const list = page.locator('void-section[aria-label="Issues"]');
        // An issue in progress is still open.
        await expect(list.locator('void-row')).toHaveCount(2);
        await expect(list).toContainText('In progress');
        await expectBars(page);
        await page.getByRole('radio', { name: 'Closed' }).click();
        await expect(list.locator('void-row')).toHaveText([/#9 Sync stops after a restart/]);
        await expect(page).toHaveURL(/status=closed/);

        await button(page, 'New issue').click();
        await expect(page.getByRole('dialog', { name: 'Create an issue' })).toBeVisible();
        let dialog = openDialog(page);
        await dialog.getByLabel('Title').fill('Something broke');
        await dialog.getByLabel('Description').fill('Here is how.');
        await dialog.getByRole('button', { name: 'Create issue' }).click();
        await expect(heading(page, 'Something broke')).toBeVisible();
        await expect(page).toHaveURL(/\/issues\/15$/);
        await expect(page.getByText('No comments yet.', EXACT)).toBeVisible();
        await expect(status(page)).toHaveText('Open');
        await expectBars(page);

        dialog = await choose(page, '.cmb-pr-header', 'Edit issue', 'Edit issue');
        await dialog.getByLabel('Title').fill('Something else broke');
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(heading(page, 'Something else broke')).toBeVisible();

        const comment = page.getByRole('textbox', { name: 'Comment' });
        await expect(button(page, 'Post comment')).toBeDisabled();
        await expect(comment).toHaveAttribute('placeholder', 'Comment');
        await comment.fill('Me too');
        await button(page, 'Post comment').click();
        await expect(page.getByRole('list', { name: 'Comments' })).toContainText('Me too');
        await expect(comment).toHaveValue('');

        await button(page, 'Close issue').click();
        await expect(status(page)).toHaveText('Closed');
        await button(page, 'Reopen issue').click();
        await expect(status(page)).toHaveText('Open');
        await expect(button(page, 'Close issue')).toBeVisible();

        const path = '/repos/combine/issues/15';
        expect(state.changes).toEqual([
          { method: 'POST', path: '/repos/combine/issues', body: { title: 'Something broke', body: 'Here is how.' } },
          { method: 'PATCH', path, body: { title: 'Something else broke' } },
          { method: 'POST', path: `${path}/comments`, body: { body: 'Me too' } },
          { method: 'PATCH', path, body: { status: 'closed' } },
          { method: 'PATCH', path, body: { status: 'open' } },
        ]);
      });

      test('views, comments on, closes and reopens an upstream issue', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(`${REPO}/issues`);
        await page.getByRole('link', { name: '#61 Clone over HTTPS is slow' }).click();
        await expect(heading(page, 'Clone over HTTPS is slow')).toBeVisible();
        await expect(page).toHaveURL(/\/upstream\/issues\/61$/);
        const comments = page.getByRole('list', { name: 'Comments' });
        await expect(comments).toContainText('Which version?');
        await expectBars(page);

        await page.getByRole('textbox', { name: 'Comment' }).fill('The latest');
        await button(page, 'Post comment').click();
        await expect(comments.getByRole('listitem')).toHaveCount(2);
        await button(page, 'Close issue').click();
        await expect(status(page)).toHaveText('Closed');
        // The comments stay, though the answer to closing has none.
        await expect(comments.getByRole('listitem')).toHaveCount(2);
        await button(page, 'Reopen issue').click();
        await expect(status(page)).toHaveText('Open');

        const path = '/repos/combine/upstream/issues/61';
        expect(state.changes).toEqual([
          { method: 'POST', path: `${path}/comments`, body: { body: 'The latest' } },
          { method: 'POST', path: `${path}/close`, body: {} },
          { method: 'POST', path: `${path}/reopen`, body: {} },
        ]);
      });

      test('says when there are no issues', async ({ page }) => {
        const state = createState();
        state.issues = [];
        state.upstreamIssues = [];
        await installMockAPI(page, state);
        await page.goto(`${REPO}/issues`);
        await expect(page.getByRole('heading', { name: 'No open issues' })).toHaveCount(2);
        await page.getByRole('radio', { name: 'Closed' }).click();
        await expect(page.getByRole('heading', { name: 'No closed issues' })).toHaveCount(2);
      });

      test('shows many issues in pages, and loads more upstream issues', async ({ page }) => {
        const state = createState();
        state.issues = Array.from({ length: 120 }, (_, i) => ({ ...state.issues[1], number: 120 - i, title: `Issue ${120 - i}` }));
        await installMockAPI(page, state);
        await page.route('**/upstream/issues?*', (route) => {
          const second = new URL(route.request().url()).searchParams.get('cursor') === 'c2';
          return route.fulfill({ json: { issues: [{ number: second ? '1' : '2', title: second ? 'Older' : 'Newer', state: 'open' }], ...(second ? {} : { next_cursor: 'c2' }) } });
        });
        await page.goto(`${REPO}/issues?page=3`);
        const list = page.locator('void-section[aria-label="Issues"]');
        await expect(list.locator('void-row')).toHaveCount(20);
        await button(page, 'Load more').click();
        await expect(page.locator('void-section[aria-label="Upstream issues"] void-row')).toHaveText([/#2 Newer/, /#1 Older/]);
        await expect(button(page, 'Load more')).toHaveCount(0);
        await expectBars(page);
      });

      test('cancels a CI run that is pending', async ({ page }) => {
        const state = await installMockAPI(page);
        await mockChecks(page, ['success', 'pending']);
        await page.goto(`${PULL}?tab=checks`);
        await expect(button(page, 'Cancel run')).toBeVisible();
        expect(await barLabels(page)).toEqual(['Cancel run', 'Run workflow', 'Refresh']);
        await expectBars(page);
        await button(page, 'Cancel run').click();
        await expect(page.getByText('Cancellation requested.', EXACT)).toBeVisible();
        expect(state.changes.map((c) => c.path)).toEqual(['/repos/combine/ci/runs/2/cancel']);
      });

      test('keeps the actions of many runs in the menu', async ({ page }) => {
        const state = await installMockAPI(page);
        await mockChecks(page, ['failure', 'pending', 'pending', 'pending']);
        await page.goto(`${PULL}?tab=checks`);
        await expect(button(page, 'Re-run failed jobs')).toBeVisible();
        expect(await barLabels(page)).toEqual(['Re-run failed jobs', 'Refresh', 'More actions']);
        await expectBars(page);
        await checksBar(page).getByRole('button', { name: 'More actions' }).click();
        await expect(page.getByRole('menuitem')).toHaveText(['Run workflow', 'Cancel run (run 2)', 'Cancel run (run 3)', 'Cancel run (run 4)']);
        await page.getByRole('menuitem', { name: 'Cancel run (run 3)' }).click();
        await expect(page.getByText('Cancellation requested.', EXACT)).toBeVisible();
        expect(state.changes.map((c) => c.path)).toEqual(['/repos/combine/ci/runs/3/cancel']);
      });

      test('starts a workflow', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(`${PULL}?tab=checks`);
        // Something failed here, so it is in the menu.
        const dialog = await choose(page, '.cmb-checks', 'Run workflow', 'Run a workflow');
        await expect(dialog.getByLabel('Branch or tag')).toHaveValue('feat/combine-ui');
        await dialog.getByLabel('Workflow file').fill('check.yml');
        await dialog.getByLabel('Inputs').fill('arch=arm64\nbroken');
        await dialog.getByRole('button', { name: 'Start workflow' }).click();
        await expect(dialog.getByRole('alert')).toContainText('"broken" is not key=value');
        expect(state.changes).toEqual([]);
        await dialog.getByLabel('Inputs').fill('arch=arm64\nflags=-a=b');
        await expectBars(page);
        await dialog.getByRole('button', { name: 'Start workflow' }).click();
        await expect(page.getByText('Workflow run started.', EXACT)).toBeVisible();
        await expect(page.getByRole('dialog')).toHaveCount(0);
        expect(state.changes).toEqual([
          {
            method: 'POST',
            path: '/repos/combine/ci/workflows/check.yml/dispatch',
            body: { ref: 'feat/combine-ui', inputs: { arch: 'arm64', flags: '-a=b' } },
          },
        ]);
      });

      test('starts a workflow on the default branch when the source is a fork', async ({ page }) => {
        const state = await installMockAPI(page);
        await mockChecks(page, ['success']);
        await page.goto(`${UPSTREAM_PULL}?tab=checks`);
        await button(page, 'Run workflow').click();
        const dialog = openDialog(page);
        await expect(dialog.getByLabel('Branch or tag')).toHaveValue('');
        await dialog.getByLabel('Workflow file').fill('check.yml');
        await dialog.getByRole('button', { name: 'Start workflow' }).click();
        await expect(page.getByText('Workflow run started.', EXACT)).toBeVisible();
        expect(state.changes[0].body).toEqual({});
      });

      test('says why when the caller may not do it', async ({ page }) => {
        const state = createState();
        state.refuseChange = { status: 403, error: 'forbidden' };
        await installMockAPI(page, state);
        const denied = page.getByRole('alert').filter({ hasText: 'Permission denied' });

        const submit = async (label: string) => {
          await openDialog(page).getByRole('button', { name: label }).click();
          await expect(openDialog(page).getByRole('alert')).toContainText('Permission denied');
          // The dialog keeps what was entered.
          await expect(openDialog(page).getByRole('button', { name: label })).toBeEnabled();
        };
        await page.goto(REPO);
        await button(page, 'New pull request').click();
        await openDialog(page).getByLabel('Title').fill('T');
        await openDialog(page).getByLabel('Source branch').selectOption('orphan');
        await submit('Create pull request');

        for (const path of [PULL, UPSTREAM_PULL]) {
          await page.goto(path);
          const dialog = await choose(page, '.cmb-pr-header', 'Edit details', 'Edit pull request');
          await dialog.getByLabel('Title').fill('T');
          await submit('Save changes');
        }

        await page.goto(`${REPO}/issues`);
        await button(page, 'New issue').click();
        await openDialog(page).getByLabel('Title').fill('T');
        await submit('Create issue');

        for (const path of [`${REPO}/issues/14`, `${REPO}/upstream/issues/61`]) {
          await page.goto(path);
          await button(page, 'Close issue').click();
          await expect(denied).toBeVisible();
          await expect(button(page, 'Close issue')).toBeEnabled();
          await page.getByRole('textbox', { name: 'Comment' }).fill('Hi');
          await button(page, 'Post comment').click();
          await expect(denied).toHaveCount(1);
          await expect(page.getByRole('textbox', { name: 'Comment' })).toHaveValue('Hi');
        }

        await mockChecks(page, ['pending']);
        await page.goto(`${PULL}?tab=checks`);
        await button(page, 'Cancel run').click();
        await expect(denied).toBeVisible();
        await button(page, 'Run workflow').click();
        await openDialog(page).getByLabel('Workflow file').fill('check.yml');
        await submit('Start workflow');
      });
    });
  }
});
