// SPDX-License-Identifier: Apache-2.0
import { createEffect, createSignal, For, Show } from 'solid-js';
import { listen } from '../lib/events';
import { useNav, type Query } from '../lib/nav';
import type { Location, Route } from '../lib/routes';
import { Icon } from './action-bar';
import { Link } from './common';

type Section = 'pulls' | 'repos' | 'keys' | 'server';

interface Entry {
  section: Section;
  label: string;
  to: Route;
  query?: Query;
  /** Outline icon: paths on a 24 by 24 grid. */
  icon: string;
}

const NAV: Entry[] = [
  { section: 'pulls', label: 'Pull requests', to: { kind: 'home' }, icon: 'M6 4a2 2 0 1 0 0 4a2 2 0 0 0 0-4M6 16a2 2 0 1 0 0 4a2 2 0 0 0 0-4M18 16a2 2 0 1 0 0 4a2 2 0 0 0 0-4M6 8v8M18 16V8a2 2 0 0 0-2-2h-5M14 3l-3 3l3 3' },
  { section: 'repos', label: 'Repositories', to: { kind: 'repos' }, icon: 'M6 3h13v18H6a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2M4 19a2 2 0 0 1 2-2h13M9 3v14' },
  { section: 'keys', label: 'Keys & tokens', to: { kind: 'settings' }, query: { tab: 'keys' }, icon: 'M8 12a4 4 0 1 0 0 8a4 4 0 0 0 0-8M10.8 13.2L20 4M16 8l3 3M13.5 10.5l2 2' },
  { section: 'server', label: 'Server settings', to: { kind: 'settings' }, icon: 'M3 7h10M17 7h4M15 5a2 2 0 1 0 0 4a2 2 0 0 0 0-4M3 17h4M11 17h10M9 15a2 2 0 1 0 0 4a2 2 0 0 0 0-4' },
];

/** The git-branch icon Combine has in the app launcher. */
const COMBINE_ICON = 'M7 16a2 2 0 1 0 0 4a2 2 0 0 0 0-4M7 4a2 2 0 1 0 0 4a2 2 0 0 0 0-4M17 4a2 2 0 1 0 0 4a2 2 0 0 0 0-4M7 8v8M7 12h8a2 2 0 0 0 2-2V8';

/** The section a location belongs to; none when there is no such page. */
function sectionOf(loc: Location, admin: boolean): Section | undefined {
  switch (loc.route.kind) {
    case 'home':
    case 'pull':
    case 'upstream-pull':
      return 'pulls';
    case 'settings':
      return admin && loc.query.tab !== 'keys' ? 'server' : 'keys';
    case 'not-found':
      return undefined;
    default:
      return 'repos';
  }
}

/**
 * The app's navigation. On a narrow screen it is a bar, and the menu button
 * opens its links. As a rail it has only the icons: the labels are still
 * their names, and show beside them on hover and focus.
 */
export function Sidebar(props: { pulls?: number; repos?: number; admin: boolean; rail?: boolean }) {
  const nav = useNav();
  const [open, setOpen] = createSignal(false);
  createEffect(nav.loc, () => {
    setOpen(false);
  });

  let menu: HTMLElement | undefined;
  const count = (s: Section) => (s === 'pulls' ? props.pulls : s === 'repos' ? props.repos : undefined);
  const number = (s: Section) => (
    <Show when={count(s) !== undefined}>
      {' '}
      <span class="cmb-count">{count(s)}</span>
    </Show>
  );
  const current = () => sectionOf(nav.loc(), props.admin);

  return (
    <void-sidebar
      class={['cmb-sidebar', { 'cmb-sidebar-open': open(), 'cmb-rail': !!props.rail }]}
      ref={listen(
        'keydown',
        (e: KeyboardEvent) => {
          if (e.key !== 'Escape' || !open()) return;
          setOpen(false);
          menu?.focus();
        },
        { descendants: true },
      )}
    >
      <void-brand>
        <Icon path={COMBINE_ICON} />
        <span class="cmb-nav-label">Combine</span>
      </void-brand>
      <void-hamburger
        class="cmb-menu-button"
        size="sm"
        open={open()}
        aria-controls="cmb-nav-links"
        ref={[(el: HTMLElement) => (menu = el), listen('void-open', () => setOpen(true)), listen('void-close', () => setOpen(false))]}
      />
      <void-nav-links id="cmb-nav-links">
        <For each={NAV.filter((n) => n.section !== 'server' || props.admin)}>
          {(n) => (
            <Link to={n.to} query={n.query} aria-current={current() === n.section ? 'page' : undefined}>
              <Icon path={n.icon} />
              {/* In a rail the count is part of the label that shows on hover and focus. */}
              <span class="cmb-nav-label">
                {n.label}
                <Show when={props.rail}>{number(n.section)}</Show>
              </span>
              <Show when={!props.rail}>{number(n.section)}</Show>
            </Link>
          )}
        </For>
      </void-nav-links>
    </void-sidebar>
  );
}
