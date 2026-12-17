// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { api, qs } from '../client';
import { eventValue, listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { createResource } from '../lib/resource';
import type { Repo, RepoPullRequest } from '../types';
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

export function Home() {
  const nav = useNav();
  const [filter, setFilter] = createSignal('');
  const prStatus = () => {
    const s = nav.loc().query.status;
    return (PR_STATUSES as readonly string[]).includes(s ?? '') ? s! : 'open';
  };

  const [repos, { refetch: refetchRepos }] = createResource(
    () => true,
    () => api.get<Repo[]>('/repos'),
  );
  const [pulls, { refetch: refetchPulls }] = createResource(
    () => prStatus(),
    (status) => api.get<RepoPullRequest[]>(`/pulls${qs({ status, limit: 100 })}`),
  );

  const filtered = createMemo(() => {
    const f = filter().trim().toLowerCase();
    const list = repos() ?? [];
    return f ? list.filter((r) => r.name.toLowerCase().includes(f) || (r.description ?? '').toLowerCase().includes(f)) : list;
  });

  return (
    <void-page>
      <void-page-head>
        <span data-void-type="label">Combine</span>
        <h1>Repositories</h1>
      </void-page-head>

      <void-section>
        <void-section-head>
          <h2>Pull requests</h2>
          <void-segmented-control
            aria-label="Pull request status"
            size="sm"
            value={prStatus()}
            ref={listen('void-change', (e: Event) => nav.setQuery({ status: eventValue(e) === 'open' ? null : eventValue(e) }, { replace: true }))}
          >
            <For each={PR_STATUSES}>{(s) => <void-segmented-control-item value={s}>{s[0].toUpperCase() + s.slice(1)}</void-segmented-control-item>}</For>
          </void-segmented-control>
        </void-section-head>
        <Show when={pulls.loading && !pulls()}>
          <LoadingRows />
        </Show>
        <Show when={pulls.error}>
          <ErrorState error={pulls.error} onRetry={() => void refetchPulls()} />
        </Show>
        <Show when={pulls()}>
          {(list) => (
            <Show when={list().length} fallback={<EmptyState title={`No ${prStatus() === 'all' ? '' : `${prStatus()} `}pull requests`} />}>
              <void-table hoverable compact>
                <table>
                  <thead>
                    <tr>
                      <th data-stack="title">Pull request</th>
                      <th>Repository</th>
                      <th>Status</th>
                      <th>Author</th>
                      <th>Updated</th>
                    </tr>
                  </thead>
                  <tbody>
                    <For each={list()}>
                      {(pr) => (
                        <tr>
                          <td>
                            <Link to={{ kind: 'pull', repo: pr.repo, number: pr.number }}>
                              <span class="cmb-muted">#{pr.number}</span> {pr.title}
                            </Link>
                            <div class="cmb-muted cmb-small">
                              <code>{pr.source_branch}</code> → <code>{pr.target_branch}</code>
                            </div>
                          </td>
                          <td>
                            <Link to={{ kind: 'repo', repo: pr.repo }}>{pr.repo}</Link>
                          </td>
                          <td>
                            <PullStatusBadge status={pr.status} />
                          </td>
                          <td>{pr.author?.username}</td>
                          <td>
                            <Time iso={pr.updated_at} />
                          </td>
                        </tr>
                      )}
                    </For>
                  </tbody>
                </table>
              </void-table>
            </Show>
          )}
        </Show>
      </void-section>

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
            <void-table hoverable compact>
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
