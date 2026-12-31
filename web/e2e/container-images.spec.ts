// SPDX-License-Identifier: Apache-2.0
import { expect, test } from '@playwright/test';
import { BUILT_DIGEST, installMockAPI, PUSHED_DIGEST } from './mock-api';

for (const width of [1280, 390]) {
  test(`container images at ${width}px`, async ({ page }, info) => {
    await page.setViewportSize({ width, height: 900 });
    await installMockAPI(page);
    await page.goto('/combine/repos/combine?tab=images');
    const section = page.getByRole('region', { name: 'Container images' }).or(page.locator('void-section[aria-label="Container images"]')).first();
    const built = section.locator(`[data-digest="${BUILT_DIGEST}"]`);
    await expect(built.getByText('verified build')).toBeVisible();
    await expect(built.getByText('protected')).toHaveCount(1);
    await expect(built.getByText('linux/arm64/v8')).toBeVisible();

    const pushed = section.locator(`[data-digest="${PUSHED_DIGEST}"]`);
    await expect(pushed.getByText('No verified build')).toBeVisible();
    await expect(pushed.getByText('org.opencontainers.image.revision')).toBeHidden();
    await pushed.getByRole('button', { name: 'Unverified details from the uploader' }).click();
    await expect(pushed.getByText('org.opencontainers.image.revision')).toBeVisible();

    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    await section.screenshot({ path: info.outputPath(`images-${width}.png`) });
  });
}
