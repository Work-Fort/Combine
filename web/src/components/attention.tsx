// SPDX-License-Identifier: Apache-2.0
// The "Needs my attention" mode of the pull request index: the caller's open
// Flow actions that have a pull request.
import { timestampDate } from '@bufbuild/protobuf/wkt';
import { For, Match, onCleanup, Show, Switch } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { attentionLink, combineRepo, fetchAttention, flowBase, flowProblem, watchFlow, type AttentionPage, type FlowItem, type FlowProblem } from '../lib/flow';
import { useNav } from '../lib/nav';
import { createResource } from '../lib/resource';
import { EmptyState, Link, LoadingRows, PullStatusBadge, Time } from './common';

export interface Attention {
  /** The switch is on and Flow can be used (or is still being asked). */
  active: () => boolean;
  /** Flow answered: the switch can be used. */
  ready: () => boolean;
  /** Why the switch can't be used, if so. */
  problem: () => FlowProblem | undefined;
  total: () => number;
  data: () => AttentionPage | undefined;
}

/** An empty page although there are items, on earlier pages. */
const pastEnd = (p: AttentionPage) => !p.items.length && p.total > 0 && p.offset >= p.total;

/** Loads the attention list of the current fort and keeps it live. */
export function createAttention(opts: {
  wanted: () => boolean;
  page: () => number;
  pageSize: number;
  setPage: (page: number) => void;
}): Attention {
  const nav = useNav();
  const base = () => {
    const fort = nav.fort();
    return fort && flowBase(fort);
  };
  const offset = () => (opts.wanted() ? (opts.page() - 1) * opts.pageSize : 0);

  let stop: (() => void) | undefined;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    stop?.();
  });

  // The badge and the table share this query. While the switch is off it asks
  // for the first page, which is what turning it on shows.
  const [data, { refetch }] = createResource(
    () => {
      const b = base();
      // A string, so that unrelated query changes don't refetch.
      return b && `${offset()} ${b}`;
    },
    async (key) => {
      const [at, b] = key.split(' ');
      const res = await fetchAttention(b, opts.pageSize, Number(at));
      // Follow changes once Flow is known to work here.
      if (!disposed) stop ??= watchFlow(b, () => void refetch());
      // Items can be dealt with while a later page is open: go to the last one.
      if (!disposed && pastEnd(res) && res.offset === offset()) opts.setPage(Math.ceil(res.total / opts.pageSize));
      return res;
    },
    (key) => `attention ${key}`,
  );

  const problem = (): FlowProblem | undefined => {
    if (!base()) return 'no-fort';
    return data.error ? flowProblem(data.error) : undefined;
  };
  const active = () => opts.wanted() && !problem();

  return { active, ready: () => !!data() && !problem(), problem, total: () => data()?.total ?? 0, data };
}

function TitleCell(props: { item: FlowItem }) {
  const pr = () => props.item.pr;
  const link = () => attentionLink(pr());
  const inApp = () => {
    const l = link();
    return l && 'to' in l && l;
  };
  const external = () => {
    const l = link();
    return l && 'url' in l && l;
  };
  return (
    <void-row-text>
      <Switch fallback={<span>{props.item.title}</span>}>
        <Match when={inApp()}>
          {(l) => (
            <Link to={l().to} query={l().query}>
              {props.item.title}
            </Link>
          )}
        </Match>
        <Match when={external()}>
          {(l) => (
            <a href={l().url} target="_blank" rel="noopener noreferrer">
              {props.item.title} ↗
            </a>
          )}
        </Match>
      </Switch>
      <Show when={pr().number || pr().combineBranch}>
        <span data-void-type="caption">
          <Show when={pr().number}>#{pr().number}</Show>
          <Show when={pr().number && pr().combineBranch}> · </Show>
          <Show when={pr().combineBranch}>
            <code>{pr().combineBranch}</code>
          </Show>
        </span>
      </Show>
    </void-row-text>
  );
}

function ActionCell(props: { kind?: string }) {
  const kinds = () => (props.kind === 'both' ? ['assigned', 'approval'] : props.kind ? [props.kind] : []);
  return (
    <Show when={kinds().length} fallback={<span class="cmb-muted">—</span>}>
      <div class="cmb-inline">
        <For each={kinds()}>
          {(k) => (
            <void-badge size="sm" variant="outline" color={k === 'approval' ? 'warning' : 'info'}>
              {k}
            </void-badge>
          )}
        </For>
      </div>
    </Show>
  );
}

export function AttentionList(props: { page: AttentionPage | undefined; pagination: (total: number) => JSX.Element }) {
  return (
    <Show when={props.page && !pastEnd(props.page) && props.page} fallback={<LoadingRows />}>
      {(res) => (
        <Show
          when={res().items.length}
          fallback={
            <EmptyState title="Nothing needs your attention">
              Pull requests that are assigned to you or wait for your approval in Flow appear here.
            </EmptyState>
          }
        >
          <void-table hoverable compact aria-label="Pull requests that need my attention" stack="48rem">
            <table>
              <thead>
                <tr>
                  <th data-stack="title">Pull request</th>
                  <th>Repository</th>
                  <th>Status</th>
                  <th>Action</th>
                  <th>Updated</th>
                </tr>
              </thead>
              <tbody>
                <For each={res().items}>
                  {(item) => (
                    <tr>
                      <td>
                        <TitleCell item={item} />
                      </td>
                      <td>
                        <Show when={combineRepo(item.pr)} fallback={item.pr.repo || <span class="cmb-muted">—</span>}>
                          {(repo) => <Link to={{ kind: 'repo', repo: repo() }}>{repo()}</Link>}
                        </Show>
                      </td>
                      <td>
                        <Show when={item.pr.state} fallback={<span class="cmb-muted">—</span>}>
                          <PullStatusBadge status={item.pr.state.toLowerCase()} />
                        </Show>
                      </td>
                      <td>
                        <ActionCell kind={item.actionKind} />
                      </td>
                      <td>
                        <Time iso={item.updatedAt && timestampDate(item.updatedAt).toISOString()} />
                      </td>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </void-table>
          {props.pagination(res().total)}
        </Show>
      )}
    </Show>
  );
}
