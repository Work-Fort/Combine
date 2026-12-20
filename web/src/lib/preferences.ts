// SPDX-License-Identifier: Apache-2.0
// UI preferences that follow the user across sessions. Scope provides them as
// `window.__WORKFORT_PREFERENCES__` (its docs/frontend/service-contract.md);
// standalone and dev builds have no bridge and use localStorage only.
// Preferences are cosmetic, so a failing bridge or storage is ignored.

export interface PreferencesBridge {
  get(namespace: string): Record<string, unknown>;
  patch(namespace: string, partial: Record<string, unknown>, options?: { immediate?: boolean }): Promise<void>;
  subscribe(namespace: string, cb: (value: Record<string, unknown>) => void): () => void;
}

declare global {
  interface Window {
    __WORKFORT_PREFERENCES__?: PreferencesBridge;
  }
}

const NAMESPACE = 'combine';
const TREE_SIZE_KEY = 'diffTreeSize';
/** localStorage key of the width when there is no bridge. */
export const TREE_SIZE_STORAGE_KEY = 'combine:diff-tree-size';

/** Width of the diff's file tree, in percent of the splitter. */
export const TREE_SIZE = { initial: 24, min: 12, max: 50 } as const;

/** A stored width within the pane's limits; the default unless a finite number. */
export function treeSize(value: unknown): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return TREE_SIZE.initial;
  return Math.min(TREE_SIZE.max, Math.max(TREE_SIZE.min, value));
}

export function loadTreeSize(): number {
  try {
    const bridge = window.__WORKFORT_PREFERENCES__;
    if (bridge) return treeSize(bridge.get(NAMESPACE)?.[TREE_SIZE_KEY]);
    return treeSize(JSON.parse(localStorage.getItem(TREE_SIZE_STORAGE_KEY) ?? 'null'));
  } catch {
    return TREE_SIZE.initial;
  }
}

/** Saves the width; `immediate` skips the bridge's write debounce (drag end). */
export function saveTreeSize(size: number, immediate = false): void {
  const value = treeSize(size);
  try {
    const bridge = window.__WORKFORT_PREFERENCES__;
    if (bridge) {
      bridge.patch(NAMESPACE, { [TREE_SIZE_KEY]: value }, { immediate })?.catch(() => {});
      return;
    }
    localStorage.setItem(TREE_SIZE_STORAGE_KEY, JSON.stringify(value));
  } catch {
    // Ignore.
  }
}

/** Calls `cb` with the width on every change of the preferences. Returns the unsubscribe function. */
export function subscribeTreeSize(cb: (size: number) => void): () => void {
  let off: (() => void) | undefined;
  try {
    off = window.__WORKFORT_PREFERENCES__?.subscribe(NAMESPACE, (value) => cb(treeSize(value?.[TREE_SIZE_KEY])));
  } catch {
    // Ignore.
  }
  return () => {
    try {
      off?.();
    } catch {
      // Ignore.
    }
  };
}
