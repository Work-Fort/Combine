// SPDX-License-Identifier: Apache-2.0
// How the diff is shown at the width of the page: split or unified, wrapped
// or not. The width decides, not the kind of device, so turning a screen
// switches the view.
import { createMemo, createSignal, onCleanup, onSettled } from 'solid-js';
import type { DiffLayout, DiffWidth } from './diff';
import type { Nav } from './nav';
import { loadLayout, saveLayout, subscribeLayout } from './preferences';

/** From here on the file list is beside the code, and split is the default. */
export const WIDE_QUERY = '(width >= 1000px)';
/** Too narrow for split and for line numbers. */
export const PHONE_QUERY = '(width <= 640px)';
/** The head of a repository has room for one line of facts. */
export const COMPACT_QUERY = '(width <= 600px)';

/** Whether a media query matches, kept up to date. */
export function createMediaQuery(query: string): () => boolean {
  const list = typeof window !== 'undefined' && window.matchMedia ? window.matchMedia(query) : undefined;
  const [matches, setMatches] = createSignal(list?.matches ?? false);
  onSettled(() => {
    if (!list) return;
    const update = () => setMatches(list.matches);
    update();
    list.addEventListener('change', update);
    return () => list.removeEventListener('change', update);
  });
  return matches;
}

export interface DiffView {
  wide: () => boolean;
  phone: () => boolean;
  layout: () => DiffLayout;
  /** Remembers the choice for screens of this width only. */
  setLayout: (layout: DiffLayout) => void;
  wrap: () => boolean;
  setWrap: (wrap: boolean) => void;
}

export function createDiffView(nav: Nav): DiffView {
  const wide = createMediaQuery(WIDE_QUERY);
  const phone = createMediaQuery(PHONE_QUERY);
  const width = (): DiffWidth => (wide() ? 'wide' : 'narrow');
  const [chosen, setChosen] = createSignal<Record<DiffWidth, DiffLayout>>({ wide: loadLayout('wide'), narrow: loadLayout('narrow') });
  onCleanup(subscribeLayout(setChosen));
  const [wrapChoice, setWrap] = createSignal<boolean | null>(null);

  // A link can ask for a view (?view=). It counts at the width the link was
  // opened at, until the reader chooses another one.
  const linkedAt = width();
  const linked = () => {
    const v = nav.loc().query.view;
    return width() === linkedAt && (v === 'split' || v === 'unified') ? v : undefined;
  };
  const layout = createMemo<DiffLayout>(() => (phone() ? 'unified' : (linked() ?? chosen()[width()])));

  return {
    wide,
    phone,
    layout,
    setLayout(next) {
      const w = width();
      setChosen((c) => ({ ...c, [w]: next }));
      saveLayout(w, next);
      if (nav.loc().query.view) nav.setQuery({ view: null }, { replace: true });
    },
    // Columns side by side and a phone's screen are too narrow for long lines.
    wrap: () => wrapChoice() ?? (phone() || layout() === 'split'),
    setWrap,
  };
}
