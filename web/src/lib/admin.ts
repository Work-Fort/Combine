// SPDX-License-Identifier: Apache-2.0
// The answers of the setup grant, policy and key APIs. The setup grant API
// (workfort.common.v1, delegation_opt_in.proto) answers in wire form: 64-bit
// integers are strings and empty fields are left out. The others send plain JSON.
import type { Wire } from './answers';

const int = (v: number | string | undefined): number => Number(v ?? 0);

/** The name of an enum value without its prefix, as the CLI shows it. */
const enumLabel = (v: string | undefined, prefix: string) => (v ?? '').replace(prefix, '').toLowerCase().replaceAll('_', ' ');

export interface SetupGrantRule {
  service_principal: string;
  operation: string;
  /** "enabled", "disabled" or "suspended". */
  state: string;
  suspension_reason: string;
  active_grant_count: number;
}

export interface SetupGrantRules {
  rules: SetupGrantRule[];
  /** The operations that a rule can be enabled for. */
  operations: string[];
  revision: number;
}

export const readSetupGrantRules = (a: Wire<SetupGrantRules>): SetupGrantRules => ({
  rules: (a.rules ?? []).map((r) => ({
    service_principal: r.service_principal ?? '',
    operation: r.operation ?? '',
    state: enumLabel(r.state, 'SETUP_GRANT_RULE_STATE_'),
    suspension_reason: enumLabel(r.suspension_reason, 'SETUP_GRANT_SUSPENSION_REASON_'),
    active_grant_count: int(r.active_grant_count),
  })),
  operations: a.operations ?? [],
  revision: int(a.revision),
});

export interface SetupGrant {
  service_principal: string;
  operation: string;
  team_id: string;
  /** "active" or "revoked". */
  state: string;
  issued_at: string;
}

export interface SetupGrantPage {
  grants: SetupGrant[];
  next_page_token: string;
}

export const readSetupGrants = (a: Wire<SetupGrantPage>): SetupGrantPage => ({
  grants: (a.grants ?? []).map((g) => ({
    service_principal: g.service_principal ?? '',
    operation: g.operation ?? '',
    team_id: g.team_id ?? '',
    state: enumLabel(g.state, 'SETUP_GRANT_STATE_'),
    issued_at: g.issued_at ?? '',
  })),
  next_page_token: a.next_page_token ?? '',
});

export interface Policy {
  /** "database", "file" or "bootstrap". */
  source: string;
  /** 0 unless the source is "database". */
  revision: number;
  policy: unknown;
  warnings?: string[];
}

export interface PolicyRevision {
  revision: number;
  created_by: string;
  note: string;
  created_at: string;
}

export interface PolicyCheck {
  allowed: boolean;
  super_admin: boolean;
  teams: string[];
  note?: string;
}

export interface SSHKey {
  id: number;
  key: string;
  created_at: string;
}

/** An API key of an agent or a personal access token. */
export interface AccessKey {
  /** Text for an API key, a number for a token. */
  id: string | number;
  name: string;
  key_prefix: string;
  /** Empty: no limit. */
  scopes: string[];
  expires_at?: string | null;
  revoked_at?: string | null;
  created_at: string;
}

export function accessKeyState(k: AccessKey, now = Date.now()): 'active' | 'revoked' | 'expired' {
  if (k.revoked_at) return 'revoked';
  return k.expires_at && Date.parse(k.expires_at) <= now ? 'expired' : 'active';
}

/** The keys that work first, each group in the order of the server. */
export const sortAccessKeys = (keys: AccessKey[]): AccessKey[] =>
  [...keys].sort((a, b) => Number(accessKeyState(a) !== 'active') - Number(accessKeyState(b) !== 'active'));

/** A UUID. `crypto.randomUUID` is missing on pages without HTTPS. */
export function newKey(): string {
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = [...b].map((x) => x.toString(16).padStart(2, '0')).join('');
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-');
}

/**
 * Gives the same idempotency key for the same request, so that sending it again
 * after a lost answer is safe, and a new one for any other. `reset` after a success.
 */
export function idempotencyKeys(): { keyFor: (request: unknown) => string; reset: () => void } {
  let last: { request: string; key: string } | undefined;
  return {
    keyFor: (request) => {
      const text = JSON.stringify(request);
      if (last?.request !== text) last = { request: text, key: newKey() };
      return last.key;
    },
    reset: () => {
      last = undefined;
    },
  };
}

/** Combine's capabilities (internal/app/policy/policy.go), which are also the scopes of keys. */
export const CAPABILITIES = [
  'repo:read',
  'repo:write',
  'repo:admin',
  'repo:create',
  'repo:forge_admin',
  'pr:read',
  'pr:write',
  'pr:merge',
  'issue:read',
  'issue:write',
  'webhook:admin',
  'key:manage',
  'agent-key:manage',
  'policy:read',
  'policy:onboard',
  'policy:admin',
  'build_receipt:verify',
  'bundle:upload',
  'bundle:read',
  'bundle:promote',
  'bundle:act-for-user',
  'bundle:upload-for-owner',
  'revision_transfer:offer',
  'revision_transfer:fetch',
  'revision_transfer:import',
  'revision_transfer:promote',
  'delegate:repo-preview',
  'delegate:repo-create',
  'delegate:repo-conditional-delete',
  'delegate:webhook-create',
  'delegate:webhook-conditional-delete',
  'delegate:import-start',
  'delegate:import-status',
  'delegate:import-cancel',
  'delegate:import-resume',
  'delegate:workflow-publish-branch',
  'delegate:workflow-pr-open',
  'delegate:workflow-pr-update',
  'delegate:workflow-merge',
  'delegate:workflow-status',
  'delegate:workflow-revoke-publication',
];
