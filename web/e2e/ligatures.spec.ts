// SPDX-License-Identifier: Apache-2.0
// Code and diffs follow the page's ligature setting: off, unless Scope sets
// data-void-ligatures="on" on <html>.
import { expect, test, type Page } from '@playwright/test';
import { installMockAPI } from './mock-api';

const PLACES = [
  { name: 'code browser', path: '/combine/repos/combine?path=internal%2Fsync%2Fsyncer.go', text: '.cmb-code .cmb-line' },
  { name: 'diff', path: '/combine/repos/combine/pulls/7?tab=files&view=unified', text: '.cmb-files-pane void-diff-line' },
];

const setLigatures = (page: Page) => page.evaluate(() => document.documentElement.setAttribute('data-void-ligatures', 'on'));

for (const place of PLACES) {
  test(`ligatures in the ${place.name} are off, and follow the page's setting`, async ({ page }) => {
    await installMockAPI(page);
    await page.goto(place.path);
    const line = page.locator(place.text).first();
    await expect(line).toHaveCSS('font-variant-ligatures', 'none');
    await setLigatures(page);
    await expect(line).toHaveCSS('font-variant-ligatures', 'normal');
  });
}
