// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import type { Resource } from '../lib/resource';
import type { Repo } from '../types';
import { OverflowMenu } from './action-bar';
import { EmptyState, ErrorState, Link, LoadingRows, Time } from './common';
import { NewRepoDialog } from './repo-dialogs';

/** How the last sync went; with `withTime` a good one says when it was. */
export function SyncState(props: { repo: Repo; withTime?: boolean }) {
  const status = () => props.repo.upstream_last_sync_status;
  const color = () => (status() === 'ok' || status() === 'success' ? 'success' : status() === 'error' || status() === 'failed' ? 'error' : 'default');
  return (
    <Show when={props.repo.upstream_url}>
      <void-state color={color()} title={props.repo.upstream_last_sync_error || undefined}>
        <Show when={props.withTime && color() === 'success' && props.repo.upstream_last_sync_at} fallback={status() ? `Sync ${status()}` : 'Not synced'}>
          <span>
            Synced <Time iso={props.repo.upstream_last_sync_at} />
          </span>
        </Show>
      </void-state>
    </Show>
  );
}

/** The web page of an upstream repository; empty if its URL doesn't tell. */
export function upstreamPage(url = ''): string {
  const m = url.match(/^git@([^:]+):(.+?)(\.git)?$/);
  if (m) return `https://${m[1]}/${m[2]}`;
  return /^https?:\/\//.test(url) ? url.replace(/\.git$/, '') : '';
}

/** A browser link to an upstream repository, or its URL as text. */
export function UpstreamLink(props: { url?: string }) {
  const web = () => upstreamPage(props.url);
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

/** The list of repositories, which the app loads for the sidebar too. */
export function ReposPage(props: { repos: Resource<Repo[]>; onRetry: () => void }) {
  const [filter, setFilter] = createSignal('');
  const [dialog, setDialog] = createSignal<'create' | 'import' | null>(null);

  const filtered = createMemo(() => {
    const f = filter().trim().toLowerCase();
    const list = props.repos() ?? [];
    return f ? list.filter((r) => r.name.toLowerCase().includes(f) || (r.description ?? '').toLowerCase().includes(f)) : list;
  });

  return (
    <void-page width="full" class="cmb-index">
      <void-page-head>
        <h1>Repositories</h1>
        <void-actions>
          <void-button variant="filled" onClick={() => setDialog('create')}>
            New repository
          </void-button>
          <OverflowMenu actions={[{ value: 'import', label: 'Import repository', onSelect: () => setDialog('import') }]} />
        </void-actions>
      </void-page-head>
      <NewRepoDialog mode="create" open={dialog() === 'create'} onClose={() => setDialog(null)} />
      <NewRepoDialog mode="import" open={dialog() === 'import'} onClose={() => setDialog(null)} />

      <void-section>
        <div class="cmb-list-filter">
          <void-input
            type="search"
            size="sm"
            placeholder="Filter repositories"
            aria-label="Filter repositories"
            ref={listen('void-input', (e: Event) => setFilter(eventValue(e)))}
          />
        </div>
        <Show when={props.repos.loading && !props.repos()}>
          <LoadingRows rows={5} />
        </Show>
        <Show when={props.repos.error}>
          <ErrorState error={props.repos.error} onRetry={props.onRetry} />
        </Show>
        <Show when={props.repos()}>
          <Show
            when={filtered().length}
            fallback={<EmptyState title={filter() ? `No repositories match “${filter()}”` : 'No repositories yet'} />}
          >
            <void-table hoverable compact aria-label="Repositories" stack="48rem">
              <table>
                <thead>
                  <tr>
                    <th data-stack="title">Name</th>
                    <th>Default branch</th>
                    <th>Upstream</th>
                    <th>Sync</th>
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
                            <void-badge size="sm" variant="outline" class="cmb-neutral">
                              Private
                            </void-badge>
                          </Show>
                          <Show when={r.description}>
                            <div class="cmb-muted cmb-small">{r.description}</div>
                          </Show>
                        </td>
                        <td data-empty={r.default_branch ? undefined : ''}>
                          <Show when={r.default_branch}>
                            <code>{r.default_branch}</code>
                          </Show>
                        </td>
                        <td data-empty={r.upstream_url ? undefined : ''}>
                          <UpstreamLink url={r.upstream_url} />
                        </td>
                        <td data-empty={r.upstream_url ? undefined : ''}>
                          <SyncState repo={r} />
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
