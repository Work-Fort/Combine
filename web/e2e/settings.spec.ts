// SPDX-License-Identifier: Apache-2.0
import { expect, test } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const KEY = 'upstream_token_files';

test('an administrator changes the GitHub token files', async ({ page }) => {
  const state = createState();
  state.settings = [
    { key: 'git_maintenance_workers', value: '2', source: 'default', default: '2', description: 'Repositories maintained at once', value_type: 'SETTING_VALUE_TYPE_INTEGER' },
    { key: KEY, value: 'acme=/run/secrets/acme', source: 'database', default: '', description: 'Token files of upstream owners', value_type: 'SETTING_VALUE_TYPE_TEXT' },
  ];
  await installMockAPI(page, state);
  await page.goto('/combine');
  await page.getByRole('link', { name: 'Server settings' }).click();
  await expect(page).toHaveURL(/\/combine\/settings$/);

  const row = page.locator('tr', { hasText: KEY });
  await expect(row).toContainText('acme=/run/secrets/acme');
  await page.getByRole('button', { name: `Edit ${KEY}` }).click();
  const file = (n: number) => row.getByRole('textbox', { name: `Token file ${n}` });
  await expect(row.getByRole('textbox', { name: 'Owner 1' })).toHaveValue('acme');

  // A refused value stays in the form, with the reason.
  await file(1).fill('relative');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(row.getByRole('alert')).toContainText('must be an absolute path');
  await expect(file(1)).toHaveValue('relative');

  const next = 'acme=/run/secrets/acme,kazw=/run/secrets/kazw';
  await file(1).fill('/run/secrets/acme');
  await row.getByRole('button', { name: 'Add row' }).click();
  await row.getByRole('textbox', { name: 'Owner 2' }).fill('kazw');
  await file(2).fill('/run/secrets/kazw');
  await file(2).press('Enter');
  await expect(row.locator('code', { hasText: next })).toBeVisible();
  await expect(file(1)).toHaveCount(0);
  expect(state.settings[1].value).toBe(next);
});

test('settings are refused without policy:admin', async ({ page }) => {
  await installMockAPI(page);
  await page.goto('/combine');
  await expect(page.getByRole('heading', { level: 1, name: 'Pull requests' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Server settings' })).toHaveCount(0);
  await page.goto('/combine/settings');
  await expect(page.getByText('Permission denied')).toBeVisible();
});
