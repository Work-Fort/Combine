// SPDX-License-Identifier: Apache-2.0
// Copy path in the diff view says whether the browser took the text.
import { expect, test, type Page } from '@playwright/test';
import { installMockAPI } from './mock-api';

const PATH = 'internal/infra/httpapi/health.go';

type Clipboard = 'works' | 'refuses' | 'missing';

async function openFiles(page: Page, clipboard: Clipboard) {
  await page.addInitScript((mode) => {
    const w = window as unknown as { __copied: string[]; __active: (boolean | undefined)[] };
    w.__copied = [];
    w.__active = [];
    const value =
      mode === 'missing'
        ? undefined
        : {
            writeText: (text: string) => {
              // An event is only current while its handler runs synchronously.
              w.__active.push(window.event?.type === 'click');
              if (mode === 'refuses') return Promise.reject(new DOMException('Denied', 'NotAllowedError'));
              w.__copied.push(text);
              return Promise.resolve();
            },
          };
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value });
  }, clipboard);
  await installMockAPI(page);
  await page.goto('/combine/repos/combine/pulls/7?tab=files');
  const diff = page.locator(`void-diff[data-path="${PATH}"]`);
  const button = diff.getByRole('button', { name: 'Copy path', exact: true });
  // Only an icon: the name is for screen readers and the tooltip.
  await expect(button).toHaveText('');
  await expect(button).toHaveAttribute('title', 'Copy path');
  return { diff, button, status: diff.locator('void-diff-actions').getByRole('status') };
}

for (const [clipboard, result] of [
  ['works', 'Copied'],
  ['refuses', 'Copy failed'],
  ['missing', 'Copy failed'],
] as const) {
  test(`copy path, clipboard ${clipboard}: ${result}`, async ({ page }) => {
    const { button, status } = await openFiles(page, clipboard);
    await expect(status).toHaveText('');
    await button.click();
    await expect(button).toHaveAttribute('title', result);
    await expect(status).toHaveText(result);
    const calls = await page.evaluate(() => {
      const w = window as unknown as { __copied: string[]; __active: boolean[] };
      return { copied: w.__copied, active: w.__active };
    });
    expect(calls.copied).toEqual(clipboard === 'works' ? [PATH] : []);
    expect(calls.active).toEqual(clipboard === 'missing' ? [] : [true]);
    await expect(button).toHaveAttribute('title', 'Copy path');
    await expect(status).toHaveText('');
  });
}

test('the path can be selected as text without closing the file', async ({ page }) => {
  const { diff } = await openFiles(page, 'refuses');
  const path = diff.locator('.cmb-diff-path');
  await diff.evaluate((el) => el.scrollIntoView({ block: 'start' }));
  const box = (await path.boundingBox())!;
  const y = box.y + box.height / 2;
  // Up to the last letter, and past it into the rest of the title.
  for (const end of [box.width - 1, box.width + 20]) {
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await page.mouse.move(box.x + 1, y);
    await page.mouse.down();
    await page.mouse.move(box.x + end, y, { steps: 5 });
    await page.mouse.up();
    expect(await page.evaluate(() => getSelection()!.toString())).toBe(PATH);
    await expect(diff).toHaveAttribute('open', '');
  }

  // A plain click on the path still toggles the file.
  await path.click();
  await expect(diff).not.toHaveAttribute('open', '');
});
