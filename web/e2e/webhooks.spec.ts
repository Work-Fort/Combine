// SPDX-License-Identifier: Apache-2.0
// Product rule: the webhooks of a repository can be managed in the web UI, and
// their deliveries sent again as with `combine webhooks redeliver`.
import { expect, test, type Page } from '@playwright/test';
import { createState, installMockAPI } from './mock-api';

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 390, height: 844 },
];
const PATH = '/combine/repos/combine/webhooks';
const API = '/repos/combine/webhooks';
const DEPLOY = 'https://hooks.example.test/deploy';
const CHAT = 'https://chat.example.test/';
const DENIED = 'missing permission webhook:admin';
const DELIVERY = '6f1c2e9a-e04b-11f1-8a53-0242ac120002';

const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });
/** The open dialog. Its role is on an element in the shadow root, which the form isn't a descendant of. */
const openDialog = (page: Page) => page.locator('void-dialog[open]');
const row = (page: Page, url: string) => page.locator('void-row', { hasText: url });

async function choose(page: Page, url: string, item: string) {
  await row(page, url).getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: item, exact: true }).click();
}

async function openFor(page: Page, url: string, item: string) {
  await choose(page, url, item);
  await expect(page.getByRole('dialog', { name: item })).toBeVisible();
  return openDialog(page);
}

/** Every action bar and row has at most four controls, and nothing widens the page. */
async function expectTidy(page: Page) {
  const bars = page.locator('void-page-head, void-row, void-dialog[open] void-dialog-actions');
  expect(await bars.count()).toBeGreaterThan(0);
  for (const bar of await bars.all()) {
    expect(await bar.locator('void-button:visible, a:visible').count()).toBeLessThanOrEqual(4);
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
}

test.describe('TestWebhooksMFEParity', () => {
  for (const { name, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      test('opens from the repository and lists webhooks', async ({ page }) => {
        await installMockAPI(page);
        await page.goto('/combine/repos/combine');
        await page.locator('void-page-head').getByRole('button', { name: 'More actions' }).click();
        await page.getByRole('menuitem', { name: 'Webhooks', exact: true }).click();
        await expect(page).toHaveURL(new RegExp(`${PATH}$`));
        await expect(page.getByRole('heading', { level: 1, name: 'Webhooks', exact: true })).toBeVisible();
        await expect(page.locator('void-page')).toHaveAttribute('width', 'full');

        await expect(page.locator('void-row')).toHaveCount(2);
        await expect(row(page, DEPLOY)).toContainText('standard · push, pull_request_merged');
        await expect(row(page, DEPLOY).locator('void-state[color="success"]')).toHaveText('active');
        await expect(row(page, CHAT).locator('void-state')).toHaveText('inactive');
        await expectTidy(page);

        await row(page, DEPLOY).getByRole('button', { name: 'More actions' }).click();
        await expect(page.getByRole('menuitem')).toHaveText(['Edit webhook', 'Redeliver failed', 'Redeliver', 'Delete webhook']);
      });

      test('says when there are no webhooks', async ({ page }) => {
        const state = createState();
        state.webhooks = [];
        await installMockAPI(page, state);
        await page.goto(PATH);
        await expect(page.getByText('No webhooks configured.', { exact: true })).toBeVisible();
      });

      test('creates a webhook', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PATH);
        await button(page, 'New webhook').click();
        await expect(page.getByRole('dialog', { name: 'Create a webhook' })).toBeVisible();
        const dialog = openDialog(page);
        // The API has no secret, so the form doesn't offer one.
        await expect(dialog.getByLabel('Secret')).toHaveCount(0);
        await expectTidy(page);

        // At least one event is required: nothing is sent without one.
        await dialog.getByLabel('Payload URL').fill('https://new.example.test/hook');
        await dialog.getByRole('button', { name: 'Create webhook' }).click();
        await expect(openDialog(page)).toBeVisible();
        expect(state.webhookRequests).toEqual([]);

        await dialog.getByLabel('Format').selectOption('standard');
        await dialog.getByRole('group', { name: 'Events' }).getByRole('checkbox', { name: 'push', exact: true }).click();
        await dialog.getByRole('checkbox', { name: 'issue_comment', exact: true }).click();
        await dialog.getByRole('switch', { name: 'Active' }).click();
        await dialog.getByRole('button', { name: 'Create webhook' }).click();

        await expect(openDialog(page)).toHaveCount(0);
        await expect(row(page, 'https://new.example.test/hook').locator('void-state')).toHaveText('inactive');
        expect(state.webhookRequests).toEqual([
          { method: 'POST', path: API, body: { url: 'https://new.example.test/hook', format: 'standard', events: ['push', 'issue_comment'], active: false } },
        ]);
      });

      test('edits a webhook and sends only what changed', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PATH);
        let dialog = await openFor(page, DEPLOY, 'Edit webhook');
        await expect(dialog.getByLabel('Payload URL')).toHaveValue(DEPLOY);
        await expect(dialog.getByLabel('Format')).toHaveValue('standard');
        await expect(dialog.getByRole('checkbox', { name: 'pull_request_merged', exact: true })).toBeChecked();
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(openDialog(page)).toHaveCount(0);
        expect(state.webhookRequests).toEqual([]);

        dialog = await openFor(page, DEPLOY, 'Edit webhook');
        await dialog.getByRole('checkbox', { name: 'push', exact: true }).click();
        await dialog.getByRole('switch', { name: 'Active' }).click();
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(row(page, DEPLOY).locator('void-state')).toHaveText('inactive');
        await expect(row(page, DEPLOY)).not.toContainText('push');

        // A form webhook has to become a JSON one for the standard format.
        dialog = await openFor(page, CHAT, 'Edit webhook');
        await dialog.getByLabel('Format').selectOption('standard');
        await dialog.getByRole('button', { name: 'Save changes' }).click();
        await expect(row(page, CHAT)).toContainText('standard');
        expect(state.webhookRequests).toEqual([
          { method: 'PATCH', path: `${API}/3`, body: { events: ['pull_request_merged'], active: false } },
          { method: 'PATCH', path: `${API}/4`, body: { format: 'standard', content_type: 'json' } },
        ]);
      });

      test('redelivers failed deliveries', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PATH);
        await choose(page, DEPLOY, 'Redeliver failed');
        await expect(page.getByRole('status')).toHaveText('Failed deliveries queued for redelivery.');
        const [request] = state.webhookRequests;
        const sent = new URL(request.path, 'http://x.test');
        expect([request.method, sent.pathname]).toEqual(['POST', `${API}/3/deliveries/redeliver`]);
        // The API refuses the call without both.
        expect(Object.fromEntries(sent.searchParams)).toEqual({ failed: 'true', since: '2026-12-01T10:00:00Z' });

        // Deliveries that failed again are not reported as a success.
        state.redeliverAnswer = { sent: 1, failed: 2 };
        await choose(page, DEPLOY, 'Redeliver failed');
        await expect(page.getByRole('status')).toHaveText('Sent 1, failed 2, remaining 0.');
      });

      test('redelivers one delivery', async ({ page }) => {
        const state = await installMockAPI(page);
        state.redeliverAnswer = { response_status: 502 };
        await page.goto(PATH);
        const dialog = await openFor(page, DEPLOY, 'Redeliver');
        await dialog.getByLabel('Delivery ID').fill(DELIVERY);
        await dialog.getByRole('button', { name: 'Redeliver' }).click();
        await expect(dialog.getByRole('alert')).toContainText('The receiver answered 502.');
        await expect(dialog.getByLabel('Delivery ID')).toHaveValue(DELIVERY);

        state.redeliverAnswer = undefined;
        await dialog.getByRole('button', { name: 'Redeliver' }).click();
        await expect(page.getByRole('status')).toHaveText('Delivery queued for redelivery.');
        const request = { method: 'POST', path: `${API}/3/deliveries/${DELIVERY}/redeliver`, body: {} };
        expect(state.webhookRequests).toEqual([request, request]);
      });

      test('deletes a webhook after confirmation', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PATH);
        let dialog = await openFor(page, DEPLOY, 'Delete webhook');
        await expect(dialog).toContainText(DEPLOY);
        await dialog.getByRole('button', { name: 'Cancel' }).click();
        await expect(openDialog(page)).toHaveCount(0);
        expect(state.webhookRequests).toEqual([]);

        dialog = await openFor(page, DEPLOY, 'Delete webhook');
        await dialog.getByRole('button', { name: 'Delete webhook' }).click();
        await expect(row(page, DEPLOY)).toHaveCount(0);
        await expect(page.locator('void-row')).toHaveCount(1);
        expect(state.webhookRequests).toEqual([{ method: 'DELETE', path: `${API}/3`, body: undefined }]);
      });

      test('shows a missing permission and keeps the input', async ({ page }) => {
        const state = await installMockAPI(page);
        await page.goto(PATH);
        await expect(page.locator('void-row')).toHaveCount(2);
        state.refuseWebhooks = { status: 403, error: DENIED };

        const edit = await openFor(page, DEPLOY, 'Edit webhook');
        await edit.getByLabel('Payload URL').fill('https://changed.example.test/');
        await edit.getByRole('button', { name: 'Save changes' }).click();
        await expect(edit.getByRole('alert')).toContainText('Permission denied');
        await expect(edit.getByRole('alert')).toContainText(DENIED);
        await expect(edit.getByLabel('Payload URL')).toHaveValue('https://changed.example.test/');
        await edit.getByRole('button', { name: 'Cancel' }).click();

        await button(page, 'New webhook').click();
        const create = openDialog(page);
        await create.getByLabel('Payload URL').fill('https://new.example.test/');
        await create.getByRole('checkbox', { name: 'push', exact: true }).click();
        await create.getByRole('button', { name: 'Create webhook' }).click();
        await expect(create.getByRole('alert')).toContainText(DENIED);
        await expect(create.getByLabel('Payload URL')).toHaveValue('https://new.example.test/');
        await expect(create.getByRole('checkbox', { name: 'push', exact: true })).toBeChecked();
        await create.getByRole('button', { name: 'Cancel' }).click();

        const remove = await openFor(page, DEPLOY, 'Delete webhook');
        await remove.getByRole('button', { name: 'Delete webhook' }).click();
        await expect(remove.getByRole('alert')).toContainText(DENIED);
        await remove.getByRole('button', { name: 'Cancel' }).click();

        await choose(page, DEPLOY, 'Redeliver failed');
        await expect(page.getByRole('alert')).toContainText(DENIED);

        await page.reload();
        await expect(page.getByRole('alert')).toContainText('Permission denied');
        await expect(page.locator('void-row')).toHaveCount(0);
      });
    });
  }
});
