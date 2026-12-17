// SPDX-License-Identifier: Apache-2.0
// Screenshots for visual review in both colour schemes (E2E_SHOTS=1).
import { test } from '@playwright/test';
import { installMockAPI } from './mock-api';

declare const process: { env: Record<string, string | undefined> };

const SHOTS: { name: string; path: string; full?: boolean }[] = [
  { name: 'home', path: '/combine', full: true },
  { name: 'repo-overview', path: '/combine/repos/combine', full: true },
  { name: 'pr-overview', path: '/combine/repos/combine/pulls/7' },
  { name: 'pr-files-unified', path: '/combine/repos/combine/pulls/7?tab=files&view=unified&file=internal%2Finfra%2Fhttpapi%2Fhealth.go&side=right&line=13' },
  { name: 'pr-files-split', path: '/combine/repos/combine/pulls/7?tab=files&view=split&file=internal%2Finfra%2Fhttpapi%2Fhealth.go&side=right&line=13' },
  { name: 'pr-checks', path: '/combine/repos/combine/pulls/7?tab=checks' },
  { name: 'compare', path: '/combine/repos/combine/compare?base=master&head=feat%2Fcombine-ui', full: true },
  { name: 'upstream-pr', path: '/combine/repos/combine/upstream/pulls/42?tab=files' },
  { name: 'commit', path: '/combine/repos/combine/commits/a1b2c3d' },
];

test.skip(!process.env.E2E_SHOTS, 'screenshots only with E2E_SHOTS=1');

for (const theme of ['light', 'dark'] as const) {
  for (const s of SHOTS) {
    test(`${s.name} (${theme})`, async ({ page }) => {
      await installMockAPI(page);
      const sep = s.path.includes('?') ? '&' : '?';
      await page.goto(`${s.path}${sep}theme=${theme}`);
      await page.waitForLoadState('networkidle');
      await page.waitForTimeout(400);
      await page.screenshot({ path: `screenshots/${s.name}-${theme}.png`, fullPage: !!s.full });
    });
  }
}
