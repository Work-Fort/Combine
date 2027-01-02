// SPDX-License-Identifier: Apache-2.0
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const PR = '/combine/repos/combine/pulls/7';
const HEALTH = 'internal/infra/httpapi/health.go';

async function open(page: Page, path: string, state = createState()) {
  await installMockAPI(page, state);
  await page.goto(path);
  return state;
}

const diffFor = (page: Page, path: string) => page.locator(`void-diff[data-path="${path}"]`);

test('cross-repo pull requests and repositories have a page each', async ({ page }) => {
  await open(page, '/combine');
  const repoTable = page.locator('void-table[aria-label="Repositories"]');
  await expect(page.getByRole('heading', { level: 1, name: 'Pull requests' })).toBeVisible();
  await expect(page.getByRole('link', { name: /#7 feat\(ui\)/ })).toBeVisible();
  await page.locator('void-segmented-control-item', { hasText: 'Merged' }).click();
  await expect(page).toHaveURL(/status=merged/);
  await expect(page.getByRole('link', { name: /#3 chore: bump golangci-lint/ })).toBeVisible();

  await page.locator('void-sidebar').getByRole('link', { name: 'Repositories' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Repositories' })).toBeVisible();
  await expect(repoTable.getByRole('link', { name: 'org/tools' })).toBeVisible();
  await page.getByRole('searchbox', { name: 'Filter repositories' }).fill('doc');
  await expect(repoTable.getByRole('link', { name: 'documentation', exact: true })).toBeVisible();
  await expect(repoTable.getByRole('link', { name: 'org/tools', exact: true })).toHaveCount(0);
});

test('PR index: filters live in the URL, server pagination and empty states', async ({ page }) => {
  // CI states come with GET /pulls: the index asks the forge for none.
  const ciRequests: string[] = [];
  page.on('request', (r) => {
    if (r.url().includes('/ci/checks')) ciRequests.push(r.url());
  });
  await open(page, '/combine');
  const rows = page.locator('void-table[aria-label="Pull requests"] tbody tr');
  await expect(rows).toHaveCount(25);
  await expect(rows.first().locator('void-row-text [data-void-type="caption"]')).toContainText('feat/combine-ui');
  await expect(rows.first()).toContainText('Changes requested');
  await expect(rows.first()).toContainText('Failing');
  await expect(rows.filter({ hasText: 'Passing' }).first()).toBeVisible();
  await expect(rows.filter({ hasText: 'Pending' }).first()).toBeVisible();
  expect(ciRequests).toEqual([]);

  // Page 2 holds the rest of the 31 open pull requests; back returns to page 1.
  const range = page.locator('.cmb-pagination-range');
  await expect(range).toHaveText('1 to 25 of 31');
  await page.locator('void-pagination').getByRole('link', { name: '2', exact: true }).click();
  await expect(page).toHaveURL(/[?&]page=2/);
  await expect(rows).toHaveCount(6);
  await expect(range).toHaveText('26 to 31 of 31');
  await page.goBack();
  await expect(page).not.toHaveURL(/page=/);
  await expect(range).toHaveText('1 to 25 of 31');
  await expect(rows).toHaveCount(25);

  // Repository filter.
  const combobox = page.getByRole('combobox', { name: 'Repository' });
  await combobox.click();
  await page.getByRole('option', { name: 'org/tools' }).click();
  await expect(page).toHaveURL(/repo=org%2Ftools/);
  await expect(rows).toHaveCount(10);
  await expect(page.locator('void-pagination')).toHaveCount(0);

  // Search (debounced) narrows by branch, title or author; filters reset the page.
  await page.getByRole('searchbox', { name: 'Search pull requests' }).fill('renovate');
  await expect(page).toHaveURL(/q=renovate/);
  await expect(rows).toHaveCount(2);

  await page.getByRole('searchbox', { name: 'Search pull requests' }).fill('nothing-matches');
  await expect(page.locator('void-empty')).toContainText('No results for “nothing-matches” in org/tools');
  await page.locator('void-empty void-button', { hasText: 'Clear filters' }).click();
  await expect(page).not.toHaveURL(/repo=|q=/);
  await expect(rows).toHaveCount(25);

  // A deep link restores the filters.
  await page.goto('/combine?status=closed&repo=documentation');
  await expect(page.locator('void-empty')).toContainText('No closed pull requests in documentation');
});

test('PR index: CI states that are not known yet fill in without a reload, asked for once', async ({ page }) => {
  await installMockAPI(page);
  await page.clock.install();
  // Combine has not read any state yet; the one of #7 is known the second time, the others never.
  let asked = 0;
  await page.route('**/api/v1/pulls?**', async (route) => {
    // The sidebar asks for the number of open ones only.
    if (new URL(route.request().url()).searchParams.get('limit') === '1') return route.fallback();
    asked++;
    const known = asked > 1;
    const items = [7, 8].map((number) => ({
      repo: 'combine',
      number,
      title: `change ${number}`,
      status: 'open',
      source_branch: `b${number}`,
      target_branch: 'master',
      author: { id: 'u', username: 'dev' },
      ci_state: known && number === 7 ? 'success' : 'unknown',
    }));
    await route.fulfill({ json: items, headers: { 'X-Total-Count': '2' } });
  });
  await page.goto('/combine');
  const rows = page.locator('void-table[aria-label="Pull requests"] tbody tr');
  await expect(rows).toHaveCount(2);
  const ci = rows.first().locator('td').nth(3);
  await expect(ci).toBeEmpty();
  await rows.first().evaluate((el) => ((el as HTMLElement & { kept?: boolean }).kept = true));
  expect(asked).toBe(1);

  await page.clock.runFor(5_000);
  await expect(ci).toHaveText('Passing');
  await expect(rows.nth(1).locator('td').nth(3)).toBeEmpty();
  // The badge filled in inside the same row.
  expect(await rows.first().evaluate((el) => (el as HTMLElement & { kept?: boolean }).kept)).toBe(true);
  await page.clock.runFor(60_000);
  expect(asked).toBe(2);
});

test('pages seen before show their data at once while it is fetched again', async ({ page }) => {
  await open(page, '/combine');
  const rows = page.locator('void-table[aria-label="Pull requests"] tbody tr');
  const heading = (name: string) => page.getByRole('heading', { level: 1, name });
  await expect(rows).toHaveCount(25);
  await rows.first().getByRole('link', { name: 'combine', exact: true }).click();
  await expect(heading('combine')).toBeVisible();
  await expect(page.locator('.cmb-readme')).toBeVisible();
  await expect(page.locator('.cmb-last-commit')).toContainText('combine-dev');
  await expect(page.locator('.cmb-loading')).toHaveCount(0);

  // From here on the API does not answer.
  let held = 0;
  await page.route('**/api/v1/**', () => {
    held++;
  });
  await page.goBack();
  await expect(rows).toHaveCount(25);
  await expect(page.locator('.cmb-loading')).toHaveCount(0);
  await page.goForward();
  await expect(heading('combine')).toBeVisible();
  await expect(page.locator('.cmb-readme')).toBeVisible();
  await expect(page.locator('.cmb-last-commit')).toContainText('combine-dev');
  await expect(page.locator('.cmb-loading')).toHaveCount(0);
  expect(held).toBeGreaterThan(0);
});

for (const width of [390, 800, 1440, 1920]) {
  test(`PR index: a long title stays inside its cell at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await open(page, '/combine');
    const row = page.locator('void-table[aria-label="Pull requests"] tbody tr', { hasText: 'share the LIKE escaper' }).first();
    const link = row.locator('void-row-text a');
    await link.scrollIntoViewIfNeeded();
    const m = await link.evaluate((a) => {
      const cell = a.closest('td')!;
      const c = cell.getBoundingClientRect();
      const l = a.getBoundingClientRect();
      // The stretched ::after of the link is laid out in its containing block: the title cell.
      let box: Element | null = a;
      while (box && getComputedStyle(box).position === 'static') box = box.parentElement;
      return {
        inside: l.left >= c.left - 1 && l.right <= c.right + 1,
        contained: !!box && cell.contains(box),
      };
    });
    expect(m).toEqual({ inside: true, contained: true });
    // The title link does not cover the other cells.
    await row.getByRole('link', { name: /^(combine|org\/tools|documentation)$/ }).click();
    await expect(page).toHaveURL(/\/combine\/repos\/(combine|org\/tools|documentation)$/);
  });
}

for (const { name, path, table } of [
  { name: 'pull requests page', path: '/combine', table: 'Pull requests' },
  { name: 'repositories page', path: '/combine/repositories', table: 'Repositories' },
  { name: 'PR checks tab', path: `${PR}?tab=checks`, table: 'Checks' },
]) {
  test(`${name}: no horizontal overflow at 390px`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, path);
    const host = page.locator(`void-table[aria-label="${table}"]`);
    await expect(host.locator('tbody tr').first()).toBeVisible();
    for (const el of [page.locator('html'), host]) {
      const { scrollWidth, clientWidth } = await el.evaluate((e) => ({ scrollWidth: e.scrollWidth, clientWidth: e.clientWidth }));
      expect(scrollWidth).toBeLessThanOrEqual(clientWidth);
    }
  });
}

test('multi-segment repository names route to the overview', async ({ page }) => {
  await open(page, '/combine/repositories');
  await page.locator('void-table[aria-label="Repositories"]').getByRole('link', { name: 'org/tools' }).click();
  await expect(page).toHaveURL(/\/combine\/repos\/org\/tools$/);
  await expect(page.getByRole('heading', { level: 1, name: 'org/tools' })).toBeVisible();
  await page.goBack();
  await expect(page.getByRole('heading', { level: 1, name: 'Repositories' })).toBeVisible();
});

test('repo overview shows PRs, upstream PRs, refs, commits and compares refs', async ({ page }) => {
  await open(page, '/combine/repos/combine?tab=pulls');
  await expect(page.getByRole('heading', { level: 1, name: 'combine' })).toBeVisible();
  await expect(page.getByRole('link', { name: /#42 fix\(httpapi\)/ })).toBeVisible();
  await page.getByRole('tab', { name: 'Commits' }).click();
  await expect(page.getByRole('link', { name: 'feat(ui): scaffold the SolidJS 2 MFE' })).toBeVisible();
  await page.getByRole('tab', { name: 'Branches and tags' }).click();
  await expect(page.locator('void-row', { hasText: 'feat/combine-ui' })).toBeVisible();
  await expect(page.locator('void-row', { hasText: 'v0.21.0' })).toBeVisible();

  await page.getByLabel('Head', { exact: true }).selectOption('feat/combine-ui');
  await page.locator('void-button', { hasText: 'Compare' }).click();
  await expect(page).toHaveURL(/\/combine\/repos\/combine\/compare\?head=feat%2Fcombine-ui$/);
  await expect(page.getByRole('heading', { level: 1 })).toContainText('master ... feat/combine-ui');
});

test('PR files: layout toggle, tree selection, viewed progress', async ({ page }) => {
  const state = await open(page, `${PR}?tab=files&view=unified`);
  const health = diffFor(page, HEALTH);
  await expect(health).toHaveAttribute('layout', 'unified');
  await expect(health.locator('void-diff-line[kind="add"][new="13"]')).toContainText('uiName');
  await expect(health.locator('void-diff-line[kind="del"][old="11"] del')).toHaveText("Combine's headless");
  await expect(health.locator('.void-tok-keyword', { hasText: 'func' }).first()).toBeVisible();

  await page.locator('void-segmented-control-item', { hasText: 'Split' }).click();
  // The choice is remembered, and the link's view no longer counts.
  await expect(page).not.toHaveURL(/view=/);
  await expect(health).toHaveAttribute('layout', 'split');
  await expect(health.locator('void-diff-row void-diff-cell[side="right"][line="13"]')).toContainText('uiName');

  await page.locator('void-tree-item[value="web/src/lib/routes.ts"] > void-tree-item-label').click();
  await expect(page).toHaveURL(/file=web%2Fsrc%2Flib%2Froutes\.ts/);
  await expect(diffFor(page, 'web/src/lib/routes.ts')).toBeInViewport();

  await expect(page.getByText('0 of 6 viewed')).toBeVisible();
  await health.locator('void-diff-actions void-checkbox').click();
  await expect(page.getByText('1 of 6 viewed')).toBeVisible();
  await expect(health).not.toHaveAttribute('open', '');
  await expect.poll(() => state.reviewState).toEqual({ head_sha: state.pr.head_sha, viewed_files: [HEALTH] });
  await page.reload();
  await expect(page.getByText('1 of 6 viewed')).toBeVisible();
  await expect(health).not.toHaveAttribute('open', '');
  // Files viewed at another head have changed since.
  state.reviewState = { head_sha: 'f'.repeat(40), viewed_files: [HEALTH] };
  await page.reload();
  await expect(page.getByText('0 of 6 viewed')).toBeVisible();
  await expect(health).toHaveAttribute('open', '');
});

test('PR review: drafts are saved for the user, and removed with the review', async ({ page }) => {
  const state = await open(page, `${PR}?tab=files&view=unified`);
  const health = diffFor(page, HEALTH);
  await health.locator('void-diff-line[new="17"]').click({ position: { x: 4, y: 4 } });
  await health.locator('void-diff-thread[data-line="17"] void-compose-input textarea').fill('Keep me.');
  await health.locator('void-button', { hasText: /^\s*Comment\s*$/ }).click();
  await expect.poll(() => state.reviewState.drafts).toEqual([{ id: expect.any(String), path: HEALTH, line: 17, side: 'right', body: 'Keep me.' }]);
  await health.locator('void-diff-actions void-checkbox').click();
  await expect.poll(() => state.reviewState.viewed_files).toEqual([HEALTH]);
  await page.reload();
  await expect(health.locator('.cmb-draft')).toContainText('Keep me.');

  await page.getByRole('button', { name: 'Finish review 1' }).click();
  await page.locator('void-dialog[open]').getByRole('button', { name: 'Submit review' }).click();
  await expect(page.getByText('Review submitted.')).toBeVisible();
  expect(state.submitted).toMatchObject([{ comments: [{ path: HEALTH, line: 17, body: 'Keep me.' }] }]);
  await page.reload();
  await expect(page.getByText('1 of 6 viewed')).toBeVisible();
  await expect(health.locator('.cmb-draft')).toHaveCount(0);
});

test('PR review: without a saved state, the review still works', async ({ page }) => {
  const state = createState();
  state.refuseReviewState = 401;
  await open(page, `${PR}?tab=files&view=unified`, state);
  const health = diffFor(page, HEALTH);
  await health.locator('void-diff-line[new="17"]').click({ position: { x: 4, y: 4 } });
  await health.locator('void-diff-thread[data-line="17"] void-compose-input textarea').fill('In memory.');
  await health.locator('void-button', { hasText: /^\s*Comment\s*$/ }).click();
  await health.locator('void-diff-actions void-checkbox').click();
  await expect(page.getByText('1 of 6 viewed')).toBeVisible();
  await page.getByRole('button', { name: 'Finish review 1' }).click();
  await page.locator('void-dialog[open]').getByRole('button', { name: 'Submit review' }).click();
  await expect(page.getByText('Review submitted.')).toBeVisible();
  expect(state.submitted).toMatchObject([{ comments: [{ body: 'In memory.' }] }]);
  expect(state.reviewState).toEqual({});
});

test('PR files: hunk expansion and truncated full load', async ({ page }) => {
  await open(page, `${PR}?tab=files&view=unified`);
  const health = diffFor(page, HEALTH);
  await expect(health.locator('void-diff-hunk')).toHaveCount(2);
  await expect(health.locator('void-diff-line[new="1"]')).toHaveCount(0);

  await health.getByRole('button', { name: 'Show 9 lines above' }).click();
  await expect(health.locator('void-diff-line[new="1"]')).toContainText('package web');

  await health.getByRole('button', { name: 'Show 11 hidden lines' }).click();
  await expect(health.locator('void-diff-hunk')).toHaveCount(1);
  await expect(health.locator('void-diff-line[new="25"][old="23"]')).toContainText('status = "unhealthy"');

  await health.getByRole('button', { name: 'Show lines below' }).click();
  await expect(health.locator('void-diff-line[new="40"]')).toBeAttached();

  const gen = diffFor(page, 'internal/domain/zz_generated.go');
  await expect(gen.locator('void-diff-empty')).toContainText('too large');
  await gen.locator('void-button', { hasText: 'Load full diff' }).click();
  await expect(gen.locator('void-diff-line[kind="add"]')).toContainText('AddedModifiedRenamed');

  await expect(diffFor(page, 'web/public/combine-logo.png').locator('void-diff-empty')).toContainText('Binary file');
  await expect(diffFor(page, 'internal/app/backend/forge_ci.go').locator('void-diff-empty')).toContainText('renamed without changes');
  await expect(page.getByText('Showing 6 of 7 changed files. The remaining 1 file exceeds the diff size limit and is not shown.')).toBeVisible();
});

test('PR review: existing threads, draft inline comments and submit', async ({ page }) => {
  const state = await open(page, `${PR}?tab=files&view=unified`);
  const health = diffFor(page, HEALTH);
  await expect(health.locator('void-diff-thread[data-side="right"][data-line="13"]')).toContainText(
    'Keep the name aligned with the manifest route.',
  );

  // Comment on line 17 (new side): a press in the line's gutter fires void-diff-comment.
  await health.locator('void-diff-line[new="17"]').click({ position: { x: 4, y: 4 } });
  const composer = health.locator('void-diff-thread[data-line="17"] void-compose-input textarea');
  await composer.fill('Close the const block on its own line.');
  await health.locator('void-button', { hasText: /^\s*Comment\s*$/  }).click();
  await expect(health.locator('void-diff-thread[data-line="17"]')).toContainText('Pending');

  // Edit the draft, then add one on a removed line (left side).
  await health.locator('void-diff-thread[data-line="17"] void-button', { hasText: 'Edit' }).click();
  await health.locator('void-diff-thread[data-line="17"] void-compose-input textarea').fill('Closing paren: fine as is.');
  await health.locator('void-button', { hasText: 'Update comment' }).click();
  // Keyboard: the focused line takes Enter.
  await health.locator('void-diff-line[kind="del"][old="14"]').click({ position: { x: 4, y: 4 } });
  await health.locator('void-diff-thread[data-side="left"][data-line="14"] void-button', { hasText: 'Cancel' }).click();
  await health.locator('void-diff-line[kind="del"][old="14"]').focus();
  await page.keyboard.press('Enter');
  await health.locator('void-diff-thread[data-side="left"][data-line="14"] void-compose-input textarea').fill('Dropping the 267 status is right.');
  await health.locator('void-button', { hasText: /^\s*Comment\s*$/  }).click();

  await page.getByRole('button', { name: 'Finish review 2' }).click();
  const dialog = page.locator('void-dialog[open]');
  await expect(dialog).toContainText('2 comments');
  await dialog.getByRole('radio', { name: 'Approve' }).click();
  await dialog.getByRole('textbox', { name: 'Review summary' }).fill('LGTM');
  await dialog.getByRole('button', { name: 'Submit review' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByText('Review submitted.')).toBeVisible();

  expect(state.submitted).toEqual([
    {
      state: 'approved',
      body: 'LGTM',
      comments: [
        { path: HEALTH, side: 'right', line: 17, body: 'Closing paren: fine as is.' },
        { path: HEALTH, side: 'left', line: 14, body: 'Dropping the 267 status is right.' },
      ],
    },
  ]);
  // Submitted comments come back as threads; drafts are cleared.
  await expect(health.locator('void-diff-thread[data-side="left"][data-line="14"]')).toContainText('combine-dev');
  await expect(health.locator('.cmb-draft')).toHaveCount(0);
});

test('PR overview links inline comments to the files tab anchor', async ({ page }) => {
  await open(page, PR);
  await expect(page.getByText('Nice start. One naming nit inline.')).toBeVisible();
  await page.getByRole('link', { name: /health\.go:13/ }).click();
  await expect(page).toHaveURL(/tab=files&file=internal%2Finfra%2Fhttpapi%2Fhealth\.go&side=right&line=13/);
  await expect(diffFor(page, HEALTH).locator('void-diff-row.cmb-anchor void-diff-cell[side="right"][line="13"]')).toBeVisible();
});

test('PR merge flow and commits tab', async ({ page }) => {
  const state = await open(page, PR);
  await page.locator('void-tabs-trigger', { hasText: 'Commits' }).click();
  await expect(page).toHaveURL(/tab=commits/);
  await page.getByRole('link', { name: 'feat(ui): scaffold the SolidJS 2 MFE' }).click();
  await expect(page).toHaveURL(/\/combine\/repos\/combine\/commits\/9988776655/);
  await page.goBack();

  await page.getByLabel('Merge method').selectOption('squash');
  await page.locator('void-button', { hasText: 'Merge pull request' }).click();
  await page.locator('void-button', { hasText: 'Confirm merge' }).click();
  await expect(page.locator('.cmb-pr-header void-state', { hasText: /^Merged$/ })).toBeVisible();
  expect(state.merged).toEqual([{ merge_method: 'squash', expected_head_sha: state.pr.head_sha }]);
  await expect(page.locator('void-button', { hasText: 'Merge pull request' })).toHaveCount(0);
});

test('PR checks: failure log and re-run', async ({ page }) => {
  const state = await open(page, `${PR}?tab=checks`);
  await expect(page.getByText('1 failed')).toBeVisible();
  await page.locator('void-button', { hasText: 'View failure log' }).click();
  await expect(page.locator('.cmb-log')).toContainText('--- FAIL: TestHealth');
  await page.locator('void-button', { hasText: 'Re-run failed jobs' }).click();
  await expect(page.getByText('Re-run requested (1 of 3).')).toBeVisible();
  expect(state.reruns).toBe(1);
});

test('compare: no merge base, two-dot toggle and ref switcher', async ({ page }) => {
  await open(page, '/combine/repos/combine/compare?head=orphan');
  await expect(page.getByText('No common history')).toBeVisible();
  await page.locator('void-button', { hasText: 'Compare two-dot' }).click();
  await expect(page).toHaveURL(/mode=two_dot/);
  await expect(page.getByText('2 commits ahead')).toBeVisible();
  await page.getByLabel('Head', { exact: true }).selectOption('feat/combine-ui');
  await expect(page).toHaveURL(/head=feat%2Fcombine-ui/);
  await expect(diffFor(page, HEALTH)).toBeVisible();
});

test('upstream PR: forge link, non-commentable diff, review and merge', async ({ page }) => {
  await open(page, '/combine/repos/combine/upstream/pulls/42');
  const link = page.getByRole('link', { name: /View on forge/ });
  await expect(link).toHaveAttribute('href', 'https://github.com/Work-Fort/Combine/pull/42');
  await expect(link).toHaveAttribute('target', '_blank');
  await expect(link).toHaveAttribute('rel', 'noopener');

  const submit = page.locator('void-button', { hasText: 'Submit review' });
  await expect(submit).toHaveAttribute('disabled', '');
  await page.getByRole('textbox', { name: 'Upstream review body' }).fill('Thanks!');
  await submit.click();
  await expect(page.getByText('Review submitted upstream.')).toBeVisible();

  await page.locator('void-tabs-trigger', { hasText: 'Files changed' }).click();
  await expect(diffFor(page, HEALTH)).not.toHaveAttribute('commentable', '');

  await page.locator('void-button', { hasText: 'Merge on upstream' }).click();
  await page.locator('void-button', { hasText: 'Confirm merge' }).click();
  await expect(page.getByText('Pull Request successfully merged')).toBeVisible();
});

test('upstream PR: truncated file loads in full and the banner is singular', async ({ page }) => {
  const state = await open(page, '/combine/repos/combine/upstream/pulls/42?tab=files&view=unified');
  await expect(page.getByText('Showing 3 of 4 changed files. The remaining 1 file exceeds the diff size limit and is not shown.')).toBeVisible();
  const gen = diffFor(page, 'internal/domain/zz_generated.go');
  await expect(gen.locator('void-diff-empty')).toContainText('too large');
  await gen.locator('void-button', { hasText: 'Load full diff' }).click();
  await expect(gen.locator('void-diff-line[kind="add"]')).toContainText('AddedModifiedRenamed');
  await expect(gen.locator('void-diff-empty')).toHaveCount(0);
  expect(state.fullLoads).toHaveLength(1);
  const u = new URL(state.fullLoads[0], 'http://x');
  expect(u.pathname).toMatch(/\/api\/v1\/repos\/combine\/upstream\/prs\/42\/diff$/);
  expect(u.searchParams.get('path')).toBe('internal/domain/zz_generated.go');
  expect(u.searchParams.get('full')).toBe('true');
});

test('a specific 403 reason is shown instead of the generic denial', async ({ page }) => {
  const state = createState();
  state.forbidClose = 'username belongs to another identity: "kazw"';
  await open(page, '/combine/repos/combine/upstream/pulls/42', state);
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Close pull request on upstream' }).click();
  await page.locator('void-button', { hasText: 'Confirm close' }).click();
  const alert = page.locator('void-alert[color="error"]');
  await expect(alert).toContainText('username belongs to another identity: "kazw". Ask an Assets admin for help.');
  await expect(alert).not.toContainText("You don't have access");
});

test('commit view shows metadata, parents and diff', async ({ page }) => {
  await open(page, '/combine/repos/combine/commits/a1b2c3d');
  await expect(page.getByRole('heading', { level: 1, name: 'feat(ui): diff workspace with void-diff and void-tree' })).toBeVisible();
  await expect(page.getByText('Adds the splitter layout.')).toBeVisible();
  await expect(page.getByText('dev@example.invalid')).toBeVisible();
  await expect(diffFor(page, HEALTH)).toBeVisible();
  await page.locator('dd a', { hasText: '9988776' }).click();
  await expect(page).toHaveURL(/commits\/9988776655/);
});

test('deep links and the disconnected banner', async ({ page }) => {
  await open(page, '/combine?connected=false');
  await expect(page.locator('void-banner[color="warning"]')).toContainText('unreachable');
  await page.evaluate(() =>
    window.dispatchEvent(new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/combine', path: '/combine/repos/org/tools' } })),
  );
  await expect(page.getByRole('heading', { level: 1, name: 'org/tools' })).toBeVisible();
  await open(page, '/combine/repos/missing');
  await expect(page.locator('void-alert-title', { hasText: 'Not found' })).toBeVisible();
});
