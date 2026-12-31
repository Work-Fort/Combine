// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { accessKeyState, idempotencyKeys, readSetupGrantRules, readSetupGrants, sortAccessKeys, type AccessKey } from '../src/lib/admin';

describe('setup grant answers', () => {
  it('reads the wire form, which leaves out empty fields', () => {
    expect(readSetupGrantRules({})).toEqual({ rules: [], operations: [], revision: 0 });
    expect(
      readSetupGrantRules({
        rules: [{ service_principal: 'flow', operation: 'op', state: 'SETUP_GRANT_RULE_STATE_SUSPENDED', suspension_reason: 'SETUP_GRANT_SUSPENSION_REASON_EPOCH_CHANGED' }],
        revision: '12',
      }),
    ).toEqual({
      rules: [{ service_principal: 'flow', operation: 'op', state: 'suspended', suspension_reason: 'epoch changed', active_grant_count: 0 }],
      operations: [],
      revision: 12,
    });
    expect(readSetupGrants({})).toEqual({ grants: [], next_page_token: '' });
  });
});

describe('idempotency keys', () => {
  it('are the same only for the same request, until it succeeds', () => {
    const keys = idempotencyKeys();
    const first = keys.keyFor({ a: 1 });
    expect(keys.keyFor({ a: 1 })).toBe(first);
    const second = keys.keyFor({ a: 2 });
    expect(second).not.toBe(first);
    keys.reset();
    expect(keys.keyFor({ a: 2 })).not.toBe(second);
  });
});

describe('access keys', () => {
  const key = (id: number, k: Partial<AccessKey> = {}): AccessKey => ({ id, name: '', key_prefix: '', scopes: [], created_at: '', ...k });
  const past = '2020-01-01T00:00:00Z';

  it('are active, expired or revoked', () => {
    expect(accessKeyState(key(1))).toBe('active');
    expect(accessKeyState(key(1, { expires_at: null }))).toBe('active');
    expect(accessKeyState(key(1, { expires_at: past }))).toBe('expired');
    expect(accessKeyState(key(1, { expires_at: past, revoked_at: past }))).toBe('revoked');
  });

  it('are listed with those that work first', () => {
    expect(sortAccessKeys([key(1, { revoked_at: past }), key(2), key(3, { expires_at: past }), key(4)]).map((k) => k.id)).toEqual([2, 4, 1, 3]);
  });
});
