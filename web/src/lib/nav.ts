// SPDX-License-Identifier: Apache-2.0
import { createContext, useContext } from 'solid-js';
import type { Location, Route } from './routes';

export type Query = Record<string, string | undefined | null>;

export interface Nav {
  /** The fort Combine is mounted in; undefined when standalone. */
  fort: () => string | undefined;
  /** The current location. */
  loc: () => Location;
  /** Navigates to a route (pushState) with the given query. */
  go: (route: Route, query?: Query, opts?: { replace?: boolean }) => void;
  /** Merges `patch` into the current query; null/'' removes a key. */
  setQuery: (patch: Query, opts?: { replace?: boolean }) => void;
  /** A pull request was merged, closed or reopened: the sidebar counts again. */
  pullsChanged: () => void;
  /** The browser href of a route, for <a href>. */
  href: (route: Route, query?: Query) => string;
}

export const NavContext = createContext<Nav>();

export function useNav(): Nav {
  return useContext(NavContext);
}
