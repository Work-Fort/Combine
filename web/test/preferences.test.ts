// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loadTreeSize, saveTreeSize, subscribeTreeSize, treeSize, TREE_SIZE_STORAGE_KEY } from '../src/lib/preferences';

function fakeBridge(value: Record<string, unknown> = {}) {
  const bridge = {
    get: vi.fn(() => value),
    patch: vi.fn(() => Promise.resolve()),
    subscribe: vi.fn((_ns: string, _cb: (v: Record<string, unknown>) => void) => vi.fn()),
  };
  window.__WORKFORT_PREFERENCES__ = bridge;
  return bridge;
}

afterEach(() => {
  delete window.__WORKFORT_PREFERENCES__;
  vi.restoreAllMocks();
  localStorage.clear();
});

describe('diff tree width', () => {
  it('clamps to the pane limits and ignores anything but finite numbers', () => {
    expect([12, 30.5, 50].map(treeSize)).toEqual([12, 30.5, 50]);
    expect([-5, 0, 11.9].map(treeSize)).toEqual([12, 12, 12]);
    expect([50.1, 900].map(treeSize)).toEqual([50, 50]);
    for (const v of [undefined, null, '30', NaN, Infinity, -Infinity, {}, [30], true]) expect(treeSize(v)).toBe(24);
  });

  it('uses localStorage without a bridge', () => {
    expect(loadTreeSize()).toBe(24);
    saveTreeSize(33.25);
    expect(loadTreeSize()).toBe(33.25);
    localStorage.setItem(TREE_SIZE_STORAGE_KEY, '80');
    expect(loadTreeSize()).toBe(50);
    for (const bad of ['', 'nope', '"30"', 'null', '{}']) {
      localStorage.setItem(TREE_SIZE_STORAGE_KEY, bad);
      expect(loadTreeSize()).toBe(24);
    }
    expect(() => subscribeTreeSize(() => {})()).not.toThrow();
  });

  it('uses only the bridge when there is one', () => {
    localStorage.setItem(TREE_SIZE_STORAGE_KEY, '40');
    const bridge = fakeBridge({ diffTreeSize: 31 });
    expect(loadTreeSize()).toBe(31);
    expect(bridge.get).toHaveBeenCalledWith('combine');
    saveTreeSize(70, true);
    expect(bridge.patch).toHaveBeenCalledWith('combine', { diffTreeSize: 50 }, { immediate: true });
    expect(localStorage.getItem(TREE_SIZE_STORAGE_KEY)).toBe('40');
    fakeBridge({});
    expect(loadTreeSize()).toBe(24);
  });

  it('passes clamped changes to subscribers and unsubscribes', () => {
    const bridge = fakeBridge();
    const cb = vi.fn();
    const off = subscribeTreeSize(cb);
    const emit = bridge.subscribe.mock.calls[0]![1];
    emit({ diffTreeSize: 28 });
    emit({ diffTreeSize: 99 });
    emit({});
    expect(cb.mock.calls).toEqual([[28], [50], [24]]);
    off();
    expect(bridge.subscribe.mock.results[0]!.value).toHaveBeenCalledOnce();
  });

  it('survives a failing localStorage', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota');
    });
    expect(loadTreeSize()).toBe(24);
    expect(() => saveTreeSize(30)).not.toThrow();
  });

  it('survives a failing bridge', async () => {
    const bridge = fakeBridge();
    const fail = () => {
      throw new Error('broken');
    };
    bridge.patch.mockImplementation(() => Promise.reject(new RangeError('too large')));
    saveTreeSize(30);
    await new Promise((r) => setTimeout(r)); // An unhandled rejection would fail the run.
    bridge.get.mockImplementation(fail);
    bridge.patch.mockImplementation(fail);
    bridge.subscribe.mockImplementation(fail);
    expect(loadTreeSize()).toBe(24);
    expect(() => saveTreeSize(30)).not.toThrow();
    expect(() => subscribeTreeSize(() => {})()).not.toThrow();
  });
});
