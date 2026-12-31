// SPDX-License-Identifier: Apache-2.0
// Combine route parsing and formatting.
//
// Routes (all optionally prefixed with /forts/<fort>):
//   /combine                 (the pull requests)
//   /combine/repositories    (also /combine/repos)
//   /combine/settings?tab=
//   /combine/repos/<repo>?tab=&ref=&path=&line=   (a path that ends in / is a folder)
//   /combine/repos/<repo>/pulls/<n>
//   /combine/repos/<repo>/upstream/pulls/<n>
//   /combine/repos/<repo>/issues?status=
//   /combine/repos/<repo>/issues/<n>
//   /combine/repos/<repo>/upstream/issues/<n>
//   /combine/repos/<repo>/webhooks
//   /combine/repos/<repo>/compare?base=&head=&mode=
//   /combine/repos/<repo>/commits/<sha>
//
// <repo> may contain slashes (org/repo), so the suffix markers are matched at
// the end of the path rather than assuming a single segment.

export type Route =
  | { kind: 'home' }
  | { kind: 'repos' }
  | { kind: 'settings' }
  | { kind: 'repo'; repo: string }
  | { kind: 'pull'; repo: string; number: number }
  | { kind: 'upstream-pull'; repo: string; number: number }
  | { kind: 'issues'; repo: string }
  | { kind: 'issue'; repo: string; number: number }
  | { kind: 'upstream-issue'; repo: string; number: number }
  | { kind: 'webhooks'; repo: string }
  | { kind: 'compare'; repo: string }
  | { kind: 'commit'; repo: string; sha: string }
  | { kind: 'not-found'; path: string };

export interface Location {
  route: Route;
  query: Record<string, string>;
}

export interface DeepLinkDetail {
  rawRoute?: string;
  serviceRoute?: string;
  path?: string;
  search?: string;
  hash?: string;
}

function decodeSegments(raw: string): string {
  return raw
    .split('/')
    .filter(Boolean)
    .map((s) => {
      try {
        return decodeURIComponent(s);
      } catch {
        return s;
      }
    })
    .join('/');
}

function encodeSegments(raw: string): string {
  return raw
    .split('/')
    .map((s) => encodeURIComponent(s))
    .join('/');
}

/** Parses a Scope route, browser path or deep link into a Combine location. */
export function parseLocation(raw: string | null | undefined): Location | null {
  const trimmed = raw?.trim();
  if (!trimmed) return null;
  let normalized = trimmed.startsWith('/') ? trimmed : `/${trimmed}`;
  const fort = normalized.match(/^\/forts\/[^/]+(\/.*)?$/);
  if (fort) normalized = fort[1] ?? '/';

  let url: URL;
  try {
    url = new URL(normalized, 'http://combine.localhost');
  } catch {
    return null;
  }
  const query: Record<string, string> = {};
  url.searchParams.forEach((v, k) => {
    query[k] = v;
  });
  const path = url.pathname.replace(/\/+$/, '');
  if (path !== '/combine' && !path.startsWith('/combine/')) return null;
  return { route: matchRoute(path), query };
}

function matchRoute(path: string): Route {
  if (path === '/combine') return { kind: 'home' };
  if (path === '/combine/repositories' || path === '/combine/repos') return { kind: 'repos' };
  if (path === '/combine/settings') return { kind: 'settings' };
  const prefix = '/combine/repos/';
  if (!path.startsWith(prefix)) return { kind: 'not-found', path };
  const rest = path.slice(prefix.length);
  let m: RegExpMatchArray | null;
  if ((m = rest.match(/^(.+)\/upstream\/pulls\/(\d+)$/))) {
    return { kind: 'upstream-pull', repo: decodeSegments(m[1]), number: Number(m[2]) };
  }
  if ((m = rest.match(/^(.+)\/pulls\/(\d+)$/))) {
    return { kind: 'pull', repo: decodeSegments(m[1]), number: Number(m[2]) };
  }
  if ((m = rest.match(/^(.+)\/upstream\/issues\/(\d+)$/))) {
    return { kind: 'upstream-issue', repo: decodeSegments(m[1]), number: Number(m[2]) };
  }
  if ((m = rest.match(/^(.+)\/issues\/(\d+)$/))) {
    return { kind: 'issue', repo: decodeSegments(m[1]), number: Number(m[2]) };
  }
  if ((m = rest.match(/^(.+)\/issues$/))) {
    return { kind: 'issues', repo: decodeSegments(m[1]) };
  }
  if ((m = rest.match(/^(.+)\/webhooks$/))) {
    return { kind: 'webhooks', repo: decodeSegments(m[1]) };
  }
  if ((m = rest.match(/^(.+)\/compare$/))) {
    return { kind: 'compare', repo: decodeSegments(m[1]) };
  }
  if ((m = rest.match(/^(.+)\/commits\/([^/]+)$/))) {
    return { kind: 'commit', repo: decodeSegments(m[1]), sha: decodeSegments(m[2]) };
  }
  const repo = decodeSegments(rest);
  if (!repo) return { kind: 'not-found', path };
  return { kind: 'repo', repo };
}

/** Parses a `workfort:deep-link` event detail; null when it is not for Combine. */
export function parseDeepLink(detail: DeepLinkDetail | null | undefined): Location | null {
  if (!detail) return null;
  if (detail.serviceRoute && detail.serviceRoute !== '/combine') return null;
  const combined = detail.path ? `${detail.path}${detail.search ?? ''}${detail.hash ?? ''}` : detail.rawRoute;
  return parseLocation(combined);
}

/** Formats a route as a path under /combine (without the fort prefix). */
export function routePath(route: Route): string {
  switch (route.kind) {
    case 'home':
      return '/combine';
    case 'repos':
      return '/combine/repositories';
    case 'settings':
      return '/combine/settings';
    case 'repo':
      return `/combine/repos/${encodeSegments(route.repo)}`;
    case 'pull':
      return `/combine/repos/${encodeSegments(route.repo)}/pulls/${route.number}`;
    case 'upstream-pull':
      return `/combine/repos/${encodeSegments(route.repo)}/upstream/pulls/${route.number}`;
    case 'issues':
      return `/combine/repos/${encodeSegments(route.repo)}/issues`;
    case 'issue':
      return `/combine/repos/${encodeSegments(route.repo)}/issues/${route.number}`;
    case 'upstream-issue':
      return `/combine/repos/${encodeSegments(route.repo)}/upstream/issues/${route.number}`;
    case 'webhooks':
      return `/combine/repos/${encodeSegments(route.repo)}/webhooks`;
    case 'compare':
      return `/combine/repos/${encodeSegments(route.repo)}/compare`;
    case 'commit':
      return `/combine/repos/${encodeSegments(route.repo)}/commits/${encodeURIComponent(route.sha)}`;
    case 'not-found':
      return route.path;
  }
}

/** Formats a query string (with leading `?`), skipping empty values. */
export function queryString(query: Record<string, string | undefined | null>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== null && v !== '') sp.set(k, v);
  }
  const s = sp.toString();
  return s ? `?${s}` : '';
}

/** The browser URL of a Combine location, under /forts/<fort> when set. */
export function href(fort: string | undefined, route: Route, query: Record<string, string | undefined | null> = {}): string {
  const prefix = fort ? `/forts/${encodeURIComponent(fort)}` : '';
  return `${prefix}${routePath(route)}${queryString(query)}`;
}

export function sameRoute(a: Route, b: Route): boolean {
  return routePath(a) === routePath(b);
}

/** Whether a location shows code, which gets the width of the sidebar's labels. */
export function showsCode({ route, query }: Location): boolean {
  switch (route.kind) {
    case 'repo':
      // On all tabs, so that they stay in place when another one opens.
      return true;
    case 'compare':
    case 'commit':
      return true;
    case 'pull':
      return pullTab(PULL_TABS, query) === 'files';
    case 'upstream-pull':
      return pullTab(UPSTREAM_PULL_TABS, query) === 'files';
    default:
      return false;
  }
}

export const PULL_TABS = ['overview', 'commits', 'files', 'checks'] as const;
export const UPSTREAM_PULL_TABS = ['overview', 'files', 'checks'] as const;

/** The open tab of a pull request. A link to a file opens the files. */
export function pullTab<T extends string>(tabs: readonly T[], query: Location['query']): T | 'files' | 'overview' {
  return tabs.find((t) => t === query.tab) ?? (query.file ? 'files' : 'overview');
}

export const REPO_TABS = ['code', 'pulls', 'issues', 'commits', 'refs', 'images'] as const;
export type RepoTab = (typeof REPO_TABS)[number];

/** The open tab of a repository. */
export function repoTab(query: Location['query']): RepoTab {
  return REPO_TABS.find((t) => t === query.tab) ?? 'code';
}
