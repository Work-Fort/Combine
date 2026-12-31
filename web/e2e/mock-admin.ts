// SPDX-License-Identifier: Apache-2.0
// The setup grant, policy and key APIs, in the forms that the server answers in
// (api_setup_grants.go, api_policy.go, api_admin_keys.go, api_keys.go, api_tokens.go).
import type { Page, Route } from '@playwright/test';

const SERVICE = 'flow-service';
export const OPERATIONS = ['combine:delegate:repo-preview', 'combine:delegate:repo-create', 'combine:delegate:webhook-create'];
const AT = '2026-12-01T10:00:00Z';

interface Rule {
  operation: string;
  state: string;
}
interface Grant {
  operation: string;
  team_id: string;
}
interface Key {
  id: number;
  name: string;
  principal: string;
  scopes: string[];
  revoked: boolean;
}

export function createAdminState(admin = true) {
  return {
    /** The caller holds policy:admin. Without it they only reach their own keys. */
    admin,
    setupRevision: 4,
    rules: [{ operation: OPERATIONS[0], state: 'ENABLED' }] as Rule[],
    grants: [
      { operation: OPERATIONS[0], team_id: 'team_alpha' },
      { operation: OPERATIONS[0], team_id: 'team_beta' },
      { operation: OPERATIONS[0], team_id: 'team_gamma' },
    ] as Grant[],
    /** Grants on a page. */
    grantLimit: 100,
    revisions: [
      { revision: 7, note: 'allow reviews', policy: { combine: [{ principals: ['*'], repo: '*', capabilities: ['repo:read', 'pr:write'] }] } as unknown },
      { revision: 6, note: '', policy: { combine: [{ principals: ['*'], repo: '*', capabilities: ['repo:read'] }] } as unknown },
    ],
    sshKeys: [{ id: 11, key: `ssh-ed25519 ${'A'.repeat(68)}` }],
    keys: [
      { id: 21, name: 'laptop', principal: 'combine-dev', scopes: [], revoked: false },
      { id: 22, name: 'old laptop', principal: 'combine-dev', scopes: ['repo:read'], revoked: true },
      { id: 23, name: 'deploys', principal: 'ci-agent', scopes: ['repo:read'], revoked: false },
    ] as Key[],
    /** Every request that changes or checks something. */
    requests: [] as { method: string; path: string; body?: unknown }[],
  };
}

export type AdminState = ReturnType<typeof createAdminState>;

/** Install it after installMockAPI, whose routes it leaves alone. */
export async function installAdminAPI(page: Page, state: AdminState = createAdminState()): Promise<AdminState> {
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  const gone = (route: Route) => route.fulfill({ status: 204 });
  const rule = (r: Rule) => {
    const active = state.grants.filter((g) => g.operation === r.operation).length;
    // Wire form: no zeros, 64-bit integers as strings.
    return { service_principal: SERVICE, operation: r.operation, state: `SETUP_GRANT_RULE_STATE_${r.state}`, revision: '4', ...(active && { active_grant_count: active }) };
  };
  const key = (k: Key) => ({
    name: k.name,
    key_prefix: `cbk_${k.id}`,
    scopes: k.scopes,
    created_at: AT,
    ...(k.revoked && { revoked_at: AT }),
  });
  const apiKey = (k: Key) => ({ ...key(k), id: String(k.id), principal: k.principal, expires_at: null });
  const token = (k: Key) => ({ ...key(k), id: k.id });

  await page.route('**/api/v1/{user,user/**,api-keys,api-keys/**,api-keys?**,policy,policy?**,policy/**}', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace(/^.*\/api\/v1/, '');
    const method = req.method();
    const text = req.postData() ?? '';
    const read = <T = object>() => JSON.parse(text) as T;
    if (method !== 'GET') state.requests.push({ method, path: p + url.search, body: p === '/policy' ? text : text ? read() : undefined });

    if (p === '/user') return json(route, { username: 'combine-dev', policy_admin: state.admin });
    if (p === '/user/keys') {
      if (method === 'GET') return json(route, state.sshKeys.map((k) => ({ ...k, created_at: AT })));
      const { key: added } = read<{ key: string }>();
      if (!added.startsWith('ssh-')) return json(route, { error: 'invalid SSH public key' }, 400);
      state.sshKeys.push({ id: 12, key: added });
      return json(route, { id: 12, key: added, created_at: AT }, 201);
    }
    if (p.startsWith('/user/keys/')) {
      state.sshKeys = state.sshKeys.filter((k) => `/user/keys/${k.id}` !== p);
      return gone(route);
    }
    if (p === '/user/tokens') {
      if (method === 'GET') return json(route, state.keys.filter((k) => k.principal === 'combine-dev').map(token));
      const created = { id: 31, principal: 'combine-dev', revoked: false, ...read<object>() } as unknown as Key;
      state.keys.push(created);
      return json(route, { ...token(created), token: 'cbk_new_personal_token' }, 201);
    }
    if (p.startsWith('/user/tokens/')) {
      state.keys.find((k) => `/user/tokens/${k.id}` === p)!.revoked = true;
      return gone(route);
    }

    if (!state.admin) return json(route, { error: 'forbidden' }, 403);

    if (p === '/api-keys') {
      if (method === 'GET') {
        const who = url.searchParams.get('principal');
        return who ? json(route, state.keys.filter((k) => k.principal === who).map(apiKey)) : json(route, { error: 'principal is required' }, 400);
      }
      const created = { id: 41, revoked: false, ...read<object>() } as unknown as Key;
      state.keys.push(created);
      return json(route, { ...apiKey(created), key: 'cbk_new_agent_key' }, 201);
    }
    if (p.startsWith('/api-keys/')) {
      state.keys.find((k) => `/api-keys/${k.id}` === p)!.revoked = true;
      return gone(route);
    }

    const current = state.revisions[0];
    const plain = (r: (typeof state.revisions)[number]) => ({ revision: r.revision, sha256: 'ab', created_by: 'kazw', note: r.note, created_at: AT });
    const change = (note: string, policy: unknown) => {
      const base = url.searchParams.get('expected_revision');
      if (base !== null && Number(base) !== current.revision) return json(route, { error: `policy changed: active revision is ${current.revision}` }, 409);
      const next = { revision: current.revision + 1, note, policy };
      state.revisions.unshift(next);
      return json(route, { ...plain(next), policy });
    };
    if (p === '/policy' && method === 'GET') return json(route, { source: 'database', revision: current.revision, policy: current.policy });
    if (p === '/policy') {
      try {
        // Comments are allowed.
        return change('', JSON.parse(text.replace(/^\s*\/\/.*$/gm, '')));
      } catch {
        return json(route, { error: 'invalid policy' }, 400);
      }
    }
    if (p === '/policy/revisions') return json(route, state.revisions.map(plain));
    if (p === '/policy/rollback') {
      const { revision } = read<{ revision: number }>();
      return change(`rollback to ${revision}`, state.revisions.find((r) => r.revision === revision)!.policy);
    }
    if (p === '/policy/check') {
      const q = read<{ username: string; capability: string }>();
      const allowed = q.capability === 'repo:read';
      return json(route, { allowed, super_admin: false, teams: ['platform'], subject: q.username, username: q.username, source: 'database', revision: current.revision, ...(!allowed && { note: 'the username matches nothing' }) });
    }

    const refused = { code: 'PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE', message: 'Somebody changed the setup grants in the meantime. Load them again.' };
    if (p === '/policy/setup-grants/rules') return json(route, { rules: state.rules.map(rule), operations: OPERATIONS, revision: String(state.setupRevision) });
    if (p === '/policy/setup-grants/grants') {
      const from = Number(url.searchParams.get('page_token') ?? 0);
      const to = from + state.grantLimit;
      return json(route, {
        grants: state.grants.slice(from, to).map((g) => ({ ...g, service_principal: SERVICE, state: 'SETUP_GRANT_STATE_ACTIVE', rule_revision: '4', issued_at: AT })),
        ...(to < state.grants.length && { next_page_token: String(to) }),
      });
    }
    const body = read<{ operations: string[]; operation: string; team_id: string; base_revision: string }>();
    switch (p.replace('/policy/setup-grants', '')) {
      case '/rules/enable':
        if (Number(body.base_revision) !== state.setupRevision) return json(route, refused, 409);
        state.rules = [...state.rules.filter((r) => !body.operations.includes(r.operation)), ...body.operations.map((operation) => ({ operation, state: 'ENABLED' }))];
        break;
      case '/rules/disable':
        state.rules = state.rules.map((r) => (body.operations.includes(r.operation) ? { ...r, state: 'DISABLED' } : r));
        break;
      case '/grants/revoke':
        state.grants = state.grants.filter((g) => g.operation !== body.operation || g.team_id !== body.team_id);
        return json(route, {});
      case '/grants/bulk-revoke':
        state.grants = state.grants.filter((g) => !body.operations.includes(g.operation));
        return json(route, {});
      default:
        return json(route, { error: 'not found' }, 404);
    }
    state.setupRevision++;
    return json(route, { rules: state.rules.map(rule), revision: String(state.setupRevision) });
  });
  return state;
}
