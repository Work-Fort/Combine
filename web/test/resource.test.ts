// SPDX-License-Identifier: Apache-2.0
import { createRoot, createSignal, flush } from 'solid-js';
import { beforeEach, describe, expect, it } from 'vitest';
import { APIError } from '../src/client';
import { clearResourceCache, createResource, type Resource, type ResourceActions } from '../src/lib/resource';

const settle = async () => {
  await new Promise((r) => setTimeout(r, 0));
  flush();
};

interface Call {
  src: string;
  resolve: (v: unknown) => void;
  reject: (e: unknown) => void;
}

/** A resource with a cache whose requests the test answers by hand. */
function setup(first = 'a') {
  const calls: Call[] = [];
  const [src, setSrc] = createSignal(first);
  let res!: Resource<unknown>;
  let actions!: ResourceActions<unknown>;
  const dispose = createRoot((d) => {
    [res, actions] = createResource(
      src,
      (s: string) => new Promise<unknown>((resolve, reject) => calls.push({ src: s, resolve, reject })),
      (s) => s,
    );
    return d;
  });
  const initial = res();
  flush();
  return { calls, setSrc, res, actions, dispose, initial };
}

describe('createResource', () => {
  beforeEach(clearResourceCache);

  it('starts a view that was open before with its last value and refreshes it', async () => {
    const one = setup();
    expect(one.initial).toBeUndefined();
    one.calls[0].resolve([1]);
    await settle();
    expect(one.res()).toEqual([1]);
    one.dispose();

    const two = setup();
    expect(two.initial).toEqual([1]);
    expect(two.calls).toHaveLength(1);
    two.calls[0].resolve([2]);
    await settle();
    expect(two.res()).toEqual([2]);
    two.dispose();
  });

  it('keeps the old rows for a new source and shows a known one at once', async () => {
    const r = setup();
    r.calls[0].resolve(['a']);
    await settle();
    r.setSrc('b');
    flush();
    expect(r.res()).toEqual(['a']);
    r.calls[1].resolve(['b']);
    await settle();
    expect(r.res()).toEqual(['b']);
    r.setSrc('a');
    flush();
    expect(r.res()).toEqual(['a']);
    expect(r.calls).toHaveLength(3);
    r.dispose();
  });

  it('keeps the same objects when the answer did not change', async () => {
    const r = setup();
    r.calls[0].resolve([{ id: 1 }]);
    await settle();
    const before = r.res();
    void r.actions.refetch();
    r.calls[1].resolve([{ id: 1 }]);
    await settle();
    expect(r.res()).toBe(before);
    r.dispose();
  });

  it('compares answers with bigints, as the timestamps of Flow have', async () => {
    const r = setup();
    r.calls[0].resolve({ seconds: 1n });
    await settle();
    void r.actions.refetch();
    r.calls[1].resolve({ seconds: 2n });
    await settle();
    expect(r.res.error).toBeUndefined();
    expect(r.res()).toEqual({ seconds: 2n });
    r.dispose();
  });

  it('keeps the value when the server fails, and drops it when access is refused', async () => {
    const r = setup();
    r.calls[0].resolve([1]);
    await settle();
    void r.actions.refetch();
    r.calls[1].reject(new APIError(502, 'bad gateway'));
    await settle();
    expect(r.res()).toEqual([1]);
    expect(r.res.error).toBeInstanceOf(APIError);
    void r.actions.refetch();
    r.calls[2].reject(new APIError(403, 'forbidden'));
    await settle();
    expect(r.res()).toBeUndefined();
    r.dispose();
    const again = setup();
    expect(again.initial).toBeUndefined();
    again.dispose();
  });

  it("does not show another source's value next to an error", async () => {
    const r = setup();
    r.calls[0].resolve(['a']);
    await settle();
    r.setSrc('b');
    flush();
    r.calls[1].reject(new APIError(502, 'bad gateway'));
    await settle();
    expect(r.res()).toBeUndefined();
    r.dispose();
  });

  it('a mutation wins over a running request and is remembered', async () => {
    const r = setup();
    r.calls[0].resolve('open');
    await settle();
    void r.actions.refetch();
    r.actions.mutate('merged');
    r.calls[1].resolve('open');
    await settle();
    expect(r.res()).toBe('merged');
    expect(r.res.loading).toBe(false);
    r.dispose();
    const again = setup();
    expect(again.initial).toBe('merged');
    again.dispose();
  });

  it('forgets everything when the session ended', async () => {
    const r = setup();
    r.calls[0].resolve(['a']);
    await settle();
    r.setSrc('b');
    flush();
    r.calls[1].reject(new APIError(401, 'unauthorized'));
    await settle();
    r.dispose();
    const again = setup();
    expect(again.initial).toBeUndefined();
    again.dispose();
  });
});
