// SPDX-License-Identifier: Apache-2.0
// The rules of the WorkFort design guide that Combine applies itself.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';
import { installMockFlow } from './mock-flow';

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

/** The Aurora theme without a skin: the default theme bundle doesn't have it. */
async function useAurora(page: Page) {
  await page.addStyleTag({ path: 'node_modules/@voidable/theme/dist/themes/aurora.css' });
  await page.evaluate(() => document.documentElement.setAttribute('data-void-theme', 'aurora'));
}

test.describe('TestDesignGuidePolishPassTwo', () => {
  for (const { name, path, ready } of [
    { name: 'home', path: '/combine', ready: 'void-table[aria-label="Repositories"] tbody tr' },
    { name: 'home with Flow', path: '/combine?fort=main&attention=1', ready: 'void-table[aria-label="Pull requests that need my attention"] tbody tr' },
    { name: 'pull request', path: `${REPO}/pulls/7`, ready: 'ol[aria-label="Reviews"] li' },
    { name: 'repository overview', path: REPO, ready: 'void-description-list' },
  ]) {
    test(`${name} shows no em-dash`, async ({ page }) => {
      const state = createState();
      // Fields without a value leave their place empty.
      for (const r of state.repos) Object.assign(r, { default_branch: '' });
      await installMockAPI(page, state);
      await installMockFlow(page);
      await page.goto(path);
      await expect(page.locator(ready).first()).toBeVisible();
      await expect(page.locator('void-skeleton')).toHaveCount(0);
      expect(await page.locator('body').innerText()).not.toContain('\u2014');
    });
  }

  test('a draft review comment shows no em-dash', async ({ page }) => {
    await page.addInitScript(() =>
      localStorage.setItem(
        'combine:drafts:combine:7',
        JSON.stringify([{ id: 'd1', path: 'internal/infra/httpapi/health.go', side: 'right', line: 13, body: 'Rename this.' }]),
      ),
    );
    await installMockAPI(page);
    await page.goto(`${REPO}/pulls/7?tab=files&view=unified&file=internal%2Finfra%2Fhttpapi%2Fhealth.go`);
    await expect(page.locator('.cmb-draft')).toContainText('Draft, submitted with your review');
    expect(await page.locator('body').innerText()).not.toContain('\u2014');
  });

  test('the attention switch is hidden without Flow and visible with it', async ({ page }) => {
    await installMockAPI(page);
    await installMockFlow(page);
    const pulls = page.locator('void-table[aria-label="Pull requests"] tbody tr');
    await page.goto('/combine');
    await expect(pulls.first()).toBeVisible();
    await expect(page.getByText('Needs my attention')).toHaveCount(0);
    await expect(page.getByText('Only available in a WorkFort fort with Flow')).toHaveCount(0);

    await page.goto('/combine?fort=main');
    await expect(pulls.first()).toBeVisible();
    await expect(page.getByRole('switch', { name: /Needs my attention/ })).toBeEnabled();
  });

  for (const { path, label } of [
    { path: `${REPO}/pulls/7`, label: 'Pull request #7' },
    { path: `${REPO}/upstream/pulls/42`, label: 'Upstream pull request #42' },
    { path: `${REPO}/issues/14`, label: 'Issue #14' },
    { path: `${REPO}/upstream/issues/61`, label: 'Upstream issue #61' },
  ]) {
    test(`${label} is named in the breadcrumbs only`, async ({ page }) => {
      await installMockAPI(page);
      await page.goto(path);
      await expect(page.locator('void-page-head h1')).toBeVisible();
      await expect(page.getByText(label, { exact: true })).toHaveCount(1);
      await expect(page.locator('void-breadcrumbs')).toContainText(label);
      await expect(page.locator('void-page-head [data-void-type="label"]')).toHaveCount(0);
    });
  }

  test('a Markdown description is formatted and its HTML stays text', async ({ page }) => {
    const state = createState();
    const alerts: string[] = [];
    page.on('dialog', (d) => {
      alerts.push(d.message());
      void d.dismiss();
    });
    state.pr.body = [
      '## Summary',
      'Uses `void-diff` and **bold** text.',
      '',
      '- structured diffs',
      '- inline review threads',
      '',
      '1. first',
      '2. second',
      '',
      '```go',
      'x := "- not a list"',
      '```',
      '<script>alert(1)</script> <img src=x onerror="alert(2)">',
      '[docs](https://example.test/docs) [bad](javascript:alert(3))',
    ].join('\n');
    await installMockAPI(page, state);
    await page.goto(`${REPO}/pulls/7`);
    const text = page.locator('void-prose').first();
    await expect(text.locator('ul > li')).toHaveText(['structured diffs', 'inline review threads']);
    await expect(text.locator('ol > li')).toHaveText(['first', 'second']);
    await expect(text.locator('pre code')).toHaveText('x := "- not a list"');
    await expect(text.getByRole('heading', { name: 'Summary' })).toBeVisible();
    await expect(text.locator('p code')).toHaveText('void-diff');
    await expect(text.locator('strong')).toHaveText('bold');
    await expect(text).toContainText('<script>alert(1)</script>');
    await expect(text.locator('script, img')).toHaveCount(0);
    await expect(text.locator('a')).toHaveCount(1);
    await expect(text.locator('a')).toHaveAttribute('href', 'https://example.test/docs');
    await expect(page.locator('h1')).toHaveCount(1);
    expect(alerts).toEqual([]);
  });

  test('the state of a review looks as it does on Home', async ({ page }) => {
    await installMockAPI(page);
    const style = (path: string, within: string) =>
      page.goto(path).then(() =>
        page
          .locator(`${within} void-state`, { hasText: /^changes requested$/ })
          .first()
          .evaluate((el) => {
            const { textTransform, letterSpacing, fontVariantCaps, fontFamily, fontWeight } = getComputedStyle(el);
            return { textTransform, letterSpacing, fontVariantCaps, fontFamily, fontWeight };
          }),
      );
    const home = await style('/combine', 'void-table[aria-label="Pull requests"]');
    const review = await style(`${REPO}/pulls/7`, 'ol[aria-label="Reviews"]');
    expect(review.textTransform).toBe('none');
    expect(review).toEqual(home);
  });

  for (const { path, label } of [
    { path: `${REPO}/pulls/7`, label: 'Merge pull request' },
    { path: `${REPO}/upstream/pulls/42`, label: 'Merge on upstream' },
  ]) {
    test(`${label} is the standard primary button`, async ({ page }) => {
      await installMockAPI(page);
      const fill = (el: Element) => getComputedStyle(el).backgroundColor;
      const create = page.locator('void-button', { hasText: 'New repository' });
      await page.goto('/combine');
      const plain = await create.evaluate(fill);
      await useAurora(page);
      await expect.poll(() => create.evaluate(fill)).not.toBe(plain);
      const primary = await create.evaluate(fill);
      await page.goto(path);
      await useAurora(page);
      const merge = page.locator('.cmb-merge void-button', { hasText: label });
      await expect(merge).toHaveAttribute('variant', 'filled');
      await expect(merge).toHaveAttribute('color', 'default');
      await expect.poll(() => merge.evaluate(fill)).toBe(primary);
      await merge.click();
      const confirm = page.locator('.cmb-merge void-button', { hasText: 'Confirm merge' });
      await expect(confirm).toHaveAttribute('color', 'default');
    });
  }
});
