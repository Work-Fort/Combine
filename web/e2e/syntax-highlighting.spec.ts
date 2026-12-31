// SPDX-License-Identifier: Apache-2.0
// @voidable/highlight colours every <void-diff>, renamed files included.
import { expect, test, type Page } from '@playwright/test';
import type { DiffFile } from '../src/types';
import { HEALTH_GO, installMockAPI, prDiff } from './mock-api';

const HEALTH = 'internal/infra/httpapi/health.go';
const PR = '/combine/repos/combine/pulls/7?tab=files';
const diffFor = (page: Page, path: string) => page.locator(`void-diff[data-path="${path}"]`);

const renamed = (old_path: string, path: string, before: string, after: string): DiffFile => ({
  path,
  old_path,
  status: 'renamed',
  is_binary: false,
  is_truncated: false,
  additions: 1,
  deletions: 1,
  hunks: [
    {
      header: '@@ -1,1 +1,1 @@',
      old_start: 1,
      old_lines: 1,
      new_start: 1,
      new_lines: 1,
      lines: [
        { type: 'del', old_line: 1, content: before },
        { type: 'add', new_line: 1, content: after },
      ],
    },
  ],
});

async function openWith(page: Page, files: DiffFile[]) {
  await installMockAPI(page);
  await page.route(/\/api\/v1\/repos\/combine\/pulls\/7\/diff/, (route) =>
    route.fulfill({ json: { ...prDiff(), truncated: false, total_files: files.length, files } }),
  );
  await page.goto(`${PR}&view=unified`);
}

test('colours unified, split and expanded lines from the page’s own origin', async ({ page }) => {
  const elsewhere: string[] = [];
  await installMockAPI(page);
  await page.goto(`${PR}&view=unified`);
  const origin = new URL(page.url()).origin;
  page.on('request', (r) => {
    if (/^https?:/.test(r.url()) && new URL(r.url()).origin !== origin) elsewhere.push(r.url());
  });

  const health = diffFor(page, HEALTH);
  await expect(health).toHaveJSProperty('language', 'go');
  const keyword = health.locator('void-diff-line .void-tok-keyword', { hasText: 'func' }).first();
  await expect(keyword).toBeVisible();
  // The colour is the theme's.
  const [actual, token] = await keyword.evaluate((el) => {
    const probe = document.createElement('i');
    probe.style.color = 'var(--void-color-syntax-keyword)';
    document.body.append(probe);
    return [getComputedStyle(el).color, getComputedStyle(probe).color];
  });
  expect(actual).toBe(token);
  // Changed words keep their mark, and the text stays as it was.
  await expect(health.locator('void-diff-line[kind="del"][old="11"] del')).toHaveText("Combine's headless");
  await expect(health.locator('void-diff-line[kind="del"][old="11"] del .void-tok-comment')).toHaveText("Combine's headless");
  expect(await health.locator('void-diff-line[new="13"]').textContent()).toBe(HEALTH_GO[12]);

  await health.getByRole('button', { name: 'Show 9 lines above' }).click();
  await expect(health.locator('void-diff-line[new="1"] .void-tok-keyword')).toHaveText('package');

  await page.locator('void-segmented-control-item', { hasText: 'Split' }).click();
  await expect(health.locator('void-diff-cell[side="right"] .void-tok-keyword', { hasText: 'func' }).first()).toBeVisible();
  expect(elsewhere).toEqual([]);
});

test('colours renamed files in the language of their new path', async ({ page }) => {
  await openWith(page, [
    renamed('internal/app/ci.go', 'internal/app/backend/ci.go', 'const attempts = 1', 'const attempts = 2'),
    // The title alone ("tools/serve.js → serve.py") must not decide.
    renamed('tools/serve.js', 'serve.py', 'def serve(): return 1', 'def serve(): return 2'),
    renamed('build/image.yaml', 'Dockerfile', 'FROM alpine:3.20', 'FROM alpine:3.21'),
    renamed('Dockerfile.old', 'NOTES', 'FROM here', 'FROM there'),
  ]);
  for (const [path, language, word] of [
    ['internal/app/backend/ci.go', 'go', 'const'],
    ['serve.py', 'python', 'def'],
    ['Dockerfile', 'dockerfile', 'FROM'],
  ]) {
    const diff = diffFor(page, path);
    await expect(diff).toHaveJSProperty('language', language);
    await expect(diff.locator('void-diff-title')).toContainText(`→ ${path}`);
    for (const kind of ['del', 'add']) {
      await expect(diff.locator(`void-diff-line[kind="${kind}"] [class^="void-tok-"]`, { hasText: word }).first()).toBeVisible();
    }
  }
  const notes = diffFor(page, 'NOTES');
  await expect(notes.locator('void-diff-line[kind="add"]')).toHaveText('FROM there');
  await expect(notes.locator('[class^="void-tok-"]')).toHaveCount(0);
});

test('colours a shell heredoc in the language it contains', async ({ page }) => {
  const content = ["python3 - <<'PY'", 'def serve(): return 1', 'PY', 'echo done'];
  await openWith(page, [
    {
      path: 'scripts/serve.sh',
      status: 'added',
      is_binary: false,
      is_truncated: false,
      additions: content.length,
      deletions: 0,
      hunks: [
        {
          header: `@@ -0,0 +1,${content.length} @@`,
          old_start: 0,
          old_lines: 0,
          new_start: 1,
          new_lines: content.length,
          lines: content.map((text, i) => ({ type: 'add', new_line: i + 1, content: text })),
        },
      ],
    },
  ]);
  const diff = diffFor(page, 'scripts/serve.sh');
  await expect(diff).toHaveJSProperty('language', 'sh');
  await expect(diff.locator('void-diff-line[new="2"] .void-tok-keyword', { hasText: 'def' })).toBeVisible();
  await expect(diff.locator('void-diff-line[new="2"]')).toHaveText(content[1]);
});
