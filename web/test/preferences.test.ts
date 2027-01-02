// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearLocalPreferences, loadLayout, loadTreeSize, saveLayout, saveTreeSize, subscribeLayout, subscribeTreeSize, treeSize } from '../src/lib/preferences';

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
  clearLocalPreferences();
});

describe('diff tree width', () => {
  it('clamps to the pane limits and ignores anything but finite numbers', () => {
    expect([12, 30.5, 50].map(treeSize)).toEqual([12, 30.5, 50]);
    expect([-5, 0, 11.9].map(treeSize)).toEqual([12, 12, 12]);
    expect([50.1, 900].map(treeSize)).toEqual([50, 50]);
    for (const v of [undefined, null, '30', NaN, Infinity, -Infinity, {}, [30], true]) expect(treeSize(v)).toBe(24);
  });

  it('keeps the width in memory without a bridge', () => {
    expect(loadTreeSize()).toBe(24);
    saveTreeSize(33.25);
    expect(loadTreeSize()).toBe(33.25);
    saveTreeSize(80);
    expect(loadTreeSize()).toBe(50);
    expect(() => subscribeTreeSize(() => {})()).not.toThrow();
  });

  it('uses only the bridge when there is one', () => {
    saveTreeSize(40);
    const bridge = fakeBridge({ diffTreeSize: 31 });
    expect(loadTreeSize()).toBe(31);
    expect(bridge.get).toHaveBeenCalledWith('combine');
    saveTreeSize(70, true);
    expect(bridge.patch).toHaveBeenCalledWith('combine', { diffTreeSize: 50 }, { immediate: true });
    fakeBridge({});
    expect(loadTreeSize()).toBe(24);
    delete window.__WORKFORT_PREFERENCES__;
    expect(loadTreeSize()).toBe(40);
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

describe('diff layout', () => {
  it('keeps a layout for each width in memory without a bridge', () => {
    expect([loadLayout('wide'), loadLayout('narrow')]).toEqual(['split', 'unified']);
    saveLayout('narrow', 'split');
    saveTreeSize(30);
    saveLayout('wide', 'unified');
    expect([loadLayout('wide'), loadLayout('narrow'), loadTreeSize()]).toEqual(['unified', 'split', 30]);
  });

  it('uses only the bridge when there is one', () => {
    const bridge = fakeBridge({ diffLayoutWide: 'unified', diffLayoutNarrow: 'sideways' });
    expect([loadLayout('wide'), loadLayout('narrow')]).toEqual(['unified', 'unified']);
    saveLayout('narrow', 'split');
    expect(bridge.patch).toHaveBeenCalledWith('combine', { diffLayoutNarrow: 'split' }, { immediate: true });
    saveLayout('wide', 'split');
    expect(bridge.patch).toHaveBeenCalledWith('combine', { diffLayoutWide: 'split' }, { immediate: true });
  });

  it('passes changes to subscribers and unsubscribes', () => {
    const bridge = fakeBridge();
    const cb = vi.fn();
    const off = subscribeLayout(cb);
    const emit = bridge.subscribe.mock.calls[0]![1];
    emit({ diffLayoutNarrow: 'split' });
    emit({ diffLayoutWide: 'unified', diffLayoutNarrow: 7 });
    expect(cb.mock.calls).toEqual([[{ wide: 'split', narrow: 'split' }], [{ wide: 'unified', narrow: 'unified' }]]);
    off();
    expect(bridge.subscribe.mock.results[0]!.value).toHaveBeenCalledOnce();
  });

  it('survives a failing bridge', () => {
    const fail = () => {
      throw new Error('broken');
    };
    window.__WORKFORT_PREFERENCES__ = { get: fail, patch: fail, subscribe: fail };
    expect(loadLayout('wide')).toBe('split');
    expect(() => saveLayout('wide', 'unified')).not.toThrow();
    expect(() => subscribeLayout(() => {})()).not.toThrow();
  });
});
