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
    { name: 'home', path: '/combine', heading: 'Pull requests' },
    { name: 'repositories', path: '/combine/repositories', heading: 'Repositories' },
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

  test('the lists show sync, CI and review states as a dot and a word', async ({ page }) => {
    await installMockAPI(page);
    await page.goto('/combine/repositories');

    const repos = page.locator('void-table[aria-label="Repositories"]');
    await expect(repos.locator('void-state[color="success"]', { hasText: /^Sync ok$/ }).first()).toBeVisible();
    const failed = repos.locator('void-state[color="error"]', { hasText: /^Sync error$/ });
    await expect(failed.first()).toHaveAttribute('title', 'authentication failed');
    await expect(repos.locator('void-badge', { hasText: /sync/ })).toHaveCount(0);

    await page.goto('/combine');

    const pulls = page.locator('void-table[aria-label="Pull requests"]');
    const column = async (name: string) => {
      await expect(pulls).toBeVisible();
      const heads = await pulls.locator('thead th').allTextContents();
      expect(heads).toContain(name);
      return pulls.locator(`tbody td:nth-child(${heads.indexOf(name) + 1})`);
    };
    await expect((await column('CI')).locator('void-state', { hasText: /^(Passing|Failing|Pending)$/ }).first()).toBeVisible();
    await expect((await column('Review')).locator('void-state[color="warning"]', { hasText: /^Changes requested$/ }).first()).toBeVisible();
    await expect((await column('Status')).locator('void-state', { hasText: /^Open$/ }).first()).toBeVisible();
    await expect(pulls.locator('void-badge')).toHaveCount(0);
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
    { name: 'home', path: '/combine', ready: 'void-table[aria-label="Pull requests"] tbody tr' },
    { name: 'repositories', path: '/combine/repositories', ready: 'void-table[aria-label="Repositories"] tbody tr' },
    { name: 'home with Flow', path: '/combine?fort=main&attention=1', ready: 'void-table[aria-label="Pull requests that need my attention"] tbody tr' },
    { name: 'pull request', path: `${REPO}/pulls/7`, ready: 'ol[aria-label="Reviews"] li' },
    { name: 'repository overview', path: REPO, ready: '.cmb-readme' },
    { name: 'repository branches', path: `${REPO}?tab=refs`, ready: 'void-row' },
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
    await expect(page.getByText('Only available in a WorkFort fort with Workflows')).toHaveCount(0);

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
          .locator(`${within} void-state`, { hasText: /^Changes requested$/ })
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
      await page.goto('/combine/repositories');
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

test.describe('TestDesignGuidePolishPassThree', () => {
  const PULL = `${REPO}/pulls/7`;
  const reviews = (page: Page) => page.locator('ol[aria-label="Reviews"] > li');

  /** The labels of the states in view, once there are any. */
  async function stateLabels(page: Page) {
    await expect(page.locator('void-state').first()).toBeVisible();
    await expect(page.locator('void-skeleton')).toHaveCount(0);
    return (await page.locator('void-state').allInnerTexts()).map((s) => s.trim());
  }

  test('on a phone the review composer ends the page and covers no review', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await installMockAPI(page);
    await page.goto(PULL);
    await expect(reviews(page).first()).toBeVisible();
    const composer = page.locator('.cmb-review-bar');
    expect(await composer.evaluate((el) => getComputedStyle(el).position)).toBe('static');
    // A bar that sticks would move over the reviews as the page scrolls.
    for (const end of [false, true]) {
      await page.evaluate((down) => window.scrollTo(0, down ? document.documentElement.scrollHeight : 0), end);
      const card = (await reviews(page).last().boundingBox())!;
      const bar = (await composer.boundingBox())!;
      expect(bar.y).toBeGreaterThanOrEqual(card.y + card.height);
    }
  });

  test('on a wide screen the review composer ends the page too', async ({ page }) => {
    await installMockAPI(page);
    await page.goto(PULL);
    await expect(page.locator('.cmb-review-bar')).toHaveCSS('position', 'static');
  });

  for (const { name, path, expected } of [
    { name: 'home', path: '/combine', expected: ['Open', 'Passing', 'Failing', 'Pending', 'Changes requested'] },
    { name: 'repositories', path: '/combine/repositories', expected: ['Sync ok', 'Sync error'] },
    { name: 'pull request', path: PULL, expected: ['Open', 'Changes requested'] },
    { name: 'checks', path: `${PULL}?tab=checks`, expected: ['Open'] },
    { name: 'issues', path: `${REPO}/issues`, expected: ['Open'] },
    { name: 'webhooks', path: `${REPO}/webhooks`, expected: ['Active', 'Inactive'] },
  ]) {
    test(`${name} starts its states with a capital letter`, async ({ page }) => {
      await installMockAPI(page);
      await page.goto(path);
      await expect.poll(() => stateLabels(page)).toEqual(expect.arrayContaining(expected));
      for (const label of await stateLabels(page)) expect(label).toMatch(/^([A-Z][^_]*|\d+ checks? failed)$/);
    });
  }

  test('the commits under the title are at least 14px', async ({ page }) => {
    await installMockAPI(page);
    await page.goto(PULL);
    const shas = page.locator('.cmb-shas .cmb-sha');
    await expect(shas).toHaveText([/^base /, /^head /, /^merge base /]);
    for (const size of await shas.evaluateAll((els) => els.map((el) => parseFloat(getComputedStyle(el).fontSize)))) {
      expect(size).toBeGreaterThanOrEqual(14);
    }
  });

  test('the boxes of a pull request are 24px apart', async ({ page }) => {
    await installMockAPI(page);
    await page.goto(PULL);
    await expect(reviews(page).first()).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const gaps = await page.evaluate(() => {
      const boxes = [...document.querySelectorAll('.cmb-pull void-panel')].map((el) => el.getBoundingClientRect());
      return boxes.slice(1).map((b, i) => Math.round(b.top - boxes[i].bottom));
    });
    expect(gaps.length).toBeGreaterThanOrEqual(2);
    expect(new Set(gaps)).toEqual(new Set([24]));
  });

  for (const { name, path, range } of [
    { name: 'home', path: '/combine', range: '1 to 25 of 31' },
    { name: 'the last page of home', path: '/combine?page=2', range: '26 to 31 of 31' },
    { name: 'home with Flow', path: '/combine?fort=main&attention=1', range: '1 to 25 of 31' },
    { name: 'repositories', path: '/combine/repositories', range: undefined },
    { name: 'pull request', path: PULL, range: undefined },
  ]) {
    test(`${name} has no dash in its text`, async ({ page }) => {
      await installMockAPI(page);
      await installMockFlow(page);
      await page.goto(path);
      if (range) await expect(page.locator('.cmb-pagination-range')).toHaveText(range);
      else await expect(page.locator('ol[aria-label="Reviews"] > li, void-table[aria-label="Repositories"] tbody tr').first()).toBeVisible();
      await expect(page.locator('void-skeleton')).toHaveCount(0);
      expect(await page.locator('body').innerText()).not.toMatch(/[\u2013\u2014]/);
    });
  }

  test('the private badge is gray', async ({ page }) => {
    await installMockAPI(page);
    await page.goto('/combine/repositories');
    const badge = page.locator('void-badge', { hasText: /^Private$/ }).first();
    await expect(badge).toBeVisible();
    await useAurora(page);
    // Resolves theme colours to RGB, whatever notation the theme uses.
    const colours = await badge.evaluate((el) => {
      const ctx = document.createElement('canvas').getContext('2d', { willReadFrequently: true })!;
      const rgb = (colour: string) => {
        ctx.clearRect(0, 0, 1, 1);
        ctx.fillStyle = colour;
        ctx.fillRect(0, 0, 1, 1);
        return [...ctx.getImageData(0, 0, 1, 1).data.slice(0, 3)];
      };
      const s = getComputedStyle(el);
      return [s.color, s.borderTopColor, s.backgroundColor].map(rgb);
    });
    // Gray: the channels are close to each other.
    for (const c of colours) expect(Math.max(...c) - Math.min(...c), `rgb(${c})`).toBeLessThanOrEqual(40);
  });

  test('the repository filter has the arrow of a select', async ({ page }) => {
    await installMockAPI(page);
    await page.goto('/combine');
    const filter = page.locator('.cmb-pull-filters void-combobox');
    await expect(filter).toBeVisible();
    await expect(filter.locator('input')).toHaveAttribute('placeholder', 'All repositories');
    const arrow = await filter.evaluate((el) => {
      const s = getComputedStyle(el, '::after');
      const box = el.getBoundingClientRect();
      return {
        mask: s.maskImage,
        fill: s.backgroundColor,
        width: parseFloat(s.width),
        // From the arrow's middle to the middle of the input, and its place from the end.
        offCentre: Math.abs(parseFloat(s.top) + parseFloat(s.height) / 2 - box.height / 2),
        end: parseFloat(s.right),
      };
    });
    expect(arrow.mask).toContain('svg');
    expect(arrow.fill).not.toMatch(/transparent|, 0\)$/);
    expect(arrow.width).toBeGreaterThanOrEqual(12);
    expect(arrow.offCentre).toBeLessThanOrEqual(1);
    expect(arrow.end).toBeGreaterThan(0);
  });
});
