// SPDX-License-Identifier: Apache-2.0
// The page of a repository: its files at a branch or tag, and the other tabs.
import { expect, test, type Page } from '@playwright/test';
import { cloneURL, createState, installMockAPI, type MockState } from './mock-api';
import { DEEP_FILE, MASTER_SHA, SYNCER } from './mock-code';

const REPO = '/combine/repos/combine';
const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'portrait', width: 900, height: 1440 },
  { name: 'phone', width: 390, height: 844 },
];
const TABS = ['Code', 'Pull requests', 'Issues', 'Commits', 'Branches and tags', 'Container images'];

const at = (path: string, more = '') => `${REPO}?path=${encodeURIComponent(path)}${more}`;
const file = (page: Page, path: string) => page.locator(`.cmb-file[data-path="${path}"]`);
const line = (page: Page, n: number) => page.locator(`.cmb-line[data-line="${n}"]`);
const treeItem = (page: Page, path: string) => page.locator(`void-tree-item[value="${path}"] > void-tree-item-label`);
const branch = (page: Page) => page.getByLabel('Branch or tag');
const query = (page: Page) => Object.fromEntries(new URL(page.url()).searchParams);

async function open(page: Page, path = REPO, state: MockState = createState()) {
  await installMockAPI(page, state);
  await page.goto(path);
  await expect(page.getByRole('heading', { level: 1, name: 'combine', exact: true })).toBeVisible();
  return state;
}

async function expectNoSidewaysScroll(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
}

test.describe('TestRepositoryCodeBrowserMFE', () => {
  test('many folders scroll by themselves, with the branch and the search in view', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 420 });
    await open(page, at('internal/testdata/long.go', '&line=200'));
    const list = page.locator('.cmb-code-files');
    await expect.poll(() => list.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
    await expect(line(page, 200)).toBeInViewport();
    await expect(treeItem(page, 'internal/testdata/long.go')).toBeInViewport();
    await expect(branch(page)).toBeInViewport();
    await expect(page.getByRole('searchbox', { name: 'Find a file' })).toBeInViewport();
  });

  test('a phone has one line of facts, and the others in the menu', async ({ page, context }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await context.route('https://github.com/**', (route) => route.fulfill({ contentType: 'text/html', body: 'upstream' }));
    const state = await open(page);
    const facts = page.locator('.cmb-repo-facts');
    await expect(facts).toHaveText(/^\s*Public\s*Synced \d+ \w+ ago\s*$/);
    await expect(facts.locator('void-state')).toHaveAttribute('color', 'success');
    expect((await facts.boundingBox())!.height).toBeLessThanOrEqual(32);
    expect((await page.locator('.cmb-file').boundingBox())!.y).toBeLessThan(500);
    await page.getByRole('button', { name: 'More actions' }).click();
    await expect(page.getByRole('menuitem', { name: /^Updated / })).toHaveAttribute('aria-disabled', 'true');
    const popup = page.waitForEvent('popup');
    await page.getByRole('menuitem', { name: 'Open upstream' }).click();
    await expect(await popup).toHaveURL('https://github.com/Work-Fort/Combine');

    // Never synced to a known time, and a failure: both as on a wide screen.
    const repo = state.repos[0] as Record<string, unknown>;
    repo.upstream_last_sync_at = undefined;
    await page.reload();
    await expect(facts).toHaveText(/^\s*Public\s*Sync ok\s*$/);
    Object.assign(repo, { upstream_last_sync_at: new Date().toISOString(), upstream_last_sync_status: 'error', upstream_last_sync_error: 'authentication failed' });
    await page.reload();
    await expect(facts).toHaveText(/^\s*Public\s*Sync error\s*$/);
    await expect(facts.locator('void-state')).toHaveAttribute('title', 'authentication failed');
  });

  test('the issues are counted after the page is there, and more than a page of them as 50+', async ({ page }) => {
    await installMockAPI(page);
    let answer = () => {};
    const held = new Promise<void>((resolve) => (answer = resolve));
    let pageThere: boolean | undefined;
    await page.route('**/repos/combine/upstream/issues?*', async (route) => {
      pageThere ??= await page.locator('.cmb-code-browser').isVisible();
      await held;
      const issues = Array.from({ length: 50 }, (_, i) => ({ number: i + 1, title: `Issue ${i + 1}`, state: 'open', author: 'octo-contrib' }));
      await route.fulfill({ json: { repo: 'combine', upstream: 'Work-Fort/Combine', issues, next_cursor: 'next' } });
    });
    await page.goto(at(SYNCER));
    await expect(line(page, 2)).toContainText('package sync');
    const tab = page.getByRole('tab', { name: 'Issues' });
    await expect(tab).toHaveText(/^Issues\s*$/);
    answer();
    await expect(tab).toHaveText(/^Issues\s+50\+$/);
    expect(pageThere).toBe(true);
  });

  for (const { name, ...viewport } of VIEWPORTS) {
    const wide = viewport.width >= 1000;
    /** Shows the folders, which narrow screens have in a drawer. */
    const showFiles = async (page: Page) => {
      if (!wide) await page.getByRole('button', { name: 'Files', exact: true }).click();
      await expect(page.locator('void-tree')).toBeVisible();
    };

    test.describe(name, () => {
      test.use({ viewport });

      test('opens on Code with the folders and the README', async ({ page }) => {
        await open(page);
        await expect(page.getByRole('tab', { name: 'Code' })).toHaveAttribute('aria-selected', 'true');
        const readme = file(page, 'README.md');
        await expect(readme.locator('void-prose').getByRole('heading', { name: 'Combine' })).toBeVisible();
        await expect(readme).toContainText('<script>');
        expect(await page.evaluate(() => 'hacked' in window)).toBe(false);

        await expect(page.getByRole('button', { name: 'Files', exact: true })).toHaveCount(wide ? 0 : 1);
        await expect(page.locator('void-tree')).toBeVisible({ visible: wide });
        await showFiles(page);
        // Folders come first.
        await expect(page.locator('void-tree > void-tree-item > void-tree-item-label')).toHaveText(['cmd', 'docs', 'internal', 'web', 'go.mod', 'LICENSE.md', 'mise.toml', 'README.md']);
        await treeItem(page, 'docs/').click();
        await expect(page).toHaveURL(/path=docs%2F$/);
        await expect(treeItem(page, 'docs/logo.png')).toBeVisible();
        await expect(file(page, 'docs/README.md')).toContainText('How the docs are organized');
        await expectNoSidewaysScroll(page);
      });

      test('loads a folder only when it opens, and shows one without a README as a list', async ({ page }) => {
        const asked: string[] = [];
        page.on('request', (r) => {
          const url = new URL(r.url());
          if (url.pathname.endsWith('/tree')) asked.push(url.searchParams.get('path') ?? '');
        });
        await open(page);
        await showFiles(page);
        await expect(treeItem(page, 'internal/')).toBeVisible();
        expect(asked).toEqual(['']);
        await treeItem(page, 'internal/').click();
        await treeItem(page, 'internal/sync/').click();
        await treeItem(page, SYNCER).click();
        await expect(file(page, SYNCER)).toBeVisible();
        expect(asked).toEqual(['', 'internal', 'internal/sync']);
        // The drawer closes with the choice of a file.
        await expect(page.getByRole('dialog')).toHaveCount(0);

        await page.locator('.cmb-file-head').getByRole('link', { name: 'sync', exact: true }).click();
        await expect(page.locator('.cmb-folder a')).toHaveText(['backoff.go', 'syncer.go', 'syncer_test.go']);
      });

      test('shows a file before its last commit is known, and nothing moves', async ({ page }) => {
        await installMockAPI(page);
        let answer = () => {};
        const held = new Promise<void>((resolve) => (answer = resolve));
        await page.route('**/repos/combine/commits?*', async (route) => {
          await held;
          await route.fallback();
        });
        await page.goto(at(SYNCER));
        await expect(line(page, 2)).toContainText('package sync');
        await expect(line(page, 2).locator('.void-tok-keyword')).toHaveText('package');
        await expect(file(page, SYNCER).locator('.cmb-file-head')).toContainText(/internal \/ sync \/ syncer\.go/);
        await expect(file(page, SYNCER).locator('.cmb-file-head')).toContainText('42 lines, 958 B');
        await expect(page.locator('.cmb-code')).toHaveCSS('font-variant-ligatures', 'none');
        const bar = page.locator('.cmb-last-commit');
        await expect(bar).toHaveAttribute('aria-busy', 'true');
        const before = [await bar.boundingBox(), await file(page, SYNCER).boundingBox()];
        answer();
        await expect(bar).toContainText('combine-dev');
        await expect(bar).toContainText('feat(ui): diff workspace');
        await expect(bar).toContainText('a1b2c3d');
        await expect(bar.locator('time')).toBeVisible();
        expect([await bar.boundingBox(), await file(page, SYNCER).boundingBox()]).toEqual(before);
        await expectNoSidewaysScroll(page);
      });

      test('a chosen line is in the URL, and a shared URL restores branch, file and line', async ({ page }) => {
        await open(page, at('internal/testdata/long.go'));
        await line(page, 3).locator('a').click();
        await expect(line(page, 3)).toHaveClass(/cmb-line-selected/);
        expect(query(page)).toEqual({ path: 'internal/testdata/long.go', line: '3' });
        await line(page, 5).locator('a').click();
        await expect(page.locator('.cmb-line-selected')).toHaveCount(1);
        await page.keyboard.press('ArrowDown');
        await page.keyboard.press('Enter');
        await expect(line(page, 6)).toHaveClass(/cmb-line-selected/);

        await page.goto(at('internal/testdata/long.go', '&ref=feat%2Fcombine-ui&line=300'));
        await expect(branch(page)).toHaveValue('feat/combine-ui');
        await expect(line(page, 300)).toHaveClass(/cmb-line-selected/);
        await expect(line(page, 300)).toBeInViewport();
        await showFiles(page);
        await expect(page.locator('void-tree-item[selected]')).toHaveAttribute('value', 'internal/testdata/long.go');
      });

      test('switches to a tag and back, and stays at the file', async ({ page }) => {
        await open(page, at(SYNCER));
        await expect(branch(page)).toHaveValue('master');
        await branch(page).selectOption('v0.21.0');
        await expect(line(page, 1)).toContainText('package sync // 0.21');
        expect(query(page)).toEqual({ ref: 'v0.21.0', path: SYNCER });
        // A branch at the same commit as another one has links of its own.
        await branch(page).selectOption('feat/combine-ui');
        await expect(line(page, 1).locator('a')).toHaveAttribute('href', /ref=feat%2Fcombine-ui/);
        await expect(page.getByRole('link', { name: 'History', exact: true })).toHaveAttribute('href', /ref=feat%2Fcombine-ui/);
        await branch(page).selectOption('master');
        await expect(line(page, 1)).toContainText('keeps repositories up to date');
        expect(query(page)).toEqual({ path: SYNCER });
        await expect(line(page, 1).locator('a')).not.toHaveAttribute('href', /ref=/);
        await page.goBack();
        await expect(branch(page)).toHaveValue('feat/combine-ui');
        await page.goBack();
        await expect(branch(page)).toHaveValue('v0.21.0');
        await expect(line(page, 1)).toContainText('0.21');
      });

      test('finds a file in the whole repository', async ({ page }) => {
        await open(page);
        await showFiles(page);
        const asked = page.waitForRequest(/\/repos\/combine\/paths\?/);
        await page.getByRole('searchbox', { name: 'Find a file' }).fill('inline-thr');
        const params = new URL((await asked).url()).searchParams;
        expect(params.get('q')).toBe('inline-thr');
        expect(params.get('ref')).toBe(MASTER_SHA);
        await expect(page.locator('void-tree-item')).toHaveCount(1);
        await treeItem(page, DEEP_FILE).click();
        await expect(line(page, 1)).toContainText('InlineThread');
        expect(query(page).path).toBe(DEEP_FILE);
        await showFiles(page);
        await expect(treeItem(page, DEEP_FILE)).toBeVisible();
        await page.getByRole('searchbox', { name: 'Find a file' }).fill('nothing-like-this');
        await expect(page.getByText('No files match “nothing-like-this”.')).toBeVisible();
        await expect(page.getByText(/^Showing the first/)).toHaveCount(0);

        const paths = Array.from({ length: 500 }, (_, i) => `internal/generated/part_${i}.go`);
        await page.route('**/repos/combine/paths?*', (route) => route.fulfill({ json: { ref: MASTER_SHA, commit_sha: MASTER_SHA, paths, truncated: true } }));
        await page.getByRole('searchbox', { name: 'Find a file' }).fill('part');
        await expect(page.getByText('Showing the first 500 matches. Type more to find your file.', { exact: true })).toBeInViewport();
        await expect(page.locator('void-tree-item')).toHaveCount(500);
      });

      test('shows pictures, and says why another file is not shown', async ({ page }) => {
        await open(page, at('docs/logo.png'));
        const picture = file(page, 'docs/logo.png').locator('img');
        await expect.poll(() => picture.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(5);
        expect(await picture.getAttribute('src')).toMatch(/\/download\?.*inline=1/);

        for (const [path, text] of [
          ['internal/testdata/pack.bin', 'This is a binary file and cannot be shown here.'],
          ['docs/broken.png', 'This is a binary file and cannot be shown here.'],
          ['internal/testdata/dump.sql', 'This file is too large to show here.'],
        ]) {
          await page.goto(at(path));
          await expect(page.getByText(text, { exact: true })).toBeVisible();
          await expect(page.locator('.cmb-code')).toHaveCount(0);
          const link = page.getByRole('link', { name: 'Download file', exact: true });
          const url = new URL((await link.getAttribute('href'))!, page.url());
          expect(url.pathname).toMatch(new RegExp(`/repos/combine/revisions/${MASTER_SHA}/download$`));
          expect(Object.fromEntries(url.searchParams)).toEqual({ repo_id: 'repo-1', path });
          const saved = page.waitForEvent('download');
          await link.click();
          expect((await saved).suggestedFilename()).toBe(path.split('/').pop());
        }
        // HTML in a file is text.
        await page.goto(at('internal/testdata/html.txt'));
        await expect(line(page, 1)).toContainText('<img src=x');
        await expect(page.locator('.cmb-code img')).toHaveCount(0);
      });

      test('copies the path, and offers the download', async ({ page }) => {
        await page.addInitScript(() => {
          Object.defineProperty(navigator, 'clipboard', { value: { writeText: async (t: string) => void ((window as unknown as { copied: string }).copied = t) } });
        });
        await open(page, at(SYNCER));
        await page.getByRole('button', { name: 'Copy path' }).click();
        await expect(page.getByRole('status').filter({ hasText: 'Copied' })).toHaveCount(1);
        expect(await page.evaluate(() => (window as unknown as { copied: string }).copied)).toBe(SYNCER);
        await expect(page.getByRole('link', { name: 'Download', exact: true })).toHaveAttribute('href', /download\?/);
      });

      test('an empty repository says how to push', async ({ page }) => {
        await page.addInitScript(() => {
          Object.defineProperty(navigator, 'clipboard', { value: { writeText: async (t: string) => void ((window as unknown as { copied: string }).copied = t) } });
        });
        const state = createState();
        state.empty = true;
        await open(page, REPO, state);
        await expect(page.getByRole('heading', { name: 'This repository is empty.' })).toBeVisible();
        await expect(page.getByText('Push your first commit to start browsing code here.')).toBeVisible();
        await expect(page.locator('void-code')).toContainText(/git clone http.*\/combine\.git/);
        await expect(page.locator('void-code')).toContainText('git push -u origin HEAD:master');
        await page.locator('void-code').getByRole('button', { name: 'Copy code' }).click();
        await expect(page.locator('void-code-copy')).toHaveAttribute('copied');
        const copied = await page.evaluate(() => (window as unknown as { copied: string }).copied);
        expect(copied.trim().split('\n')).toEqual([
          expect.stringMatching(/^git clone http.*\/combine\.git$/),
          'cd combine',
          '# Add your files to this folder',
          'git add .',
          'git commit -m "First commit"',
          'git push -u origin HEAD:master',
        ]);
        await expect(page.getByRole('alert')).toHaveCount(0);
        await expectNoSidewaysScroll(page);
      });

      test('the history of a file, and back to it', async ({ page }) => {
        await open(page, at(SYNCER));
        const asked = page.waitForRequest((r) => /\/commits\?/.test(r.url()) && r.url().includes('limit=30'));
        await page.getByRole('link', { name: 'History', exact: true }).click();
        expect(new URL((await asked).url()).searchParams.get('path')).toBe(SYNCER);
        await expect(page.getByRole('tab', { name: 'Commits' })).toHaveAttribute('aria-selected', 'true');
        await expect(page.getByRole('heading', { name: 'History' })).toBeVisible();
        await expect(page.locator('void-section[aria-label="Commits"] void-row')).toHaveCount(2);
        await page.locator('.cmb-history-head').getByRole('link', { name: 'syncer.go' }).click();
        await expect(file(page, SYNCER)).toBeVisible();
      });

      test('all tabs open, and nothing of the page is lost', async ({ page }) => {
        await open(page);
        await expect(page.getByRole('tab')).toHaveText([/^Code$/, /^Pull requests\s+2$/, /^Issues\s+\d+$/, /^Commits$/, /^Branches and tags\s+\d+$/, /^Container images$/]);
        const has: Record<string, () => Promise<void>> = {
          Code: () => expect(page.locator('.cmb-readme')).toBeVisible(),
          'Pull requests': async () => {
            await expect(page.getByRole('button', { name: 'New pull request' })).toBeVisible();
            await expect(page.getByRole('link', { name: /^#7 / })).toBeVisible();
            await expect(page.getByRole('link', { name: /^#42 / })).toHaveAttribute('href', /upstream\/pulls\/42$/);
          },
          Issues: async () => {
            await expect(page.getByRole('button', { name: 'New issue' })).toBeVisible();
            await expect(page.getByRole('link', { name: /^#14 / })).toHaveAttribute('href', /\/issues\/14$/);
            await expect(page.getByRole('link', { name: /^#61 / })).toHaveAttribute('href', /upstream\/issues\/61$/);
          },
          Commits: () => expect(page.locator('void-section[aria-label="Commits"] void-row')).toHaveCount(2),
          'Branches and tags': async () => {
            await expect(page.getByRole('button', { name: 'Compare', exact: true })).toBeVisible();
            await expect(page.locator('void-row', { hasText: 'feat/combine-ui' })).toBeVisible();
            await expect(page.locator('void-row', { hasText: 'v0.20.0' })).toBeVisible();
          },
          'Container images': () => expect(page.locator('[data-digest]').first()).toBeVisible(),
        };
        for (const tab of TABS) {
          await page.getByRole('tab', { name: tab }).click();
          await has[tab]();
          await expect(page.getByRole('alert')).toHaveCount(0);
          await expectNoSidewaysScroll(page);
        }
        const head = page.locator('void-page-head');
        await expect(head.getByRole('button', { name: 'Sync now' })).toBeVisible();
        const facts = page.locator('.cmb-repo-facts');
        const actions = ['Copy clone address', 'Repository settings', 'Webhooks', 'Delete repository'];
        if (viewport.width > 600) {
          await expect(facts).toHaveText(/^\s*Public\s+· Updated .+ ago\s*Sync ok\s*github\.com\/Work-Fort\/Combine ↗\s*\d+ \w+ ago\s*$/);
          await expect(facts.getByRole('link')).toHaveAttribute('href', 'https://github.com/Work-Fort/Combine');
        }
        await head.getByRole('button', { name: 'More actions' }).click();
        await expect(page.getByRole('menuitem')).toHaveText(viewport.width > 600 ? actions : [/^\s*Updated .+ ago\s*$/, 'Open upstream', ...actions]);
      });

      test('Code opens again at the file that was open', async ({ page }) => {
        await open(page, at(SYNCER, '&line=9'));
        await expect(line(page, 9)).toHaveClass(/selected/);
        await page.getByRole('tab', { name: 'Issues' }).click();
        expect(query(page)).toEqual({ tab: 'issues' });
        await page.getByRole('tab', { name: 'Code' }).click();
        await expect(line(page, 9)).toHaveClass(/selected/);
        expect(query(page)).toEqual({ path: SYNCER, line: '9' });
      });

      test('a folder without the slash at its end opens, and a missing file says so', async ({ page }) => {
        await open(page, at('docs'));
        await expect(file(page, 'docs/README.md')).toBeVisible();
        expect(query(page).path).toBe('docs/');
        await page.goto(at('no/such/file.go'));
        await expect(page.locator('.cmb-code-main').getByRole('alert')).toContainText('Not found');
      });
    });
  }
});

test.describe('TestRepoCloneAddressMFE', () => {
  const FORT = `${REPO}?fort=main`;
  const SSH = 'ssh://git.example.test:23231/combine.git';

  /** Opens the page with these addresses in the answer of the API. */
  async function openWith(page: Page, path: string, addresses: { http_url?: string; ssh_url?: string }, clipboard: 'works' | 'refuses' = 'works') {
    await page.addInitScript((mode) => {
      const writeText = async (text: string) => {
        if (mode === 'refuses') throw new Error('refused');
        (window as unknown as { copied: string }).copied = text;
      };
      Object.defineProperty(navigator, 'clipboard', { value: { writeText } });
    }, clipboard);
    const state = createState();
    state.empty = true;
    Object.assign(state.repos[0], { http_url: undefined, ssh_url: undefined, ...addresses });
    await open(page, path, state);
    await expect(page.getByRole('heading', { name: 'This repository is empty.' })).toBeVisible();
  }
  const commands = (page: Page) => page.locator('.cmb-empty-repo void-code');
  const item = (page: Page) => page.getByRole('menuitem', { name: 'Copy clone address', exact: true });
  const openMenu = (page: Page) => page.locator('void-page-head').getByRole('button', { name: 'More actions' }).click();
  const result = (page: Page) => page.locator('void-page-head').getByRole('status');

  for (const viewport of VIEWPORTS) {
    test.describe(viewport.name, () => {
      test.use({ viewport: { width: viewport.width, height: viewport.height } });

      for (const c of [
        { name: 'in a fort', path: FORT, addresses: { http_url: cloneURL('combine'), ssh_url: SSH }, want: cloneURL('combine') },
        { name: 'in a fort, only SSH', path: FORT, addresses: { http_url: '', ssh_url: SSH }, want: SSH },
        { name: 'standalone', path: REPO, addresses: { http_url: cloneURL('combine') }, want: cloneURL('combine') },
        { name: 'standalone, older server', path: REPO, addresses: {}, want: null },
      ]) {
        test(`${c.name}: the push commands have the clone address, and the menu copies it`, async ({ page }) => {
          await openWith(page, c.path, c.addresses);
          const want = c.want ?? `${new URL(page.url()).origin}/combine.git`;
          await expect(commands(page)).toContainText(`git clone ${want}\n`);
          await expect(commands(page)).not.toContainText('<repository URL>');
          await openMenu(page);
          await item(page).click();
          await expect(result(page)).toHaveText('Copied');
          expect(await page.evaluate(() => (window as unknown as { copied: string }).copied)).toBe(want);
          await expect(result(page)).toHaveText('');
          await expectNoSidewaysScroll(page);
        });
      }

      test('in a fort with an older server: no address to show or copy', async ({ page }) => {
        await openWith(page, FORT, {});
        await expect(commands(page)).toContainText('git clone <repository URL>');
        await openMenu(page);
        await expect(page.getByRole('menuitem', { name: 'Repository settings' })).toBeVisible();
        await expect(item(page)).toHaveCount(0);
      });

      test('says when the browser refuses to copy', async ({ page }) => {
        await openWith(page, FORT, { http_url: cloneURL('combine') }, 'refuses');
        await openMenu(page);
        await item(page).click();
        await expect(result(page)).toHaveText('Copy failed');
      });
    });
  }
});
