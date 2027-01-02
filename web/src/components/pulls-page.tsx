// SPDX-License-Identifier: Apache-2.0
import { For, onCleanup, Show } from 'solid-js';
import { api, apiURL, qs } from '../client';
import { eventValue, listen } from '../lib/events';
import { stateLabel } from '../lib/format';
import { useNav, type Query } from '../lib/nav';
import { createResource } from '../lib/resource';
import type { CIState, Repo, RepoPullRequest, ReviewState } from '../types';
import { AttentionList, createAttention } from './attention';
import { ErrorState, Link, LoadingRows, Pagination, PullState, Time } from './common';

const PR_STATUSES = ['open', 'merged', 'closed', 'all'] as const;

/** Pull requests per page of the index. */
export const PULLS_PAGE_SIZE = 25;

/** How long typing in the search waits before it updates the URL (ms). */
const SEARCH_DEBOUNCE = 300;

/** How long the index waits before it asks once more for CI states that were not known yet (ms). */
export const CI_STATE_DELAY = 4000;

const CI_STATE: Partial<Record<CIState, { color: 'success' | 'error' | 'caution'; label: string }>> = {
  success: { color: 'success', label: 'Passing' },
  failing: { color: 'error', label: 'Failing' },
  pending: { color: 'caution', label: 'Pending' },
};

/** The CI state of an open pull request's head on the upstream forge, as served by /pulls. */
function CICell(props: { state?: CIState }) {
  return (
    <Show when={props.state && CI_STATE[props.state]}>
      {(s) => <void-state color={s().color}>{s().label}</void-state>}
    </Show>
  );
}

function ReviewCell(props: { state?: ReviewState }) {
  return (
    <Show when={props.state}>
      <void-state class="cmb-review-state" color={props.state === 'approved' ? 'success' : props.state === 'changes_requested' ? 'warning' : 'default'}>
        {stateLabel(props.state!)}
      </void-state>
    </Show>
  );
}

/** The pull requests of all repositories: filters in the URL query, paginated on the server. */
export function PullsPage(props: { repos: Repo[] | undefined }) {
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

  const attention = createAttention({
    wanted: () => query().attention === '1',
    page,
    pageSize: PULLS_PAGE_SIZE,
    setPage: (n) => nav.setQuery({ page: n > 1 ? String(n) : null }, { replace: true }),
  });

  const pullsPath = () =>
    !attention.active() && `/pulls${qs({ status: status(), repo: repo(), q: q(), page: page(), limit: PULLS_PAGE_SIZE })}`;

  // Combine lists pull requests without waiting for the forge, and reads the
  // CI states it doesn't know in the background: ask for them again, once.
  let ciTimer: ReturnType<typeof setTimeout> | undefined;
  let ciAsked: string | undefined;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    clearTimeout(ciTimer);
  });

  const [pulls, { refetch }] = createResource(
    pullsPath,
    async (path: string) => {
      clearTimeout(ciTimer);
      if (path !== ciAsked) ciAsked = undefined;
      const res = await api.page<RepoPullRequest>(path);
      if (!disposed && path === pullsPath() && path !== ciAsked && res.items.some((pr) => pr.ci_state === 'unknown')) {
        ciAsked = path;
        ciTimer = setTimeout(() => void refetch(), CI_STATE_DELAY);
      }
      return res;
    },
    apiURL,
  );

  const emptyTitle = () => {
    const what = `No ${status() === 'all' ? '' : `${status()} `}pull requests`;
    if (q()) return `No results for “${q()}”${repo() ? ` in ${repo()}` : ''}`;
    return repo() ? `${what} in ${repo()}` : what;
  };

  let section: HTMLElement | undefined;
  const pagination = (total: number | undefined) => (
    <Show when={(total ?? 0) > PULLS_PAGE_SIZE}>
      <Pagination
        total={total ?? 0}
        pageSize={PULLS_PAGE_SIZE}
        page={page()}
        onChange={(n) => {
          nav.setQuery({ page: n > 1 ? String(n) : null });
          section?.scrollIntoView?.({ block: 'start' });
        }}
      />
    </Show>
  );

  return (
    <void-page width="full" class="cmb-index">
      <void-page-head>
        <h1>Pull requests</h1>
      </void-page-head>
      <void-section ref={(el: HTMLElement) => (section = el)}>
        <void-toolbar label="Pull request filters" class="cmb-pull-filters">
          <void-segmented-control
            aria-label="Pull request status"
            size="sm"
            value={status()}
            disabled={attention.active()}
            ref={listen('void-change', (e: Event) => setFilter({ status: eventValue(e) === 'open' ? null : eventValue(e) }, true))}
          >
            <For each={PR_STATUSES}>{(s) => <void-segmented-control-item value={s}>{s[0].toUpperCase() + s.slice(1)}</void-segmented-control-item>}</For>
          </void-segmented-control>
          <void-combobox
            size="sm"
            aria-label="Repository"
            placeholder="All repositories"
            value={repo()}
            disabled={attention.active()}
            ref={listen('void-change', (e: Event) => setFilter({ repo: eventValue(e) || null }))}
          >
            <void-combobox-content>
              <void-option value="">All repositories</void-option>
              <For each={props.repos ?? []}>{(r) => <void-option value={r.name}>{r.name}</void-option>}</For>
            </void-combobox-content>
          </void-combobox>
          {/* Without a Flow that answers there is nothing to switch on. */}
          <Show when={attention.ready() || attention.active()}>
            <void-switch
              size="sm"
              checked={attention.active()}
              disabled={!attention.ready()}
              ref={listen('void-change', (e: Event) =>
                setFilter({ attention: (e as CustomEvent<{ checked: boolean }>).detail.checked ? '1' : null }),
              )}
            >
              Needs my attention
              <Show when={attention.ready()}>
                <void-badge size="sm" variant="outline" color={attention.total() ? 'info' : 'default'}>
                  {attention.total()}
                </void-badge>
              </Show>
            </void-switch>
          </Show>
          <void-spacer />
          <void-input
            type="search"
            size="sm"
            placeholder="Search title, branch or author"
            aria-label="Search pull requests"
            value={q()}
            disabled={attention.active()}
            ref={listen('void-input', (e: Event) => onSearch(eventValue(e)))}
          />
        </void-toolbar>
        <Show when={!attention.active()} fallback={<AttentionList page={attention.data()} pagination={pagination} />}>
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
                <void-table hoverable compact aria-label="Pull requests" stack="48rem">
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
                      <For each={res().items} keyed={(pr: RepoPullRequest) => `${pr.repo}#${pr.number}`}>
                        {(pr) => (
                          <tr>
                            <td>
                              <void-row-text>
                                <Link to={{ kind: 'pull', repo: pr().repo, number: pr().number }}>
                                  <span class="cmb-muted">#{pr().number}</span> {pr().title}
                                </Link>
                                <span data-void-type="caption">
                                  <code>{pr().source_branch}</code> → <code>{pr().target_branch}</code>
                                  <Show when={pr().author?.username}> · {pr().author.username}</Show>
                                </span>
                              </void-row-text>
                            </td>
                            <td>
                              <Link to={{ kind: 'repo', repo: pr().repo }}>{pr().repo}</Link>
                            </td>
                            <td>
                              <PullState status={pr().status} />
                            </td>
                            <td data-empty={pr().ci_state && CI_STATE[pr().ci_state!] ? undefined : ''}>
                              <CICell state={pr().ci_state} />
                            </td>
                            <td data-empty={pr().review_state ? undefined : ''}>
                              <ReviewCell state={pr().review_state} />
                            </td>
                            <td>
                              <Time iso={pr().updated_at} />
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </void-table>
                {pagination(res().total)}
              </Show>
            )}
          </Show>
        </Show>
      </void-section>
    </void-page>
  );
}
