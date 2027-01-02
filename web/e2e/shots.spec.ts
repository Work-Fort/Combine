// SPDX-License-Identifier: Apache-2.0
// Screenshots for visual review in both colour schemes (E2E_SHOTS=1).
import { test } from '@playwright/test';
import { installMockAPI } from './mock-api';
import { installMockFlow, type MockFlowOptions } from './mock-flow';
import { installPreferences } from './mock-preferences';

declare const process: { env: Record<string, string | undefined> };

const FILES = '/combine/repos/combine/pulls/7?tab=files&view=unified&file=internal%2Finfra%2Fhttpapi%2Fhealth.go';

const SHOTS: { name: string; path: string; full?: boolean; width?: number; compose?: boolean; tree?: number; flow?: MockFlowOptions }[] = [
  { name: 'home', path: '/combine', full: true },
  { name: 'repositories', path: '/combine/repositories', full: true },
  { name: 'repositories-390', path: '/combine/repositories', full: true, width: 390 },
  { name: 'pr-index-1920', path: '/combine', full: true, width: 1920 },
  { name: 'pr-index-800', path: '/combine', full: true, width: 800 },
  { name: 'pr-index-390', path: '/combine', full: true, width: 390 },
  { name: 'pr-index-page-2', path: '/combine?page=2', full: true },
  { name: 'pr-index-filtered', path: '/combine?repo=combine&q=fix', full: true },
  ...[390, 1440].flatMap((width) => [
    { name: `attention-on-${width}`, path: '/combine?fort=main&attention=1', full: width > 390, width, flow: {} },
    { name: `attention-off-${width}`, path: '/combine?fort=main', full: width > 390, width, flow: {} },
    { name: `attention-empty-${width}`, path: '/combine?fort=main&attention=1', full: width > 390, width, flow: { total: 0 } },
    { name: `attention-flow-down-${width}`, path: '/combine?fort=main&attention=1', full: width > 390, width, flow: { status: 502 } },
  ]),
  { name: 'pr-review-bar-1920', path: `${FILES}&side=right&line=13`, width: 1920 },
  { name: 'pr-inline-composer-1920', path: FILES, width: 1920, compose: true },
  ...[390, 900, 1440].flatMap((width) => [
    { name: `repo-code-${width}`, path: '/combine/repos/combine?path=internal%2Fsync%2Fsyncer.go&line=19', width },
    ...['code', 'pulls', 'issues', 'commits', 'refs', 'images'].map((tab) => ({ name: `repo-${tab}-tab-${width}`, path: `/combine/repos/combine?tab=${tab}`, full: true, width })),
  ]),
  { name: 'pr-overview', path: '/combine/repos/combine/pulls/7' },
  { name: 'pr-files-unified', path: '/combine/repos/combine/pulls/7?tab=files&view=unified&file=internal%2Finfra%2Fhttpapi%2Fhealth.go&side=right&line=13' },
  { name: 'pr-files-split', path: '/combine/repos/combine/pulls/7?tab=files&view=split&file=internal%2Finfra%2Fhttpapi%2Fhealth.go&side=right&line=13' },
  { name: 'pr-files-tree-default', path: FILES },
  { name: 'pr-files-tree-restored', path: FILES, tree: 38 },
  { name: 'pr-checks', path: '/combine/repos/combine/pulls/7?tab=checks' },
  { name: 'pr-checks-390', path: '/combine/repos/combine/pulls/7?tab=checks', full: true, width: 390 },
  { name: 'compare', path: '/combine/repos/combine/compare?base=master&head=feat%2Fcombine-ui', full: true },
  { name: 'upstream-pr', path: '/combine/repos/combine/upstream/pulls/42?tab=files' },
  { name: 'upstream-pr-overview', path: '/combine/repos/combine/upstream/pulls/42', full: true },
  ...[390, 1440].flatMap((width) => [
    { name: `issues-${width}`, path: '/combine/repos/combine/issues', full: true, width },
    { name: `webhooks-${width}`, path: '/combine/repos/combine/webhooks', full: true, width },
    { name: `issue-${width}`, path: '/combine/repos/combine/issues/14', full: true, width },
    { name: `upstream-issue-${width}`, path: '/combine/repos/combine/upstream/issues/61', full: true, width },
  ]),
  { name: 'commit', path: '/combine/repos/combine/commits/a1b2c3d' },
];

test.skip(!process.env.E2E_SHOTS, 'screenshots only with E2E_SHOTS=1');

for (const theme of ['light', 'dark'] as const) {
  for (const s of SHOTS) {
    test(`${s.name} (${theme})`, async ({ page }) => {
      if (s.width) await page.setViewportSize({ width: s.width, height: 1080 });
      await installMockAPI(page);
      if (s.tree) await installPreferences(page, { diffTreeSize: s.tree });
      if (s.flow) await installMockFlow(page, s.flow);
      const sep = s.path.includes('?') ? '&' : '?';
      await page.goto(`${s.path}${sep}theme=${theme}`);
      await page.waitForLoadState('networkidle');
      await page.waitForTimeout(400);
      if (s.compose) {
        // Open the inline composer on line 17 and type a draft.
        const diff = page.locator('void-diff[data-path="internal/infra/httpapi/health.go"]');
        await diff.locator('void-diff-line[new="17"]').click({ position: { x: 4, y: 4 } });
        await diff.locator('void-diff-thread[data-line="17"] void-compose-input textarea').fill('Close the const block on its own line.');
        await page.waitForTimeout(200);
      }
      await page.screenshot({ path: `screenshots/${s.name}-${theme}.png`, fullPage: !!s.full });
    });
  }
}
