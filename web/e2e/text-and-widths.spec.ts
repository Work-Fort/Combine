// SPDX-License-Identifier: Apache-2.0
// Code font, review states and the comment box next to Voidable's defaults.
import { expect, test, type Locator } from '@playwright/test';
import { installMockAPI } from './mock-api';

const box = async (l: Locator) => (await l.boundingBox())!;

test.beforeEach(async ({ page }) => {
  await installMockAPI(page);
});

for (const path of ['/combine', '/combine/repos/combine/pulls/7', '/combine/repos/combine?tab=refs']) {
  test(`branch names have Voidable's code font on ${path}`, async ({ page }) => {
    await page.goto(path);
    await expect(page.locator('code:not(.cmb-sha)').first()).toHaveCSS('font-family', /^"JetBrains Mono"/);
  });
}

test('a review state takes one line in the pull request list', async ({ page }) => {
  await page.goto('/combine');
  const state = (text: string) => page.locator('td void-state', { hasText: text }).first();
  await expect(state('Changes requested')).toBeVisible();
  expect((await box(state('Changes requested'))).height).toBe((await box(state('Approved'))).height);
});

for (const width of [1440, 390]) {
  test(`the comment box of an issue is as wide as the comments at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto('/combine/repos/combine/issues/14');
    const comment = await box(page.locator('.cmb-timeline void-panel').first());
    const input = await box(page.locator('void-compose-input'));
    expect(input.x).toBeCloseTo(comment.x, 0);
    expect(input.width).toBeCloseTo(comment.width, 0);
  });
}
