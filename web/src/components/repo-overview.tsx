// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { api, getAPIBase, qs, repoPath } from '../client';
import { readForgePRList, readPullRequests } from '../lib/answers';
import { eventValue, listen } from '../lib/events';
import { createMediaQuery, COMPACT_QUERY } from '../lib/diff-view';
import { firstLine, relativeTime } from '../lib/format';
import { useNav, type Query } from '../lib/nav';
import { createGet, type Resource } from '../lib/resource';
import { repoTab } from '../lib/routes';
import type { Branch, Commit, CommitList, ForgePRList, PullRequest, Repo, Tag } from '../types';
import { OverflowMenu, type OverflowAction } from './action-bar';
import { CodeBrowser, PathLinks } from './code-browser';
import { ContainerImages } from './container-images';
import { createCopy, EmptyState, ErrorState, Link, LoadingRows, PullState, Sha, TabCount, Time } from './common';
import { SyncState, UpstreamLink, upstreamPage } from './repos-page';
import { createIssueCount, IssuesTab } from './issues';
import { NewPullDialog } from './pull-dialogs';
import { RefSelect } from './ref-select';
import { DeleteRepoDialog, RepoSettingsDialog } from './repo-dialogs';

const LIST_STEP = 100;
const COMMITS_PER_PAGE = 30;

export function RepoOverview(props: { repo: string }) {
  const nav = useNav();
  const path = () => `/repos/${repoPath(props.repo)}`;
  const [repo, { refetch }] = createGet<Repo>(path);
  const [pulls] = createGet<PullRequest[]>(() => `${path()}/pulls${qs({ status: 'open' })}`, readPullRequests);
  const [branches, { refetch: refetchBranches }] = createGet<Branch[]>(() => `${path()}/branches`);
  const [tags, { refetch: refetchTags }] = createGet<Tag[]>(() => `${path()}/tags`);
  const [upstream] = createGet<ForgePRList>(
    () => (repo()?.upstream_url ? `${path()}/upstream/prs${qs({ state: 'open' })}` : null),
    readForgePRList,
  );
  const hasUpstream = () => repo() && !!repo()!.upstream_url;
  const defaultBranch = createMemo(() => repo()?.default_branch || branches()?.find((b) => b.is_default)?.name || '');

  // The totals of the tabs, each once all of it is known.
  const pullCount = () => {
    const own = pulls();
    if (!own || hasUpstream() === undefined) return undefined;
    if (!hasUpstream()) return own.length;
    return upstream() && own.length + upstream()!.pull_requests.length;
  };
  // The forge may take long to list its issues, so the page and its code go first.
  const [painted, setPainted] = createSignal(false);
  createEffect(
    () => !!repo(),
    (loaded) => {
      if (loaded) requestAnimationFrame(() => setTimeout(() => setPainted(true)));
    },
  );
  const issueCount = createIssueCount(() => props.repo, hasUpstream, painted);
  const refCount = () => branches() && tags() && branches()!.length + tags()!.length;

  const tab = () => repoTab(nav.loc().query);
  // Code opens again where it was left.
  let codePlace: Query = {};
  const openTab = (next: string) => {
    if (next === tab()) return;
    const { ref, path: at, line } = nav.loc().query;
    if (tab() === 'code') codePlace = { ref, path: at, line };
    nav.go({ kind: 'repo', repo: props.repo }, next === 'code' ? codePlace : { tab: next, ref: next === 'commits' ? ref : null });
  };

  // On a phone the head has one line of facts, and the menu has the others.
  const compact = createMediaQuery(COMPACT_QUERY);
  const movedFacts = (r: Repo): OverflowAction[] => {
    if (!compact()) return [];
    const page = upstreamPage(r.upstream_url);
    return [
      { value: 'updated', label: `Updated ${relativeTime(r.updated_at)}`, group: 'facts', disabled: true, onSelect: () => {} },
      ...(page ? [{ value: 'upstream', label: 'Open upstream', onSelect: () => void window.open(page, '_blank', 'noopener') }] : []),
    ];
  };

  const cloneURL = () => {
    const known = repo()?.http_url || repo()?.ssh_url;
    if (known) return known;
    // An older server. Only Combine's own page is on the host that serves Git: inside a fort the address isn't known.
    return nav.fort() || getAPIBase() ? undefined : `${window.location.origin}/${repoPath(props.repo)}.git`;
  };
  const [copied, copy] = createCopy();
  const cloneAction = (): OverflowAction[] => {
    const url = cloneURL();
    return url ? [{ value: 'clone', label: 'Copy clone address', onSelect: () => void copy(url) }] : [];
  };

  const [dialog, setDialog] = createSignal<'settings' | 'delete' | 'pull' | null>(null);
  const [syncing, setSyncing] = createSignal(false);
  const [syncs, setSyncs] = createSignal(0);
  const [syncResult, setSyncResult] = createSignal<{ status: number } | { error: unknown } | null>(null);
  const syncError = () => {
    const r = syncResult();
    return r && 'error' in r ? r.error : undefined;
  };
  const syncStatus = () => {
    const r = syncResult();
    return r && 'status' in r ? r.status : undefined;
  };

  const sync = async () => {
    if (syncing()) return;
    setSyncing(true);
    setSyncResult(null);
    try {
      setSyncResult({ status: await api.postStatus(`${path()}/sync`) });
      setSyncs((n) => n + 1);
      void Promise.all([refetchBranches(), refetchTags()]);
    } catch (error) {
      setSyncResult({ error });
    } finally {
      setSyncing(false);
    }
    // A failed sync changes the sync status of the repository too.
    void refetch();
  };

  return (
    <void-page width="full" class="cmb-repo">
      <Show when={repo.loading && !repo()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={repo.error}>
        <ErrorState error={repo.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={repo()}>
        {(r) => (
          <>
            <div class="cmb-repo-header">
              <void-breadcrumbs>
                <void-breadcrumbs-list>
                  <void-breadcrumbs-item>
                    <Link to={{ kind: 'repos' }}>Repositories</Link>
                  </void-breadcrumbs-item>
                </void-breadcrumbs-list>
              </void-breadcrumbs>
              <void-page-head>
                <h1>{r().name}</h1>
                <Show when={r().description}>
                  <p class="cmb-muted">{r().description}</p>
                </Show>
                <void-actions>
                  <Show when={r().upstream_url}>
                    <void-button disabled={syncing()} onClick={() => void sync()}>
                      {syncing() ? 'Syncing…' : 'Sync now'}
                    </void-button>
                  </Show>
                  <OverflowMenu
                    actions={[
                      ...movedFacts(r()),
                      ...cloneAction(),
                      { value: 'settings', label: 'Repository settings', onSelect: () => setDialog('settings') },
                      { value: 'webhooks', label: 'Webhooks', onSelect: () => nav.go({ kind: 'webhooks', repo: props.repo }) },
                      { value: 'delete', label: 'Delete repository', destructive: true, onSelect: () => setDialog('delete') },
                    ]}
                  />
                  <span class="cmb-sr-only" role="status">
                    {copied()}
                  </span>
                </void-actions>
              </void-page-head>
              <div class="cmb-repo-facts">
                <span class="cmb-muted">
                  {r().private ? 'Private' : 'Public'}
                  <Show when={!compact()}>
                    {' '}
                    · Updated <Time iso={r().updated_at} />
                  </Show>
                </span>
                <Show when={r().upstream_url}>
                  <span class="cmb-inline">
                    <SyncState repo={r()} withTime={compact()} />
                    <Show when={!compact()}>
                      <UpstreamLink url={r().upstream_url} />
                      <span class="cmb-muted">
                        <Time iso={r().upstream_last_sync_at} />
                      </span>
                    </Show>
                  </span>
                </Show>
              </div>
            </div>
            <Show when={syncError()}>
              <ErrorState error={syncError()} />
            </Show>
            <Show when={syncStatus()}>
              <void-alert color="success" role="status">
                <void-alert-description>
                  {syncStatus() === 202 ? 'Upstream sync started.' : 'Upstream sync completed.'}
                </void-alert-description>
              </void-alert>
            </Show>
            <RepoSettingsDialog
              repo={r()}
              open={dialog() === 'settings'}
              onSaved={refetch}
              onClose={() => setDialog(null)}
            />
            <DeleteRepoDialog repo={props.repo} open={dialog() === 'delete'} onClose={() => setDialog(null)} />
            <NewPullDialog
              repo={props.repo}
              branches={branches() ?? []}
              defaultBranch={defaultBranch()}
              open={dialog() === 'pull'}
              onClose={() => setDialog(null)}
            />

            <void-tabs value={tab()} ref={listen('void-change', (e: Event) => openTab(eventValue(e)))}>
              <void-tabs-list>
                <void-tabs-trigger value="code">Code</void-tabs-trigger>
                <void-tabs-trigger value="pulls">
                  Pull requests
                  <TabCount value={pullCount()} />
                </void-tabs-trigger>
                <void-tabs-trigger value="issues">
                  Issues
                  <TabCount value={issueCount()} />
                </void-tabs-trigger>
                <void-tabs-trigger value="commits">Commits</void-tabs-trigger>
                <void-tabs-trigger value="refs">
                  Branches and tags
                  <TabCount value={refCount()} />
                </void-tabs-trigger>
                <void-tabs-trigger value="images">Container images</void-tabs-trigger>
              </void-tabs-list>
              <void-tabs-content value="code">
                <Show when={tab() === 'code'}>
                  {/* A sync may have brought new commits. */}
                  <For each={[syncs()]}>
                    {() => <CodeBrowser repo={props.repo} cloneURL={cloneURL()} branches={branches()} tags={tags()} defaultBranch={defaultBranch()} />}
                  </For>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="pulls">
                <Show when={tab() === 'pulls'}>
                  <PullsTab repo={props.repo} pulls={pulls} upstream={!!r().upstream_url} theirs={upstream} onCreate={() => setDialog('pull')} />
                </Show>
              </void-tabs-content>
              <void-tabs-content value="issues">
                <Show when={tab() === 'issues'}>
                  <IssuesTab repo={props.repo} upstream={!!r().upstream_url} />
                </Show>
              </void-tabs-content>
              <void-tabs-content value="commits">
                <Show when={tab() === 'commits'}>
                  <CommitsTab repo={props.repo} branches={branches()} tags={tags()} defaultBranch={defaultBranch()} syncs={syncs()} />
                </Show>
              </void-tabs-content>
              <void-tabs-content value="refs">
                <Show when={tab() === 'refs'}>
                  <RefsTab repo={props.repo} branches={branches} tags={tags} defaultBranch={defaultBranch()} />
                </Show>
              </void-tabs-content>
              <void-tabs-content value="images">
                <Show when={tab() === 'images'}>
                  <ContainerImages repo={props.repo} />
                </Show>
              </void-tabs-content>
            </void-tabs>
          </>
        )}
      </Show>
    </void-page>
  );
}

function PullsTab(props: { repo: string; pulls: Resource<PullRequest[]>; upstream: boolean; theirs: Resource<ForgePRList>; onCreate: () => void }) {
  return (
    <div class="cmb-grid">
      <void-section>
        <void-section-head>
          <h2>Open pull requests</h2>
          <void-button variant="filled" onClick={() => props.onCreate()}>
            New pull request
          </void-button>
        </void-section-head>
        <Show when={props.pulls.error}>
          <ErrorState error={props.pulls.error} />
        </Show>
        <Show when={props.pulls()}>
          {(list) => (
            <Show when={list().length} fallback={<EmptyState title="No open pull requests" />}>
              <void-rows>
                <For each={list()}>
                  {(pr) => (
                    <void-row>
                      <void-row-text>
                        <Link to={{ kind: 'pull', repo: props.repo, number: pr.number }}>
                          <span class="cmb-muted">#{pr.number}</span> {pr.title}
                        </Link>
                        <span class="cmb-muted cmb-small">
                          <code>{pr.source_branch}</code> → <code>{pr.target_branch}</code> · {pr.author?.username} ·{' '}
                          <Time iso={pr.updated_at} />
                        </span>
                      </void-row-text>
                      <PullState status={pr.status} />
                    </void-row>
                  )}
                </For>
              </void-rows>
            </Show>
          )}
        </Show>
      </void-section>

      <Show when={props.upstream}>
        <void-section>
          <void-section-head>
            <h2>Upstream pull requests</h2>
          </void-section-head>
          <Show when={props.theirs.loading && !props.theirs()}>
            <LoadingRows rows={2} />
          </Show>
          <Show when={props.theirs.error}>
            <ErrorState error={props.theirs.error} />
          </Show>
          <Show when={props.theirs()}>
            {(u) => (
              <Show when={u().pull_requests.length} fallback={<EmptyState title="No open upstream pull requests" />}>
                <void-rows>
                  <For each={u().pull_requests}>
                    {(pr) => (
                      <void-row>
                        <void-row-text>
                          <Link to={{ kind: 'upstream-pull', repo: props.repo, number: pr.number }}>
                            <span class="cmb-muted">#{pr.number}</span> {pr.title}
                          </Link>
                          <span class="cmb-muted cmb-small">
                            <code>{pr.source_branch}</code> → <code>{pr.target_branch}</code> · {pr.author}
                          </span>
                        </void-row-text>
                        <PullState status={pr.merged ? 'merged' : pr.state} draft={pr.draft} />
                      </void-row>
                    )}
                  </For>
                </void-rows>
              </Show>
            )}
          </Show>
        </void-section>
      </Show>
    </div>
  );
}

function CommitsTab(props: { repo: string; branches?: Branch[]; tags?: Tag[]; defaultBranch: string; syncs: number }) {
  const nav = useNav();
  const ref = () => nav.loc().query.ref ?? '';
  const path = () => nav.loc().query.path ?? '';
  return (
    <void-stack>
      <div class="cmb-history-head">
        <RefSelect
          bare
          label="Branch or tag"
          value={ref() || props.defaultBranch}
          branches={props.branches ?? []}
          tags={props.tags ?? []}
          onChange={(v) => nav.setQuery({ ref: v === props.defaultBranch ? null : v })}
        />
        <Show when={path()}>
          <h2>History</h2>
          <PathLinks repo={props.repo} gitRef={ref()} path={path()} linkLast />
        </Show>
      </div>
      {/* A new list for each place, so that no page of another one is left. */}
      <For each={[JSON.stringify([ref(), path(), props.syncs])]}>{() => <History repo={props.repo} gitRef={untrack(ref)} path={untrack(path)} />}</For>
    </void-stack>
  );
}

function History(props: { repo: string; gitRef: string; path: string }) {
  const url = (page: number) =>
    `/repos/${repoPath(props.repo)}/commits${qs({ ref: props.gitRef, path: props.path, limit: COMMITS_PER_PAGE, page: page > 1 ? page : undefined })}`;
  const [first, { refetch }] = createGet<CommitList>(() => url(1));
  const [more, setMore] = createSignal<{ commits: Commit[]; page: number; has_more: boolean } | undefined>(undefined);
  const [loadingMore, setLoadingMore] = createSignal(false);
  const [moreError, setMoreError] = createSignal<unknown>(undefined);
  const hasMore = () => (more() ?? first())?.has_more;

  const loadMore = async () => {
    if (loadingMore()) return;
    setLoadingMore(true);
    setMoreError(undefined);
    const before = more();
    const page = (before?.page ?? 1) + 1;
    try {
      const next = await api.get<CommitList>(url(page));
      setMore({ commits: [...(before?.commits ?? []), ...(next.commits ?? [])], page, has_more: next.has_more });
    } catch (err) {
      setMoreError(() => err);
    } finally {
      setLoadingMore(false);
    }
  };
  return (
    <void-section aria-label="Commits">
      <Show when={first.loading && !first()}>
        <LoadingRows rows={6} />
      </Show>
      <Show when={first.error}>
        <ErrorState error={first.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={first()}>{(c) => <CommitRows repo={props.repo} commits={[...(c().commits ?? []), ...(more()?.commits ?? [])]} />}</Show>
      <Show when={moreError()}>
        <ErrorState error={moreError()} />
      </Show>
      <Show when={hasMore()}>
        <void-button size="sm" disabled={loadingMore()} onClick={() => void loadMore()}>
          Load more
        </void-button>
      </Show>
    </void-section>
  );
}

function RefsTab(props: { repo: string; branches: Resource<Branch[]>; tags: Resource<Tag[]>; defaultBranch: string }) {
  const nav = useNav();
  const [base, setBase] = createSignal('');
  const [head, setHead] = createSignal('');
  const [branchLimit, setBranchLimit] = createSignal(LIST_STEP);
  const [tagLimit, setTagLimit] = createSignal(LIST_STEP);
  return (
    <div class="cmb-refs">
      <void-section>
        <void-section-head>
          <h2>Compare</h2>
        </void-section-head>
        <Show when={props.branches()} fallback={<LoadingRows rows={1} />}>
          <div class="cmb-compare-form">
            <RefSelect
              label="Base"
              value={base()}
              allowEmpty={`default (${props.defaultBranch || 'default branch'})`}
              branches={props.branches() ?? []}
              tags={props.tags() ?? []}
              onChange={setBase}
            />
            <span aria-hidden="true">←</span>
            <RefSelect label="Head" value={head()} allowEmpty="choose a ref" branches={props.branches() ?? []} tags={props.tags() ?? []} onChange={setHead} />
            <void-button
              size="sm"
              variant="filled"
              disabled={!head()}
              onClick={() => nav.go({ kind: 'compare', repo: props.repo }, { base: base() || undefined, head: head() })}
            >
              Compare
            </void-button>
          </div>
        </Show>
      </void-section>
      <div class="cmb-grid">
        <void-section>
          <void-section-head>
            <h2>Branches</h2>
          </void-section-head>
          <Show when={props.branches.error}>
            <ErrorState error={props.branches.error} />
          </Show>
          <Show when={props.branches()}>
            {(list) => (
              <Show when={list().length} fallback={<EmptyState title="No branches" />}>
                <void-rows>
                  <For each={list().slice(0, branchLimit())}>
                    {(b) => (
                      <void-row>
                        <void-row-text>
                          <span>
                            <code>{b.name}</code>{' '}
                            <Show when={b.is_default}>
                              <void-badge size="sm" color="info" variant="outline">
                                default
                              </void-badge>
                            </Show>
                          </span>
                        </void-row-text>
                        <Sha sha={b.sha} />
                        <Show when={!b.is_default}>
                          <Link
                            to={{ kind: 'compare', repo: props.repo }}
                            query={{ head: b.name }}
                            aria-label={`Compare ${b.name} with ${props.defaultBranch}`}
                          >
                            Compare
                          </Link>
                        </Show>
                      </void-row>
                    )}
                  </For>
                </void-rows>
                <Show when={list().length > branchLimit()}>
                  <void-button size="sm" onClick={() => setBranchLimit((l) => l + LIST_STEP)}>
                    Load more
                  </void-button>
                </Show>
              </Show>
            )}
          </Show>
        </void-section>

        <void-section>
          <void-section-head>
            <h2>Tags</h2>
          </void-section-head>
          <Show when={props.tags.error}>
            <ErrorState error={props.tags.error} />
          </Show>
          <Show when={props.tags()}>
            {(list) => (
              <Show when={list().length} fallback={<EmptyState title="No tags" />}>
                <void-rows>
                  <For each={list().slice(0, tagLimit())}>
                    {(t) => (
                      <void-row>
                        <void-row-text>
                          <code>{t.name}</code>
                        </void-row-text>
                        <Link to={{ kind: 'commit', repo: props.repo, sha: t.sha }}>
                          <Sha sha={t.sha} />
                        </Link>
                      </void-row>
                    )}
                  </For>
                </void-rows>
                <Show when={list().length > tagLimit()}>
                  <void-button size="sm" onClick={() => setTagLimit((l) => l + LIST_STEP)}>
                    Load more
                  </void-button>
                </Show>
              </Show>
            )}
          </Show>
        </void-section>
      </div>
    </div>
  );
}

export function CommitRows(props: { repo: string; commits: { sha: string; message: string; author: string; date: string }[] }) {
  return (
    <Show when={props.commits?.length} fallback={<EmptyState title="No commits" />}>
      <void-rows>
        <For each={props.commits}>
          {(c) => (
            <void-row>
              <void-row-text>
                <Link to={{ kind: 'commit', repo: props.repo, sha: c.sha }}>{firstLine(c.message)}</Link>
                <span class="cmb-muted cmb-small">
                  {c.author} · <Time iso={c.date} />
                </span>
              </void-row-text>
              <Link to={{ kind: 'commit', repo: props.repo, sha: c.sha }} aria-label={`Commit ${c.sha.slice(0, 7)}`}>
                <Sha sha={c.sha} />
              </Link>
            </void-row>
          )}
        </For>
      </void-rows>
    </Show>
  );
}
