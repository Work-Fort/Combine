// SPDX-License-Identifier: Apache-2.0
// A preferences bridge like Scope's: it has its values at once, keeps them
// when the page is loaded again, and notifies on every change.
import type { Page } from '@playwright/test';

export type Preferences = Record<string, unknown>;

export interface BridgeWindow {
  __WORKFORT_PREFERENCES__?: unknown;
  __patches: { ns: string; partial: Preferences; immediate: boolean }[];
  __subscribers: Set<(v: Preferences) => void>;
  __remote: (v: Preferences) => void;
}

/** Installs the bridge, with Combine's preferences as another session left them. */
export async function installPreferences(page: Page, initial: Preferences = {}) {
  await page.addInitScript((first) => {
    const w = window as unknown as BridgeWindow;
    // The name of a window outlives its pages, as Scope's database does.
    const read = () => (window.name ? (JSON.parse(window.name) as Preferences) : first);
    const write = (v: Preferences) => {
      window.name = JSON.stringify(v);
      for (const cb of [...w.__subscribers]) cb(v);
    };
    w.__patches = [];
    w.__subscribers = new Set();
    w.__remote = write;
    w.__WORKFORT_PREFERENCES__ = Object.freeze({
      get: (ns: string) => (ns === 'combine' ? read() : {}),
      patch: (ns: string, partial: Preferences, options?: { immediate?: boolean }) => {
        w.__patches.push({ ns, partial, immediate: !!options?.immediate });
        write({ ...read(), ...partial });
        return Promise.resolve();
      },
      subscribe: (_ns: string, cb: (v: Preferences) => void) => {
        w.__subscribers.add(cb);
        return () => w.__subscribers.delete(cb);
      },
    });
  }, initial);
}

/** What Combine has saved with the bridge. */
export const savedPreferences = (page: Page) =>
  page.evaluate(() => (window as unknown as { __WORKFORT_PREFERENCES__: { get: (ns: string) => Preferences } }).__WORKFORT_PREFERENCES__.get('combine'));
