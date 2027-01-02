// SPDX-License-Identifier: Apache-2.0
// The changed files of a pull request at every width: what the page shows,
// which layout opens, and a review that both tabs share.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI, type MockState } from './mock-api';
import { installPreferences, savedPreferences } from './mock-preferences';

const PULL = '/combine/repos/combine/pulls/7';
const FILES = `${PULL}?tab=files`;
const HEALTH = 'internal/infra/httpapi/health.go';
const WIDE = { width: 1440, height: 900 };
const PORTRAIT = { width: 900, height: 1200 };
const PHONE = { width: 390, height: 844 };

const button = (page: Page, name: string | RegExp) => page.getByRole('button', { name, exact: true });
const toolbar = (page: Page) => page.locator('.cmb-diff-toolbar');
const health = (page: Page) => page.locator(`void-diff[data-path="${HEALTH}"]`);
const layoutItem = (page: Page, name: string) => toolbar(page).locator('void-segmented-control-item', { hasText: name });
const finish = (page: Page) => page.getByRole('button', { name: /^Finish review/ });
const reviewForm = (page: Page) => page.locator('.cmb-review-bar');
const expectLayout = (page: Page, layout: 'split' | 'unified') => expect(health(page)).toHaveAttribute('layout', layout);

async function open(page: Page, size: { width: number; height: number }, path = FILES, state: MockState = createState()) {
  await page.setViewportSize(size);
  await installMockAPI(page, state);
  await page.goto(path);
  await expect(page.locator('.cmb-pr-header h1')).toBeVisible();
  if (path === FILES) await expect(health(page)).toBeVisible();
  return state;
}

/** The controls at the end of the diff's bar. */
const rightControls = (page: Page) =>
  toolbar(page).evaluate((bar) => {
    const items = [...bar.children];
    return items
      .slice(items.findIndex((el) => el.localName === 'void-spacer') + 1)
      .filter((el) => el.checkVisibility())
      .map((el) => el.textContent!.replace(/\s+/g, ' ').trim());
  });

const noSidewaysScroll = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);

async function addDraft(page: Page, line: number, text: string) {
  // The start of the line, on its new side.
  await health(page).locator(`void-diff-cell[side="right"][line="${line}"], void-diff-line[new="${line}"]`).click({ position: { x: 4, y: 4 } });
  await health(page).locator(`void-diff-thread[data-line="${line}"] textarea`).fill(text);
  await health(page).locator('void-button', { hasText: /^\s*Comment\s*$/ }).click();
}

test.describe('TestFilesChangedGitViewAndResponsiveSplit', () => {
  test('a wide screen opens Split, with an icon sidebar and one row of controls', async ({ page }) => {
    await open(page, WIDE);
    await expectLayout(page, 'split');

    // The sidebar has only its icons, and the names on hover and focus.
    const sidebar = page.locator('void-sidebar');
    await expect.poll(async () => (await sidebar.boundingBox())!.width).toBeLessThanOrEqual(72);
    const repositories = sidebar.getByRole('link', { name: /^Repositories/ });
    const label = repositories.locator('.cmb-nav-label');
    await expect(label).toHaveCSS('opacity', '0');
    await repositories.hover();
    await expect(label).toHaveCSS('opacity', '1');
    // Beside the sidebar and not cut off by it.
    const [box, bar] = [(await label.boundingBox())!, (await sidebar.boundingBox())!];
    expect(box.x).toBeGreaterThanOrEqual(bar.x + bar.width);
    expect(await label.evaluate((el) => { const r = el.getBoundingClientRect(); el.style.pointerEvents = 'auto'; const hit = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2); el.style.pointerEvents = ''; return el.contains(hit); })).toBe(true);
    await page.mouse.move(700, 5);
    await repositories.focus();
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Tab');
    await expect(label).toHaveCSS('opacity', '1');

    await expect(toolbar(page)).toHaveCount(1);
    await expect(toolbar(page)).toContainText('7 files');
    await expect(toolbar(page)).toContainText('0 of 6 viewed');
    await expect(toolbar(page).locator('void-progress')).toBeVisible();
    expect(await rightControls(page)).toEqual(['Wrap lines', 'SplitUnified', 'Finish review']);
    const middles = await toolbar(page).evaluate((el) => [...el.children].filter((c) => c.localName !== 'void-spacer').map((c) => { const r = c.getBoundingClientRect(); return r.top + r.height / 2; }));
    expect(Math.max(...middles) - Math.min(...middles)).toBeLessThanOrEqual(4);

    const copy = health(page).getByRole('button', { name: 'Copy path', exact: true });
    await expect(copy).toHaveText('');
    await expect(copy.locator('svg')).toBeVisible();
    // The full diff is offered where a file was cut, and nowhere else.
    await expect(button(page, 'Load full diff')).toHaveCount(1);
    await expect(page.locator('.cmb-review-bar')).toHaveCount(0);

    await health(page).locator('void-checkbox').click();
    await expect(toolbar(page)).toContainText('1 of 6 viewed');
    await expect(page.locator(`void-tree-item[value="${HEALTH}"]`).getByRole('img', { name: 'Viewed' })).toBeVisible();

    await page.getByRole('tab', { name: 'Overview' }).click();
    await expect.poll(async () => (await sidebar.boundingBox())!.width).toBeGreaterThan(150);
  });

  test('compare and commit also have the icon sidebar, without a review', async ({ page }) => {
    await page.setViewportSize(WIDE);
    await installMockAPI(page);
    for (const path of ['compare?base=master&head=feat%2Fcombine-ui', 'commits/a1b2c3d']) {
      await page.goto(`/combine/repos/combine/${path}`);
      await expect(health(page)).toBeVisible();
      await expect.poll(async () => (await page.locator('void-sidebar').boundingBox())!.width).toBeLessThanOrEqual(72);
      await expect(finish(page)).toHaveCount(0);
      await expect(page.getByText(/viewed/i)).toHaveCount(0);
    }
    await page.setViewportSize(PORTRAIT);
    await expect(toolbar(page).getByRole('button', { name: 'More actions' })).toBeVisible();
  });

  test('portrait opens Unified, with the files in a drawer', async ({ page }) => {
    await open(page, PORTRAIT);
    await expectLayout(page, 'unified');
    expect(await rightControls(page)).toEqual(['SplitUnified', 'Finish review']);
    await expect(page.locator('void-tree')).toBeHidden();
    await expect(page.getByLabel('Merge method')).toHaveCount(0);

    await button(page, 'More actions').click();
    await expect(page.getByRole('menuitemcheckbox', { name: 'Wrap lines' })).toHaveAttribute('aria-checked', 'false');
    await expect(page.getByRole('menuitemradio', { name: 'Create a merge commit' })).toHaveAttribute('aria-checked', 'true');
    await page.getByRole('menuitemcheckbox', { name: 'Wrap lines' }).click();
    await expect(health(page)).toHaveAttribute('wrap', '');

    await button(page, 'Files 7').click();
    const drawer = page.locator('void-drawer[open]');
    await expect(drawer.getByRole('searchbox', { name: 'Filter files' })).toBeVisible();
    await drawer.locator('void-tree-item[value="web/src/lib/routes.ts"] > void-tree-item-label').click();
    await expect(drawer).toBeHidden();
    await expect(page.locator('void-diff[data-path="web/src/lib/routes.ts"] void-diff-title')).toBeInViewport();
    expect(await noSidewaysScroll(page)).toBe(true);
  });

  test('a phone opens Unified, with the buttons in a bar of their own', async ({ page }) => {
    const state = await open(page, PHONE);
    await expectLayout(page, 'unified');
    await expect(toolbar(page).locator('void-segmented-control')).toHaveCount(0);
    await expect(health(page)).not.toHaveAttribute('line-numbers', '');
    await expect(toolbar(page)).toContainText('0 of 6 viewed');
    await expect(button(page, 'Files 7')).toBeVisible();

    const bar = page.locator('.cmb-bottom-bar');
    await expect(bar.getByRole('button')).toHaveText([/Finish review/, 'Merge pull request']);
    await expect(button(page, 'Merge pull request')).toHaveCount(1);
    for (const b of await bar.locator('void-button').all()) expect((await b.boundingBox())!.height).toBeGreaterThanOrEqual(44);
    await expect(bar).toBeInViewport({ ratio: 0.99 });
    // At the end of the page the last line of code is above the bar.
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const last = (await page.locator('void-diff').last().boundingBox())!;
    expect(last.y + last.height).toBeLessThanOrEqual((await bar.boundingBox())!.y);
    expect(await noSidewaysScroll(page)).toBe(true);

    await button(page, 'More actions').click();
    await expect(page.getByRole('menuitemcheckbox', { name: 'Wrap lines' })).toBeVisible();
    await page.getByRole('menuitemradio', { name: 'Squash and merge' }).click();
    await button(page, 'More actions').click();
    await expect(page.getByRole('menuitemradio', { name: 'Squash and merge' })).toHaveAttribute('aria-checked', 'true');
    await page.keyboard.press('Escape');

    // The chosen way to merge is the same at every size.
    await page.setViewportSize(WIDE);
    await expect(page.getByLabel('Merge method')).toHaveValue('squash');
    await page.setViewportSize(PHONE);
    await button(page, 'Merge pull request').click();
    await button(page, 'Confirm merge').click();
    await expect(page.locator('.cmb-pr-header void-state', { hasText: /^Merged$/ })).toBeVisible();
    expect(state.merged).toEqual([expect.objectContaining({ merge_method: 'squash' })]);
    // Merged: neither button is left, and there is nothing to view.
    await expect(bar).toHaveCount(0);
    await expect(finish(page)).toHaveCount(0);
    await expect(page.getByText(/of 6 viewed/)).toHaveCount(0);
  });

  for (const [name, size] of [['wide', WIDE], ['portrait', PORTRAIT], ['phone', PHONE]] as const) {
    test(`${name}: a merge that is blocked keeps its button and says why`, async ({ page }) => {
      const state = createState();
      state.pr.mergeable = false;
      await open(page, size, FILES, state);
      await expect(button(page, 'Merge pull request')).toBeDisabled();
      await expect(page.getByText('Merge conflicts must be resolved before merging.')).toBeVisible();
      await expect(finish(page)).toBeEnabled();
    });
  }

  test('the width switches the layout, and each width keeps its own choice', async ({ page }) => {
    await installPreferences(page);
    await open(page, WIDE);
    await expectLayout(page, 'split');
    await page.setViewportSize(PORTRAIT);
    await expectLayout(page, 'unified');
    await page.setViewportSize({ width: 1000, height: 900 });
    await expectLayout(page, 'split');
    await page.setViewportSize({ width: 999, height: 900 });
    await expectLayout(page, 'unified');

    // Split on a narrow screen doesn't change the wide one, and the other way round.
    await layoutItem(page, 'Split').click();
    await expectLayout(page, 'split');
    await page.setViewportSize(WIDE);
    await layoutItem(page, 'Unified').click();
    await expectLayout(page, 'unified');
    await page.setViewportSize(PORTRAIT);
    await expectLayout(page, 'split');
    // Never on a phone.
    await page.setViewportSize(PHONE);
    await expectLayout(page, 'unified');
    expect(await savedPreferences(page)).toEqual({ diffLayoutWide: 'unified', diffLayoutNarrow: 'split' });
    await page.reload();
    await expectLayout(page, 'unified');
    await page.setViewportSize(PORTRAIT);
    await expectLayout(page, 'split');
  });

  test('turning the screen keeps the reader at the same line', async ({ page }) => {
    await open(page, { width: 1440, height: 700 });
    const line = (n: number) => health(page).locator(`void-diff-cell[side="right"][line="${n}"], void-diff-line[new="${n}"]`);
    // Distance of the line from the top of what scrolls the code.
    const offset = async (n: number, wide: boolean) =>
      (await line(n).boundingBox())!.y - (wide ? (await page.locator('.cmb-files-pane').boundingBox())!.y : 0);
    const top = (await health(page).locator('void-diff-title').boundingBox())!.height;

    await page.locator('.cmb-files-pane').evaluate((pane) => {
      const target = pane.querySelector('void-diff-cell[side="right"][line="16"]')!;
      pane.scrollTop += target.getBoundingClientRect().top - pane.getBoundingClientRect().top - 60;
    });
    await page.waitForTimeout(150);
    const before = await offset(16, true);
    expect(before).toBeGreaterThanOrEqual(top - 1);
    for (const [size, wide] of [[{ width: 700, height: 700 }, false], [{ width: 1440, height: 700 }, true], [{ width: 390, height: 700 }, false]] as const) {
      await page.setViewportSize(size);
      await expectLayout(page, wide ? 'split' : 'unified');
      await expect.poll(async () => Math.abs((await offset(16, wide)) - before)).toBeLessThanOrEqual(24);
      // Long enough for the page to count as being read again.
      await page.waitForTimeout(300);
    }
  });

  test('a comment that is being written stays when the screen turns', async ({ page }) => {
    await open(page, WIDE);
    await health(page).locator('void-diff-cell[side="right"][line="17"]').click({ position: { x: 4, y: 4 } });
    const input = health(page).locator('void-diff-thread[data-line="17"] textarea');
    await input.fill('Half a sentence');
    await page.setViewportSize(PORTRAIT);
    await expectLayout(page, 'unified');
    await expect(input).toHaveValue('Half a sentence');
  });

  test('both tabs share one review, which Finish review submits', async ({ page }) => {
    const state = await open(page, WIDE);
    await expect(finish(page)).toHaveText('Finish review');
    await addDraft(page, 17, 'Close the block on its own line.');
    await expect(finish(page)).toHaveText(/Finish review\s*1/);
    await addDraft(page, 14, 'A label for people?');
    await expect(finish(page)).toHaveText(/Finish review\s*2/);

    await page.getByRole('tab', { name: 'Overview' }).click();
    await expect(reviewForm(page)).toContainText('2 comments');
    await reviewForm(page).locator('textarea').fill('Two small things.');
    await reviewForm(page).getByLabel('Review verdict').selectOption('changes_requested');
    for (const size of [WIDE, PHONE]) {
      await page.setViewportSize(size);
      await expect(reviewForm(page)).toHaveCSS('position', 'static');
      // Measured together: at a new width the head of the page gets its other
      // buttons a moment later, which moves both.
      const gap = await reviewForm(page).evaluate((form) => {
        const review = [...document.querySelectorAll('ol[aria-label="Reviews"] > li')].at(-1)!;
        return form.getBoundingClientRect().top - review.getBoundingClientRect().bottom;
      });
      expect(gap).toBeGreaterThanOrEqual(0);
    }
    await page.setViewportSize(WIDE);

    await page.getByRole('tab', { name: 'Files changed' }).click();
    await finish(page).click();
    const dialog = page.locator('void-dialog[open]', { hasText: 'Finish review' });
    await expect(dialog.getByRole('radio')).toHaveCount(3);
    await expect(dialog.getByRole('radio', { name: 'Request changes' })).toBeChecked();
    await expect(dialog.getByRole('textbox', { name: 'Review summary' })).toHaveValue('Two small things.');
    await dialog.getByRole('button', { name: 'Submit review' }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText('Review submitted.')).toBeVisible();
    await expect(finish(page)).toHaveText('Finish review');
    expect(state.submitted).toEqual([
      expect.objectContaining({ state: 'changes_requested', body: 'Two small things.', comments: [expect.objectContaining({ line: 17 }), expect.objectContaining({ line: 14 })] }),
    ]);
    await page.getByRole('tab', { name: 'Overview' }).click();
    await expect(reviewForm(page)).not.toContainText('comment');
    await expect(reviewForm(page).locator('textarea')).toHaveValue('');
  });

  test('a review that fails keeps what was written', async ({ page }) => {
    await open(page, WIDE);
    await page.route('**/pulls/7/reviews', (route) =>
      route.request().method() === 'POST' ? route.fulfill({ status: 500, json: { error: 'boom' } }) : route.fallback(),
    );
    await addDraft(page, 17, 'Keep me.');
    await finish(page).click();
    const dialog = page.locator('void-dialog[open]', { hasText: 'Finish review' });
    await dialog.getByRole('textbox', { name: 'Review summary' }).fill('And me.');
    await dialog.getByRole('button', { name: 'Submit review' }).click();
    await expect(dialog.getByRole('alert')).toBeVisible();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(finish(page)).toHaveText(/Finish review\s*1/);
    await finish(page).click();
    await expect(dialog.getByRole('textbox', { name: 'Review summary' })).toHaveValue('And me.');
  });

  for (const [path, merge, sent] of [
    [FILES, 'Merge pull request', 'Review submitted.'],
    ['/combine/repos/combine/upstream/pulls/42?tab=files', 'Merge on upstream', 'Review submitted upstream.'],
  ]) {
    test(`a phone shows the result of a review and a failed merge at the buttons: ${merge}`, async ({ page }) => {
      await open(page, PHONE, path);
      await page.route('**/merge', (route) => route.fulfill({ status: 409, json: { error: 'The head has changed.' } }));
      await page.locator('void-diff').last().scrollIntoViewIfNeeded();
      await finish(page).click();
      const dialog = page.locator('void-dialog[open]', { hasText: 'Finish review' });
      await dialog.getByRole('radio', { name: 'Approve' }).click();
      await dialog.getByRole('button', { name: 'Submit review' }).click();
      await expect(page.getByText(sent)).toBeInViewport();
      await button(page, merge).click();
      await button(page, 'Confirm merge').click();
      await expect(page.getByText('The head has changed.')).toBeInViewport();
      await expect(button(page, merge)).toBeEnabled();
    });
  }

  test('the open count in the sidebar follows a merge at once', async ({ page }) => {
    await open(page, WIDE, PULL);
    const count = page.locator('void-nav-links a', { hasText: 'Pull requests' }).locator('.cmb-count');
    await expect(count).toHaveText('31');
    await button(page, 'Merge pull request').click();
    await button(page, 'Confirm merge').click();
    await expect(count).toHaveText('30');
  });

  test('file headers have no zeros, and hunks no raw header', async ({ page }) => {
    await open(page, WIDE);
    const counts = (path: string) => page.locator(`void-diff[data-path="${path}"] void-diff-actions`).locator('.cmb-add, .cmb-del');
    await expect(counts(HEALTH)).toHaveText(['+8', '−4']);
    await expect(counts('docs/headless-ui.md')).toHaveText(['−3']);
    await expect(counts('internal/app/backend/forge_ci.go')).toHaveCount(0);
    for (const layout of ['Split', 'Unified']) {
      await layoutItem(page, layout).click();
      await expectLayout(page, layout === 'Split' ? 'split' : 'unified');
      await expect(page.locator('.cmb-files-pane')).not.toContainText('@@');
    }
    await expect(health(page).getByRole('button', { name: 'Show 9 lines above' })).toBeVisible();
  });

  test('the icon sidebar has the counts in its labels', async ({ page }) => {
    await open(page, WIDE);
    const link = page.locator('void-sidebar').getByRole('link', { name: 'Pull requests 31', exact: true });
    const label = link.locator('.cmb-nav-label');
    // Nothing is drawn on the icon.
    await expect(link.locator(':scope > *:not(svg, .cmb-nav-label)')).toHaveCount(0);
    await expect(label).toHaveCSS('opacity', '0');
    await link.hover();
    await expect(label).toHaveCSS('opacity', '1');
    await expect(label.locator('.cmb-count')).toHaveText('31');
  });

  test('a long name in the file list ends with an ellipsis, away from the numbers', async ({ page }) => {
    await installPreferences(page, { diffTreeSize: 16 });
    await open(page, WIDE);
    const item = page.locator('.cmb-tree-pane void-tree-item[value="internal/domain/zz_generated.go"]');
    const label = item.locator('void-tree-item-label');
    await expect.poll(() => label.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
    await expect(label).toHaveCSS('text-overflow', 'ellipsis');
    const gap = await item.evaluate((el) => {
      const name = el.querySelector('void-tree-item-label')!;
      const textEnd = name.getBoundingClientRect().right - parseFloat(getComputedStyle(name).paddingRight);
      return el.querySelector('.cmb-add')!.getBoundingClientRect().left - textEnd;
    });
    expect(gap).toBeGreaterThanOrEqual(8);
  });

  test('scrolled down, the code goes to the end of the window', async ({ page }) => {
    await open(page, WIDE);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const end = () => page.locator('.cmb-files-pane').evaluate((el) => Math.abs(window.innerHeight - el.getBoundingClientRect().bottom));
    await expect.poll(end).toBeLessThanOrEqual(1);
    await expect(toolbar(page)).toBeInViewport();
  });

  test('a draft comment is a normal box with a state', async ({ page }) => {
    await open(page, WIDE);
    await addDraft(page, 17, 'Close the block on its own line.');
    const draft = health(page).locator('.cmb-draft');
    await expect(draft.locator('void-state[color="caution"]')).toHaveText('Pending');
    await expect(draft).toHaveCSS('border-top-style', 'solid');
  });

  for (const [path, author, branch] of [
    [PULL, 'combine-dev', 'feat/combine-ui'],
    ['/combine/repos/combine/upstream/pulls/42', 'octo-contrib', 'fix/ui-hash'],
  ]) {
    test(`on a phone the files have a short head: ${path}`, async ({ page }) => {
      await open(page, PHONE, `${path}?tab=files`);
      const facts = page.locator('.cmb-pr-facts');
      await expect(facts).toHaveText(new RegExp(`^\\s*Open\\s*${author}\\s*$`));
      expect((await facts.boundingBox())!.height).toBeLessThanOrEqual(32);
      await page.getByRole('tab', { name: 'Overview' }).click();
      await expect(facts).toContainText(branch);
      await expect(facts).toContainText('opened');
      await expect(facts).toContainText('base');
      // Only a phone needs the room.
      await page.getByRole('tab', { name: 'Files changed' }).click();
      await expect(facts).not.toContainText(branch);
      await page.setViewportSize(PORTRAIT);
      await expect(facts).toContainText(branch);
    });
  }

  test('lines in the menu separate the view, the ways to merge and the rest', async ({ page }) => {
    const menu = () =>
      page.locator('void-dropdown-menu-content:visible').evaluate((el) => [...el.children].map((c) => (c.localName === 'void-dropdown-menu-separator' ? '-' : c.textContent!.trim())));
    const merge = ['Create a merge commit', 'Squash and merge'];
    await open(page, PHONE);
    for (const size of [PHONE, PORTRAIT]) {
      await page.setViewportSize(size);
      await button(page, 'More actions').click();
      await expect.poll(menu).toEqual(['Wrap lines', '-', ...merge, '-', 'Edit details', 'Close pull request']);
      await page.keyboard.press('Escape');
    }
    await page.setViewportSize(WIDE);
    await button(page, 'More actions').click();
    await expect.poll(menu).toEqual(['Edit details', 'Close pull request']);
  });

  for (const [name, size] of [['wide', WIDE], ['portrait', PORTRAIT], ['phone', PHONE]] as const) {
    test(`${name}: failed checks are named at the merge button, which stays on`, async ({ page }) => {
      await open(page, size);
      const failure = page.locator('.cmb-failure', { hasText: /^\s*1 check failed\s*$/ });
      await expect(failure).toBeVisible();
      // A triangle, not the dot of the other states.
      await expect(failure.locator('svg')).toBeVisible();
      await expect(page.locator('void-state', { hasText: /checks? failed/ })).toHaveCount(0);
      await expect(button(page, 'Merge pull request')).toBeEnabled();
      expect(await noSidewaysScroll(page)).toBe(true);

      let failed = 2;
      await page.route('**/ci/checks?*', (route) =>
        route.fulfill({ json: { repo: 'combine', upstream: 'x', sha: 'x', summary: { total: 3, passed: 3 - failed, failed, pending: 0, other: 0 }, checks: [] } }),
      );
      await page.reload();
      await expect(page.getByText('2 checks failed')).toBeVisible();
      failed = 0;
      await page.reload();
      await expect(health(page)).toBeVisible();
      await expect(page.getByText(/checks? failed/)).toHaveCount(0);
    });

    test(`${name}: a draft on the upstream can't be merged, and says why`, async ({ page }) => {
      const state = createState();
      state.upstreamPR.draft = true;
      await open(page, size, '/combine/repos/combine/upstream/pulls/42?tab=files', state);
      await expect(button(page, 'Merge on upstream')).toBeDisabled();
      await expect(page.getByText('This pull request is still a draft.')).toBeVisible();
    });
  }

  test('lists: the filters are 24px below the title, and empty values have no label on a phone', async ({ page }) => {
    await installMockAPI(page);
    for (const size of [WIDE, PHONE]) {
      await page.setViewportSize(size);
      for (const [path, first] of [['/combine', '.cmb-pull-filters'], ['/combine/repositories', '.cmb-list-filter']]) {
        await page.goto(path);
        const head = (await page.locator('void-page-head').boundingBox())!;
        const filters = (await page.locator(first).boundingBox())!;
        expect(Math.round(filters.y - head.y - head.height)).toBe(24);
      }
    }
    await page.goto('/combine');
    const row = page.locator('void-table[aria-label="Pull requests"] tbody tr', { hasText: '#100' });
    await expect(row.locator('td[data-label="CI"]')).toBeVisible();
    await expect(row.locator('td[data-label="Review"]')).toBeHidden();
  });
});
