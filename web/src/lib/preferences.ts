// SPDX-License-Identifier: Apache-2.0
// UI preferences that follow the user across sessions. Scope provides them as
// `window.__WORKFORT_PREFERENCES__` (its docs/frontend/service-contract.md);
// standalone and dev builds have no bridge and keep them until the page is
// loaded again. Preferences are cosmetic, so a failing bridge is ignored.
import type { DiffLayout, DiffWidth } from './diff';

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
const LAYOUT_KEYS: Record<DiffWidth, string> = { wide: 'diffLayoutWide', narrow: 'diffLayoutNarrow' };

/** The values when there is no bridge. */
let memory: Record<string, unknown> = {};

/** Forgets the values that are kept without a bridge. */
export function clearLocalPreferences(): void {
  memory = {};
}

function load(): Record<string, unknown> {
  try {
    const bridge = window.__WORKFORT_PREFERENCES__;
    return (bridge ? bridge.get(NAMESPACE) : memory) ?? {};
  } catch {
    return {};
  }
}

function save(partial: Record<string, unknown>, immediate: boolean): void {
  try {
    const bridge = window.__WORKFORT_PREFERENCES__;
    if (bridge) bridge.patch(NAMESPACE, partial, { immediate })?.catch(() => {});
    else memory = { ...memory, ...partial };
  } catch {
    // Ignore.
  }
}

/** Calls `cb` on every change of the preferences. Returns the unsubscribe function. */
function subscribe(cb: (value: Record<string, unknown>) => void): () => void {
  let off: (() => void) | undefined;
  try {
    off = window.__WORKFORT_PREFERENCES__?.subscribe(NAMESPACE, (value) => cb(value ?? {}));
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

/** Width of the diff's file tree, in percent of the splitter. */
export const TREE_SIZE = { initial: 24, min: 12, max: 50 } as const;

/** A stored width within the pane's limits; the default unless a finite number. */
export function treeSize(value: unknown): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return TREE_SIZE.initial;
  return Math.min(TREE_SIZE.max, Math.max(TREE_SIZE.min, value));
}

export const loadTreeSize = (): number => treeSize(load()[TREE_SIZE_KEY]);

/** Saves the width; `immediate` skips the bridge's write debounce (drag end). */
export function saveTreeSize(size: number, immediate = false): void {
  save({ [TREE_SIZE_KEY]: treeSize(size) }, immediate);
}

/** Calls `cb` with the width on every change of the preferences. Returns the unsubscribe function. */
export const subscribeTreeSize = (cb: (size: number) => void): (() => void) => subscribe((value) => cb(treeSize(value[TREE_SIZE_KEY])));

const DEFAULT_LAYOUT: Record<DiffWidth, DiffLayout> = { wide: 'split', narrow: 'unified' };

function layoutOf(value: Record<string, unknown>, width: DiffWidth): DiffLayout {
  const v = value[LAYOUT_KEYS[width]];
  return v === 'split' || v === 'unified' ? v : DEFAULT_LAYOUT[width];
}

/** The layout chosen on screens of this width. */
export const loadLayout = (width: DiffWidth): DiffLayout => layoutOf(load(), width);

export function saveLayout(width: DiffWidth, layout: DiffLayout): void {
  save({ [LAYOUT_KEYS[width]]: layout }, true);
}

/** Calls `cb` with the layouts on every change of the preferences. Returns the unsubscribe function. */
export const subscribeLayout = (cb: (layouts: Record<DiffWidth, DiffLayout>) => void): (() => void) =>
  subscribe((value) => cb({ wide: layoutOf(value, 'wide'), narrow: layoutOf(value, 'narrow') }));
