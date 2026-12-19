// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, onCleanup, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { eventValue, listen } from '../lib/events';
import { useNav, type Query } from '../lib/nav';
import { createResource } from '../lib/resource';
import type { ForgeChecks, Repo, RepoPullRequest, ReviewState } from '../types';
import { EmptyState, ErrorState, Link, LoadingRows, PullStatusBadge, Time } from './common';

export function SyncBadge(props: { repo: Repo }) {
  const status = () => props.repo.upstream_last_sync_status;
  const color = () => (status() === 'ok' || status() === 'success' ? 'success' : status() === 'error' || status() === 'failed' ? 'error' : 'default');
  return (
    <Show when={props.repo.upstream_url}>
      <void-badge size="sm" variant="outline" color={color()} title={props.repo.upstream_last_sync_error || undefined}>
        {status() ? `sync ${status()}` : 'not synced'}
      </void-badge>
    </Show>
  );
}

/** A browser link to an upstream repository, or its URL as text. */
export function UpstreamLink(props: { url?: string }) {
  const web = () => {
    const u = props.url ?? '';
    const m = u.match(/^git@([^:]+):(.+?)(\.git)?$/);
    if (m) return `https://${m[1]}/${m[2]}`;
    if (/^https?:\/\//.test(u)) return u.replace(/\.git$/, '');
    return '';
  };
  return (
    <Show when={props.url}>
      <Show when={web()} fallback={<code>{props.url}</code>}>
        <a href={web()} target="_blank" rel="noopener">
          {web().replace(/^https?:\/\//, '')} ↗
        </a>
      </Show>
    </Show>
  );
}

const PR_STATUSES = ['open', 'merged', 'closed', 'all'] as const;

/** Pull requests per page of the index. */
export const PULLS_PAGE_SIZE = 25;

/** How long typing in the search waits before it updates the URL (ms). */
const SEARCH_DEBOUNCE = 300;

/** The CI summary of a commit: passing, failing, pending, or none. */
type CIState = 'passing' | 'failing' | 'pending' | 'none';

const ciCache = new Map<string, Promise<CIState>>();

function ciState(repo: string, sha: string): Promise<CIState> {
  const key = `${repo}@${sha}`;
  let p = ciCache.get(key);
  if (!p) {
    p = api.get<ForgeChecks>(`/repos/${repoPath(repo)}/ci/checks${qs({ sha })}`).then((c) =>
      c.summary.failed ? 'failing' : c.summary.pending ? 'pending' : c.summary.total ? 'passing' : 'none',
    );
    // Forget failures, so a later visit asks again.
    p.catch(() => ciCache.delete(key));
    ciCache.set(key, p);
  }
  return p;
}

const CI_BADGE: Record<Exclude<CIState, 'none'>, 'success' | 'error' | 'caution'> = {
  passing: 'success',
  failing: 'error',
  pending: 'caution',
};

/** The CI state of an open pull request's head on the upstream forge. */
function CICell(props: { pr: RepoPullRequest; upstream: boolean }) {
  const [state] = createResource(
    () => (props.upstream && props.pr.status === 'open' && props.pr.head_sha ? ([props.pr.repo, props.pr.head_sha] as const) : null),
    ([repo, sha]) => ciState(repo, sha),
  );
  return (
    <Show when={state() && state() !== 'none' && state()} fallback={<span class="cmb-muted">—</span>}>
      {(s) => (
        <void-badge size="sm" variant="outline" color={CI_BADGE[s() as Exclude<CIState, 'none'>]}>
          {s()}
        </void-badge>
      )}
    </Show>
  );
}

function ReviewCell(props: { state?: ReviewState }) {
  return (
    <Show when={props.state} fallback={<span class="cmb-muted">—</span>}>
      <void-badge
        size="sm"
        variant="outline"
        color={props.state === 'approved' ? 'success' : props.state === 'changes_requested' ? 'warning' : 'default'}
      >
        {props.state === 'changes_requested' ? 'changes requested' : props.state}
      </void-badge>
    </Show>
  );
}

/** The cross-repository pull request index: filters in the URL query, paginated on the server. */
function PullIndex(props: { repos: Repo[] | undefined }) {
  const nav = useNav();
  const query = () => nav.loc().query;
  const status = () => {
    const s = query().status;
    return (PR_STATUSES as readonly string[]).includes(s ?? '') ? s! : 'open';
  };
  const repo = () => query().repo || '';
  const q = () => (query().q ?? '').trim();
  const page = () => {
    const n = Number(query().page);
    return Number.isInteger(n) && n > 1 ? n : 1;
  };
  const upstreams = createMemo(() => new Set((props.repos ?? []).filter((r) => r.upstream_url).map((r) => r.name)));

  /** Changes filters (back to page 1); typing replaces the history entry. */
  const setFilter = (patch: Query, replace = false) => nav.setQuery({ ...patch, page: null }, { replace });

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(searchTimer));
  const onSearch = (value: string) => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      if (value.trim() !== q()) setFilter({ q: value.trim() || null }, true);
    }, SEARCH_DEBOUNCE);
  };

  const [pulls, { refetch }] = createResource(
    () => `/pulls${qs({ status: status(), repo: repo(), q: q(), page: page(), limit: PULLS_PAGE_SIZE })}`,
    (path) => api.page<RepoPullRequest>(path),
  );
  const pages = () => Math.max(1, Math.ceil((pulls()?.total ?? 0) / PULLS_PAGE_SIZE));

  const emptyTitle = () => {
    const what = `No ${status() === 'all' ? '' : `${status()} `}pull requests`;
    if (q()) return `No results for “${q()}”${repo() ? ` in ${repo()}` : ''}`;
    return repo() ? `${what} in ${repo()}` : what;
  };

  let section: HTMLElement | undefined;

  return (
    <void-section ref={(el: HTMLElement) => (section = el)}>
      <void-section-head>
        <h2>Pull requests</h2>
      </void-section-head>
      <void-toolbar label="Pull request filters" class="cmb-pull-filters">
        <void-segmented-control
          aria-label="Pull request status"
          size="sm"
          value={status()}
          ref={listen('void-change', (e: Event) => setFilter({ status: eventValue(e) === 'open' ? null : eventValue(e) }, true))}
        >
          <For each={PR_STATUSES}>{(s) => <void-segmented-control-item value={s}>{s[0].toUpperCase() + s.slice(1)}</void-segmented-control-item>}</For>
        </void-segmented-control>
        <void-combobox
          size="sm"
          aria-label="Repository"
          placeholder="All repositories"
          value={repo()}
          ref={listen('void-change', (e: Event) => setFilter({ repo: eventValue(e) || null }))}
        >
          <void-combobox-content>
            <void-option value="">All repositories</void-option>
            <For each={props.repos ?? []}>{(r) => <void-option value={r.name}>{r.name}</void-option>}</For>
          </void-combobox-content>
        </void-combobox>
        <void-spacer />
        <void-input
          type="search"
          size="sm"
          placeholder="Search title, branch or author"
          aria-label="Search pull requests"
          value={q()}
          ref={listen('void-input', (e: Event) => onSearch(eventValue(e)))}
        />
      </void-toolbar>
      <Show when={pulls.loading && !pulls()}>
        <LoadingRows />
      </Show>
      <Show when={pulls.error}>
        <ErrorState error={pulls.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={pulls()}>
        {(res) => (
          <Show
            when={res().items.length}
            fallback={
              <void-empty bordered size="sm">
                <h3>{emptyTitle()}</h3>
                <Show when={repo() || q() || page() > 1}>
                  <void-actions>
                    <void-button size="sm" onClick={() => setFilter({ repo: null, q: null })}>
                      Clear filters
                    </void-button>
                  </void-actions>
                </Show>
              </void-empty>
            }
          >
            <void-table hoverable compact aria-label="Pull requests" stack="48rem" class="cmb-pull-table">
              <table>
                <thead>
                  <tr>
                    <th data-stack="title">Pull request</th>
                    <th>Repository</th>
                    <th>Status</th>
                    <th>CI</th>
                    <th>Review</th>
                    <th>Updated</th>
                  </tr>
                </thead>
                <tbody>
                  <For each={res().items}>
                    {(pr) => (
                      <tr>
                        <td>
                          <void-row-text>
                            <Link to={{ kind: 'pull', repo: pr.repo, number: pr.number }}>
                              <span class="cmb-muted">#{pr.number}</span> {pr.title}
                            </Link>
                            <span data-void-type="caption">
                              <code>{pr.source_branch}</code> → <code>{pr.target_branch}</code>
                              <Show when={pr.author?.username}> · {pr.author.username}</Show>
                            </span>
                          </void-row-text>
                        </td>
                        <td>
                          <Link to={{ kind: 'repo', repo: pr.repo }}>{pr.repo}</Link>
                        </td>
                        <td>
                          <PullStatusBadge status={pr.status} />
                        </td>
                        <td>
                          <CICell pr={pr} upstream={upstreams().has(pr.repo)} />
                        </td>
                        <td>
                          <ReviewCell state={pr.review_state} />
                        </td>
                        <td>
                          <Time iso={pr.updated_at} />
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </void-table>
            <Show when={pages() > 1}>
              <void-pagination
                param="page"
                total={pages()}
                value={page()}
                ref={listen('void-change', (e: Event) => {
                  e.preventDefault();
                  const n = (e as CustomEvent<{ value: number }>).detail.value;
                  nav.setQuery({ page: n > 1 ? String(n) : null });
                  section?.scrollIntoView?.({ block: 'start' });
                })}
              />
            </Show>
          </Show>
        )}
      </Show>
    </void-section>
  );
}

export function Home() {
  const [filter, setFilter] = createSignal('');
  const [repos, { refetch: refetchRepos }] = createResource(
    () => true,
    () => api.get<Repo[]>('/repos'),
  );

  const filtered = createMemo(() => {
    const f = filter().trim().toLowerCase();
    const list = repos() ?? [];
    return f ? list.filter((r) => r.name.toLowerCase().includes(f) || (r.description ?? '').toLowerCase().includes(f)) : list;
  });

  return (
    <void-page width="wide">
      <void-page-head>
        <span data-void-type="label">Combine</span>
        <h1>Repositories</h1>
      </void-page-head>

      <PullIndex repos={repos()} />

      <void-section>
        <void-section-head>
          <h2>All repositories</h2>
          <void-input
            type="search"
            size="sm"
            placeholder="Filter repositories"
            aria-label="Filter repositories"
            ref={listen('void-input', (e: Event) => setFilter(eventValue(e)))}
          />
        </void-section-head>
        <Show when={repos.loading && !repos()}>
          <LoadingRows rows={5} />
        </Show>
        <Show when={repos.error}>
          <ErrorState error={repos.error} onRetry={() => void refetchRepos()} />
        </Show>
        <Show when={repos()}>
          <Show
            when={filtered().length}
            fallback={<EmptyState title={filter() ? `No repositories match “${filter()}”` : 'No repositories yet'} />}
          >
            <void-table hoverable compact aria-label="Repositories">
              <table>
                <thead>
                  <tr>
                    <th data-stack="title">Name</th>
                    <th>Default branch</th>
                    <th>Upstream</th>
                    <th>Updated</th>
                  </tr>
                </thead>
                <tbody>
                  <For each={filtered()}>
                    {(r) => (
                      <tr>
                        <td>
                          <Link to={{ kind: 'repo', repo: r.name }}>
                            <strong>{r.name}</strong>
                          </Link>
                          <Show when={r.private}>
                            {' '}
                            <void-badge size="sm" variant="outline">
                              private
                            </void-badge>
                          </Show>
                          <Show when={r.description}>
                            <div class="cmb-muted cmb-small">{r.description}</div>
                          </Show>
                        </td>
                        <td>
                          <Show when={r.default_branch} fallback={<span class="cmb-muted">—</span>}>
                            <code>{r.default_branch}</code>
                          </Show>
                        </td>
                        <td>
                          <Show when={r.upstream_url} fallback={<span class="cmb-muted">—</span>}>
                            <div class="cmb-inline">
                              <UpstreamLink url={r.upstream_url} />
                              <SyncBadge repo={r} />
                            </div>
                          </Show>
                        </td>
                        <td>
                          <Time iso={r.updated_at} />
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </void-table>
          </Show>
        </Show>
      </void-section>
    </void-page>
  );
}
