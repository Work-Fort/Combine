// SPDX-License-Identifier: Apache-2.0
import { expect, test } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const KEY = 'upstream_token_files';

test('an administrator changes the GitHub token files', async ({ page }) => {
  const state = createState();
  state.settings = [
    { key: 'git_maintenance_workers', value: '2', source: 'default', default: '2', description: 'Repositories maintained at once' },
    { key: KEY, value: 'acme=/run/secrets/acme', source: 'database', default: '', description: 'Token files of upstream owners' },
  ];
  await installMockAPI(page, state);
  await page.goto('/combine');
  await page.getByRole('link', { name: 'Server settings' }).click();
  await expect(page).toHaveURL(/\/combine\/settings$/);

  const row = page.locator('tr', { hasText: KEY });
  await expect(row).toContainText('acme=/run/secrets/acme');
  await page.getByRole('button', { name: `Edit ${KEY}` }).click();
  const input = page.getByRole('textbox', { name: KEY });

  // A refused value stays in the form, with the reason.
  await input.fill('acme=relative');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(row.getByRole('alert')).toContainText('must be an absolute path');
  await expect(input).toHaveValue('acme=relative');

  const next = 'acme=/run/secrets/acme,kazw=/run/secrets/kazw';
  await input.fill(next);
  await input.press('Enter');
  await expect(row.locator('code', { hasText: next })).toBeVisible();
  await expect(input).toHaveCount(0);
  expect(state.settings[1].value).toBe(next);
});

test('settings are refused without policy:admin', async ({ page }) => {
  await installMockAPI(page);
  await page.goto('/combine/settings');
  await expect(page.getByText('Permission denied')).toBeVisible();
});
