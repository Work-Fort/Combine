// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, For, Match, onSettled, Show, Switch } from 'solid-js';
import { api, apiURL } from '../client';
import { createGet, createResource } from '../lib/resource';
import type { CurrentUser, Repo, RepoPullRequest } from '../types';
import { NavContext, type Nav, type Query } from '../lib/nav';
import { href, parseDeepLink, parseLocation, routePath, showsCode, type DeepLinkDetail, type Location, type Route } from '../lib/routes';
import { Compare } from './compare';
import { CommitView } from './commit';
import { IssueDetail, IssuesPage, UpstreamIssueDetail } from './issues';
import { PullDetail } from './pull-detail';
import { PullsPage } from './pulls-page';
import { RepoOverview } from './repo-overview';
import { ReposPage } from './repos-page';
import { SettingsPage } from './settings-page';
import { Sidebar } from './sidebar';
import { UpstreamPull } from './upstream-pull';
import { WebhooksPage } from './webhooks';
import { Link } from './common';
// Colours every <void-diff>. Bundled here: Scope does not provide it.
import '@voidable/highlight';
import '@voidable/highlight/styles.css';
import '../styles/app.css';

const HOME: Location = { route: { kind: 'home' }, query: {} };

function cleanQuery(q: Query): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== null && v !== '') out[k] = v;
  return out;
}

export function App(props: { connected: boolean; route?: string; fort?: string }) {
  const [loc, setLoc] = createSignal<Location>(parseLocation(props.route) ?? HOME);

  const pushURL = (next: Location, replace?: boolean) => {
    const url = href(props.fort, next.route, next.query);
    try {
      if (replace) window.history.replaceState(window.history.state, '', url);
      else window.history.pushState({ combine: true }, '', url);
    } catch {
      // Sandboxed or file:// contexts: keep in-app state only.
    }
  };

  const nav: Nav = {
    fort: () => props.fort || undefined,
    loc,
    go(route: Route, query: Query = {}, opts) {
      const next = { route, query: cleanQuery(query) };
      setLoc(next);
      pushURL(next, opts?.replace);
      if (!opts?.replace) window.scrollTo?.({ top: 0 });
    },
    setQuery(patch: Query, opts) {
      const cur = loc();
      const next = { route: cur.route, query: cleanQuery({ ...cur.query, ...patch }) };
      setLoc(next);
      pushURL(next, opts?.replace);
    },
    pullsChanged: () => void refetchOpenPulls(),
    href: (route: Route, query: Query = {}) => href(props.fort, route, cleanQuery(query)),
  };

  onSettled(() => {
    const onDeepLink = (ev: Event) => {
      const next = parseDeepLink((ev as CustomEvent<DeepLinkDetail>).detail);
      if (next) setLoc(next);
    };
    const onPop = () => {
      const next = parseLocation(`${window.location.pathname}${window.location.search}`);
      if (next) setLoc(next);
    };
    window.addEventListener('workfort:deep-link', onDeepLink);
    window.addEventListener('popstate', onPop);
    return () => {
      window.removeEventListener('workfort:deep-link', onDeepLink);
      window.removeEventListener('popstate', onPop);
    };
  });

  const route = () => loc().route;
  // Remount the page when the route (not just the query) changes.
  const pageKey = createMemo(() => routePath(route()));

  // The sidebar's counts, asked for again whenever another page opens.
  const [user] = createGet<CurrentUser>(() => '/user');
  const [repos, { refetch: refetchRepos }] = createGet<Repo[]>(() => '/repos');
  const [openPulls, { refetch: refetchOpenPulls }] = createResource(
    () => '/pulls?status=open&limit=1',
    (path: string) => api.page<RepoPullRequest>(path),
    apiURL,
  );
  createEffect(
    pageKey,
    () => {
      void refetchRepos();
      void refetchOpenPulls();
    },
    { defer: true },
  );

  return (
    <NavContext value={nav}>
      <void-shell nav="side">
        <Sidebar pulls={openPulls()?.total} repos={repos()?.length} admin={!!user()?.policy_admin} rail={showsCode(loc())} />
        {/* Not a <main>: the host page has one around every app. */}
        <div class="cmb-shell">
          <Show when={!props.connected}>
            <void-banner color="warning">
              <void-banner-title>Combine is unreachable</void-banner-title>
              <void-banner-description>The Combine service is not connected. Data may be stale or fail to load.</void-banner-description>
            </void-banner>
          </Show>
          <For each={[pageKey()]}>
            {() => (
              <Switch>
                <Match when={route().kind === 'home'}>
                  <PullsPage repos={repos()} />
                </Match>
                <Match when={route().kind === 'repos'}>
                  <ReposPage repos={repos} onRetry={() => void refetchRepos()} />
                </Match>
                <Match when={route().kind === 'settings'}>
                  <SettingsPage />
                </Match>
                <Match when={route().kind === 'repo' && (route() as { repo: string })}>
                  {(r) => <RepoOverview repo={r().repo} />}
                </Match>
                <Match when={route().kind === 'pull' && (route() as { repo: string; number: number })}>
                  {(r) => <PullDetail repo={r().repo} number={r().number} />}
                </Match>
                <Match when={route().kind === 'upstream-pull' && (route() as { repo: string; number: number })}>
                  {(r) => <UpstreamPull repo={r().repo} number={r().number} />}
                </Match>
                <Match when={route().kind === 'issues' && (route() as { repo: string })}>
                  {(r) => <IssuesPage repo={r().repo} />}
                </Match>
                <Match when={route().kind === 'issue' && (route() as { repo: string; number: number })}>
                  {(r) => <IssueDetail repo={r().repo} number={r().number} />}
                </Match>
                <Match when={route().kind === 'upstream-issue' && (route() as { repo: string; number: number })}>
                  {(r) => <UpstreamIssueDetail repo={r().repo} number={r().number} />}
                </Match>
                <Match when={route().kind === 'webhooks' && (route() as { repo: string })}>
                  {(r) => <WebhooksPage repo={r().repo} />}
                </Match>
                <Match when={route().kind === 'compare' && (route() as { repo: string })}>
                  {(r) => <Compare repo={r().repo} />}
                </Match>
                <Match when={route().kind === 'commit' && (route() as { repo: string; sha: string })}>
                  {(r) => <CommitView repo={r().repo} sha={r().sha} />}
                </Match>
                <Match when={route().kind === 'not-found'}>
                  <void-empty bordered>
                    <h3>Page not found</h3>
                    <p>
                      <Link to={{ kind: 'repos' }}>Back to repositories</Link>
                    </p>
                  </void-empty>
                </Match>
              </Switch>
            )}
          </For>
        </div>
      </void-shell>
    </NavContext>
  );
}
