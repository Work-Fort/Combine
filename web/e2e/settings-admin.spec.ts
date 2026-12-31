// SPDX-License-Identifier: Apache-2.0
// Product rule: setup grants, the policy, and keys can be managed in the web UI as
// with `combine setup-grants`, `combine policy` and `combine keys`.
import { expect, test, type Page } from '@playwright/test';
import { createAdminState, installAdminAPI, OPERATIONS, type AdminState } from './mock-admin';
import { createState, installMockAPI } from './mock-api';

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 390, height: 844 },
];
const SETUP = '/policy/setup-grants';
const NOTICE = 'Copy this token now. It will not be shown again.';
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

/** The open dialog. Its role is on an element in the shadow root, which the form isn't a descendant of. */
const openDialog = (page: Page) => page.locator('void-dialog[open]');
const section = (page: Page, name: string) => page.locator(`void-section[aria-label="${name}"]`);
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });

async function open(page: Page, tab: string, state: AdminState = createAdminState()) {
  const base = createState();
  if (state.admin) base.settings = [];
  await installMockAPI(page, base);
  await installAdminAPI(page, state);
  await page.goto(`/combine/settings${tab ? `?tab=${tab}` : ''}`);
  return state;
}

async function dialog(page: Page, name: string) {
  await expect(page.getByRole('dialog', { name, exact: true })).toBeVisible();
  return openDialog(page);
}

/** Every action bar and row has at most four controls, and nothing widens the page. */
async function expectTidy(page: Page) {
  await expect(page.locator('void-page')).toHaveAttribute('width', 'full');
  const bars = page.locator('void-page-head, void-section-head, void-row, void-actions, void-dialog[open] void-dialog-actions');
  expect(await bars.count()).toBeGreaterThan(0);
  for (const bar of await bars.all()) {
    expect(await bar.locator('void-button:visible, a:visible').count()).toBeLessThanOrEqual(4);
  }
  // The fields of the check form wrap, with at most four controls on a line.
  const tops = await page.locator('.cmb-check-form > *').evaluateAll((els) => els.map((el) => Math.round(el.getBoundingClientRect().bottom)));
  for (const top of tops) expect(tops.filter((t) => t === top).length).toBeLessThanOrEqual(4);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
}

test.describe('TestSettingsAdminMFEParity', () => {
  for (const { name, ...viewport } of VIEWPORTS) {
    test.describe(name, () => {
      test.use({ viewport });

      test('has a tab for each area, with its own address', async ({ page }) => {
        await open(page, '');
        await expect(page.getByRole('tab')).toHaveText(['Server settings', 'Setup grants', 'Policy', 'Keys & tokens']);
        for (const [tab, value] of [['Setup grants', 'setup-grants'], ['Policy', 'policy'], ['Keys & tokens', 'keys']]) {
          await page.getByRole('tab', { name: tab, exact: true }).click();
          await expect(page).toHaveURL(new RegExp(`/combine/settings\\?tab=${value}$`));
          await expect(page.getByRole('heading', { level: 1, name: tab, exact: true })).toBeVisible();
          await expect(page.locator('void-section').first()).toBeVisible();
          await expectTidy(page);
        }
        await page.getByRole('tab', { name: 'Server settings', exact: true }).click();
        await expect(page).toHaveURL(/\/combine\/settings$/);
      });

      test('enables a setup grant rule', async ({ page }) => {
        const state = await open(page, 'setup-grants');
        const rules = section(page, 'Rules');
        await expect(rules.locator('tbody tr')).toHaveCount(1);
        await rules.locator('void-section-head').getByRole('button', { name: 'Enable rule' }).click();
        const form = await dialog(page, 'Enable automatic setup grants');
        await form.getByLabel('Service').fill('flow-service');
        await form.getByRole('checkbox', { name: OPERATIONS[1], exact: true }).click();
        await expectTidy(page);

        // Somebody else was faster: the form stays, and the next attempt is based on their change.
        state.setupRevision = 5;
        await form.getByRole('button', { name: 'Enable rule' }).click();
        await expect(form.getByRole('alert')).toContainText('Somebody changed the setup grants');
        await expect(form.getByLabel('Service')).toHaveValue('flow-service');
        await form.getByRole('button', { name: 'Enable rule' }).click();
        await expect(openDialog(page)).toHaveCount(0);

        await expect(rules.locator('tbody tr')).toHaveCount(2);
        await expect(rules.locator('tr', { hasText: OPERATIONS[1] }).locator('void-state[color="success"]')).toHaveText('Enabled');
        const change = { service_principal: 'flow-service', operations: [OPERATIONS[1]] };
        const key = expect.stringMatching(UUID);
        expect(state.requests).toEqual([
          { method: 'POST', path: `${SETUP}/rules/enable`, body: { ...change, base_revision: '4', idempotency_key: key } },
          { method: 'POST', path: `${SETUP}/rules/enable`, body: { ...change, base_revision: '5', idempotency_key: key } },
        ]);
        const keys = state.requests.map((r) => (r.body as { idempotency_key: string }).idempotency_key);
        expect(keys[0]).not.toBe(keys[1]);
      });

      test('disables a rule and keeps the grants until they are revoked', async ({ page }) => {
        const state = await open(page, 'setup-grants');
        const rule = section(page, 'Rules').locator('tbody tr');
        const grants = section(page, 'Grants').locator('tbody tr');
        await expect(grants).toHaveCount(3);

        await rule.getByRole('button', { name: 'Disable rule' }).click();
        let form = await dialog(page, 'Disable automatic setup grants');
        await expect(form).toContainText('Disabling a rule stops future automatic grants. Existing grants remain active until revoked.');
        await form.getByRole('button', { name: 'Disable rule' }).click();
        await expect(rule.locator('void-state')).toHaveText('Disabled');
        await expect(rule.getByRole('button', { name: 'Enable rule' })).toBeVisible();
        await expect(grants).toHaveCount(3);
        await expect(grants.locator('void-state[color="success"]')).toHaveText(['Active', 'Active', 'Active']);

        await grants.filter({ hasText: 'team_beta' }).getByRole('button', { name: 'Revoke grant' }).click();
        form = await dialog(page, 'Revoke grant');
        await expect(form).toContainText('team_beta');
        await form.getByRole('button', { name: 'Revoke grant' }).click();
        await expect(grants).toHaveCount(2);

        await rule.getByRole('button', { name: 'More actions' }).click();
        await page.getByRole('menuitem', { name: 'Revoke all grants', exact: true }).click();
        form = await dialog(page, 'Revoke all grants');
        await form.getByRole('button', { name: 'Cancel' }).click();
        await expect(grants).toHaveCount(2);
        await rule.getByRole('button', { name: 'More actions' }).click();
        await page.getByRole('menuitem', { name: 'Revoke all grants', exact: true }).click();
        await openDialog(page).getByRole('button', { name: 'Revoke all grants' }).click();
        await expect(page.getByText('No automatic setup grants issued.', { exact: true })).toBeVisible();

        const service_principal = 'flow-service';
        expect(state.requests).toEqual([
          { method: 'POST', path: `${SETUP}/rules/disable`, body: { service_principal, operations: [OPERATIONS[0]], idempotency_key: expect.stringMatching(UUID) } },
          { method: 'POST', path: `${SETUP}/grants/revoke`, body: { service_principal, operation: OPERATIONS[0], team_id: 'team_beta' } },
          { method: 'POST', path: `${SETUP}/grants/bulk-revoke`, body: { service_principal, operations: [OPERATIONS[0]], all_teams: true } },
        ]);
      });

      test('pages through grants and says when there is nothing', async ({ page }) => {
        const state = createAdminState();
        state.grantLimit = 2;
        await open(page, 'setup-grants', state);
        const grants = section(page, 'Grants').locator('tbody tr');
        await expect(grants).toHaveCount(2);
        await button(page, 'Load more').click();
        await expect(grants).toHaveCount(3);
        await expect(button(page, 'Load more')).toHaveCount(0);

        state.rules = [];
        state.grants = [];
        await page.reload();
        await expect(page.getByText('No setup grant rules configured.', { exact: true })).toBeVisible();
        await expect(page.getByText('No automatic setup grants issued.', { exact: true })).toBeVisible();
      });

      test('checks access', async ({ page }) => {
        const state = await open(page, 'policy');
        const check = section(page, 'Check access');
        await check.getByLabel('Principal').fill('ci-agent');
        await check.getByLabel('Repository').fill('combine');
        await check.getByLabel('Action').selectOption('pr:merge');
        await check.getByLabel('Branch').fill('master');
        await check.getByRole('button', { name: 'Check access' }).click();
        await expect(check.locator('void-state[color="error"]')).toHaveText('Denied');
        await expect(check.getByRole('status')).toContainText('the username matches nothing');

        // The answer goes away with the question that it was for.
        await check.getByLabel('Action').selectOption('repo:read');
        await expect(check.locator('void-state')).toHaveCount(0);
        await check.getByLabel('Kind').selectOption('user');
        await check.getByRole('button', { name: 'Check access' }).click();
        await expect(check.locator('void-state[color="success"]')).toHaveText('Allowed');

        const asked = { username: 'ci-agent', repo: 'combine', branch: 'master' };
        expect(state.requests).toEqual([
          { method: 'POST', path: '/policy/check', body: { ...asked, kind: 'agent', capability: 'pr:merge' } },
          { method: 'POST', path: '/policy/check', body: { ...asked, human: true, capability: 'repo:read' } },
        ]);
      });

      test('saves the policy as written, and never over a newer one', async ({ page }) => {
        const state = await open(page, 'policy');
        const editor = section(page, 'Policy').getByRole('textbox', { name: 'Policy' });
        await expect(editor).toHaveValue(/"pr:write"/);
        await expect(button(page, 'Save policy')).toBeDisabled();
        const text = '// Everybody reads.\n{"combine": []}';
        await editor.fill(text);
        await button(page, 'Save policy').click();
        await expect(section(page, 'Policy').getByRole('heading')).toHaveText('Revision 8');
        await expect(editor).toHaveValue('{\n  "combine": []\n}');
        expect(state.requests).toEqual([{ method: 'PUT', path: '/policy?expected_revision=7', body: text }]);

        const mine = '{"combine": [], "mine": true}';
        await editor.fill(mine);
        state.revisions.unshift({ revision: 9, note: 'theirs', policy: { theirs: true } });
        for (let attempt = 0; attempt < 2; attempt++) {
          await button(page, 'Save policy').click();
          await expect(section(page, 'Policy').getByRole('alert')).toContainText('active revision is 9');
          await expect(section(page, 'Policy').getByRole('heading')).toHaveText('Revision 9');
          await expect(editor).toHaveValue(mine);
        }
        expect(state.revisions[0].revision).toBe(9);
        await section(page, 'Policy').getByRole('button', { name: 'Cancel' }).click();
        await expect(editor).toHaveValue(/"theirs"/);
        await expect(section(page, 'Policy').getByRole('alert')).toHaveCount(0);
      });

      test('rolls back to a revision after confirmation', async ({ page }) => {
        const state = await open(page, 'policy');
        const revisions = section(page, 'Revisions').locator('void-row');
        await expect(revisions).toHaveCount(2);
        await expect(revisions.first().locator('void-state')).toHaveText('Active');
        await expect(revisions.first().getByRole('button', { name: 'More actions' })).toHaveCount(0);
        await revisions.nth(1).getByRole('button', { name: 'More actions' }).click();
        await page.getByRole('menuitem', { name: 'Roll back', exact: true }).click();
        const form = await dialog(page, 'Roll back policy');
        await expect(form).toContainText('Revision 6');
        expect(state.requests).toEqual([]);
        await form.getByRole('button', { name: 'Roll back' }).click();
        await expect(revisions).toHaveCount(3);
        await expect(revisions.first()).toContainText('rollback to 6');
        await expect(section(page, 'Policy').getByRole('textbox', { name: 'Policy' })).not.toHaveValue(/pr:write/);
        expect(state.requests).toEqual([{ method: 'POST', path: '/policy/rollback?expected_revision=7', body: { revision: 6 } }]);
      });

      test('creates an API key, shows it once, and revokes it', async ({ page, context }) => {
        await context.grantPermissions(['clipboard-read', 'clipboard-write']);
        const state = await open(page, 'keys');
        const keys = section(page, 'API keys');
        await keys.getByRole('searchbox', { name: 'Principal' }).fill('nobody');
        await keys.getByRole('searchbox', { name: 'Principal' }).press('Enter');
        await expect(keys.getByText('No API keys found.', { exact: true })).toBeVisible();

        await button(page, 'New API key').click();
        const form = await dialog(page, 'Create an API key');
        await form.getByLabel('Name').fill('releases');
        await form.getByLabel('Principal').fill('ci-agent');
        // The API refuses a key without scopes.
        await expect(form.getByRole('button', { name: 'Create API key' })).toBeDisabled();
        await form.getByRole('combobox', { name: 'Scopes' }).click();
        await page.getByRole('option', { name: 'repo:write', exact: true }).click();
        await page.keyboard.press('Escape');
        await form.getByLabel('Expires in days').fill('30');
        await form.getByRole('button', { name: 'Create API key' }).click();

        await expect(openDialog(page)).toContainText(NOTICE);
        await expect(openDialog(page)).toContainText('cbk_new_agent_key');
        // Only its own button closes it.
        await page.keyboard.press('Escape');
        await expect(openDialog(page)).toContainText('cbk_new_agent_key');
        await openDialog(page).getByRole('button', { name: 'Copy token' }).click();
        await expect(openDialog(page).getByRole('status')).toHaveText('Copied');
        expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('cbk_new_agent_key');
        await openDialog(page).getByRole('button', { name: 'Close' }).click();
        await expect(page.getByText('cbk_new_agent_key')).toHaveCount(0);

        await expect(keys.locator('void-row')).toHaveCount(2);
        const [created] = state.requests;
        expect(created).toMatchObject({ method: 'POST', path: '/api-keys', body: { name: 'releases', principal: 'ci-agent', scopes: ['repo:write'] } });
        const days = (Date.parse((created.body as { expires_at: string }).expires_at) - Date.now()) / 86_400_000;
        expect(days).toBeGreaterThan(29.9);
        expect(days).toBeLessThanOrEqual(30);

        await expect(keys.locator('void-row')).toHaveCount(2);
        await keys.locator('void-row', { hasText: 'releases' }).getByRole('button', { name: 'Revoke' }).click();
        await expect(openDialog(page)).toContainText('releases');
        await openDialog(page).getByRole('button', { name: 'Revoke' }).click();
        await expect(keys.locator('void-row', { hasText: 'releases' }).locator('void-state')).toHaveText('Revoked');
        expect(state.requests[1]).toEqual({ method: 'DELETE', path: '/api-keys/41', body: undefined });
      });

      test('adds and deletes an SSH key', async ({ page }) => {
        const state = await open(page, 'keys');
        const keys = section(page, 'SSH keys');
        await expect(keys.locator('void-row')).toHaveCount(1);
        await keys.getByRole('button', { name: 'Add SSH key' }).click();
        const form = await dialog(page, 'Add an SSH key');
        await form.getByLabel('Public key').fill('nonsense');
        await form.getByRole('button', { name: 'Add SSH key' }).click();
        await expect(form.getByRole('alert')).toContainText('invalid SSH public key');
        await form.getByLabel('Public key').fill('ssh-ed25519 BBBB');
        await form.getByRole('button', { name: 'Add SSH key' }).click();
        await expect(keys.locator('void-row')).toHaveCount(2);

        for (const left of [1, 0]) {
          await keys.locator('void-row').first().getByRole('button', { name: 'Delete' }).click();
          await openDialog(page).getByRole('button', { name: 'Delete' }).click();
          await expect(keys.locator('void-row')).toHaveCount(left);
        }
        await expect(page.getByText('No SSH keys added.', { exact: true })).toBeVisible();
        expect(state.requests.slice(-2).map((r) => [r.method, r.path])).toEqual([['DELETE', '/user/keys/11'], ['DELETE', '/user/keys/12']]);
      });

      test('lets a caller without policy:admin manage their own keys only', async ({ page }) => {
        const state = await open(page, 'keys', createAdminState(false));
        const tokens = section(page, 'Personal access tokens');
        await expect(section(page, 'SSH keys').locator('void-row')).toHaveCount(1);
        await expect(tokens.locator('void-state')).toHaveText(['Active', 'Revoked']);
        await expect(section(page, 'API keys').getByRole('alert')).toContainText('Permission denied');
        await expect(button(page, 'New API key')).toHaveCount(0);
        await expect(section(page, 'API keys').getByRole('searchbox')).toHaveCount(0);

        await button(page, 'New token').click();
        const form = await dialog(page, 'Create a personal access token');
        await form.getByLabel('Name').fill('phone');
        await form.getByLabel('Expires in days').fill('0');
        await expect(form.getByRole('button', { name: 'Create token' })).toBeDisabled();
        await form.getByLabel('Expires in days').fill('7');
        await form.getByRole('button', { name: 'Create token' }).click();
        await expect(openDialog(page)).toContainText(NOTICE);
        await expect(openDialog(page)).toContainText('cbk_new_personal_token');
        await openDialog(page).getByRole('button', { name: 'Close' }).click();

        const phone = tokens.locator('void-row', { hasText: 'phone' });
        await phone.getByRole('button', { name: 'Revoke' }).click();
        await openDialog(page).getByRole('button', { name: 'Revoke' }).click();
        await expect(phone.locator('void-state')).toHaveText('Revoked');
        expect(state.requests).toEqual([
          { method: 'POST', path: '/user/tokens', body: { name: 'phone', scopes: [], expires_in_days: 7 } },
          { method: 'DELETE', path: '/user/tokens/31', body: undefined },
        ]);

        state.keys = [];
        await page.reload();
        await expect(page.getByText('No personal access tokens found.', { exact: true })).toBeVisible();

        for (const tab of ['Server settings', 'Setup grants', 'Policy']) {
          await page.getByRole('tab', { name: tab, exact: true }).click();
          await expect(page.getByRole('alert')).toHaveCount(1);
          await expect(page.getByRole('alert')).toContainText("You don't have access to this.");
          await expect(page.locator('void-section')).toHaveCount(0);
        }
      });

      test('a caller without policy:admin gets to their keys from the start page', async ({ page }) => {
        await open(page, '', createAdminState(false));
        await page.goto('/combine');
        // A phone has the links behind the menu button.
        const menu = page.locator('void-sidebar void-hamburger');
        await expect(page.locator('void-page-head h1')).toBeVisible();
        if (await menu.isVisible()) await menu.click();
        await page.getByRole('link', { name: 'Keys & tokens', exact: true }).click();
        await expect(page).toHaveURL(/\/combine\/settings\?tab=keys$/);
        await expect(section(page, 'SSH keys')).toBeVisible();
      });
    });
  }
});
