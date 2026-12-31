// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readForgePRList, readPullRequests } from '../lib/answers';
import { firstLine } from '../lib/format';
import { useNav } from '../lib/nav';
import { createGet } from '../lib/resource';
import type { Branch, CommitList, ForgePRList, PullRequest, Repo, Tag } from '../types';
import { OverflowMenu } from './action-bar';
import { ContainerImages } from './container-images';
import { Breadcrumbs, EmptyState, ErrorState, Link, LoadingRows, PullState, Sha, Time } from './common';
import { SyncState, UpstreamLink } from './repos-page';
import { OpenIssues } from './issues';
import { NewPullDialog } from './pull-dialogs';
import { DeleteRepoDialog, RepoSettingsDialog } from './repo-dialogs';

export function RefSelect(props: {
  label: string;
  value: string;
  branches: Branch[];
  tags: Tag[];
  onChange: (v: string) => void;
  allowEmpty?: string;
}) {
  // Options before the branch/tag groups: the empty choice and a ref that is
  // in the URL but not in either list (a commit SHA).
  const leading = createMemo(() => {
    const out: { value: string; label: string }[] = [];
    if (props.allowEmpty !== undefined) out.push({ value: '', label: props.allowEmpty });
    const v = props.value;
    if (v && !props.branches.some((b) => b.name === v) && !props.tags.some((t) => t.name === v)) out.push({ value: v, label: v });
    return out;
  });
  return (
    <void-field label={props.label}>
      <void-select size="sm">
        <select aria-label={props.label} value={props.value} onChange={(e) => props.onChange(e.currentTarget.value)}>
          <For each={leading()} keyed={(o: { value: string }) => o.value}>
            {(o) => <option value={o().value}>{o().label}</option>}
          </For>
          <optgroup label="Branches">
            <For each={props.branches}>{(b) => <option value={b.name}>{b.name}</option>}</For>
          </optgroup>
          <optgroup label="Tags" hidden={!props.tags.length}>
            <For each={props.tags}>{(t) => <option value={t.name}>{t.name}</option>}</For>
          </optgroup>
        </select>
      </void-select>
    </void-field>
  );
}

export function RepoOverview(props: { repo: string }) {
  const nav = useNav();
  const path = () => `/repos/${repoPath(props.repo)}`;
  const [repo, { refetch }] = createGet<Repo>(path);
  const [pulls] = createGet<PullRequest[]>(() => `${path()}/pulls${qs({ status: 'open' })}`, readPullRequests);
  const [branches, { refetch: refetchBranches }] = createGet<Branch[]>(() => `${path()}/branches`);
  const [tags, { refetch: refetchTags }] = createGet<Tag[]>(() => `${path()}/tags`);
  const [commits, { refetch: refetchCommits }] = createGet<CommitList>(() => `${path()}/commits${qs({ limit: 15 })}`);
  const [upstream] = createGet<ForgePRList>(
    () => (repo()?.upstream_url ? `${path()}/upstream/prs${qs({ state: 'open' })}` : null),
    readForgePRList,
  );

  const [base, setBase] = createSignal('');
  const [head, setHead] = createSignal('');
  const defaultBranch = createMemo(() => repo()?.default_branch ?? branches()?.find((b) => b.is_default)?.name ?? '');

  const [dialog, setDialog] = createSignal<'settings' | 'delete' | 'pull' | null>(null);
  const [syncing, setSyncing] = createSignal(false);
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
      void Promise.all([refetchBranches(), refetchTags(), refetchCommits()]);
    } catch (error) {
      setSyncResult({ error });
    } finally {
      setSyncing(false);
    }
    // A failed sync changes the sync status of the repository too.
    void refetch();
  };

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} />
      <Show when={repo.loading && !repo()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={repo.error}>
        <ErrorState error={repo.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={repo()}>
        {(r) => (
          <>
            <void-page-head>
              <span data-void-type="label">Repository</span>
              <h1>{r().name}</h1>
              <Show when={r().description}>
                <p class="cmb-muted">{r().description}</p>
              </Show>
              <void-actions>
                <Show when={r().upstream_url}>
                  <void-button variant="filled" disabled={syncing()} onClick={() => void sync()}>
                    {syncing() ? 'Syncing…' : 'Sync now'}
                  </void-button>
                </Show>
                <OverflowMenu
                  actions={[
                    { value: 'settings', label: 'Repository settings', onSelect: () => setDialog('settings') },
                    { value: 'webhooks', label: 'Webhooks', onSelect: () => nav.go({ kind: 'webhooks', repo: props.repo }) },
                    { value: 'delete', label: 'Delete repository', destructive: true, onSelect: () => setDialog('delete') },
                  ]}
                />
              </void-actions>
            </void-page-head>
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
            <void-description-list>
              <dl>
                <div>
                  <dt>Default branch</dt>
                  <dd>
                    <Show when={defaultBranch()}>
                      <code>{defaultBranch()}</code>
                    </Show>
                  </dd>
                </div>
                <div>
                  <dt>Visibility</dt>
                  <dd>{r().private ? 'Private' : 'Public'}</dd>
                </div>
                <Show when={r().upstream_url}>
                  <div>
                    <dt>Upstream</dt>
                    <dd class="cmb-inline">
                      <UpstreamLink url={r().upstream_url} />
                      <SyncState repo={r()} />
                      <Show when={r().upstream_last_sync_at}>
                        <span class="cmb-muted cmb-small">
                          synced <Time iso={r().upstream_last_sync_at} />
                        </span>
                      </Show>
                    </dd>
                  </div>
                </Show>
                <div>
                  <dt>Updated</dt>
                  <dd>
                    <Time iso={r().updated_at} />
                  </dd>
                </div>
              </dl>
            </void-description-list>

            <div class="cmb-grid">
              <void-section>
                <void-section-head>
                  <h2>Open pull requests</h2>
                  <void-button size="sm" onClick={() => setDialog('pull')}>
                    New pull request
                  </void-button>
                </void-section-head>
                <Show when={pulls.error}>
                  <ErrorState error={pulls.error} />
                </Show>
                <Show when={pulls()}>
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

              <Show when={r().upstream_url}>
                <void-section>
                  <void-section-head>
                    <h2>Upstream pull requests</h2>
                  </void-section-head>
                  <Show when={upstream.loading && !upstream()}>
                    <LoadingRows rows={2} />
                  </Show>
                  <Show when={upstream.error}>
                    <ErrorState error={upstream.error} />
                  </Show>
                  <Show when={upstream()}>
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

              <OpenIssues repo={props.repo} />

              <void-section>
                <void-section-head>
                  <h2>Compare</h2>
                </void-section-head>
                <Show when={branches()} fallback={<LoadingRows rows={1} />}>
                  <div class="cmb-compare-form">
                    <RefSelect
                      label="Base"
                      value={base()}
                      allowEmpty={`default (${defaultBranch() || 'default branch'})`}
                      branches={branches() ?? []}
                      tags={tags() ?? []}
                      onChange={setBase}
                    />
                    <span aria-hidden="true">←</span>
                    <RefSelect label="Head" value={head()} allowEmpty="choose a ref" branches={branches() ?? []} tags={tags() ?? []} onChange={setHead} />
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

              <void-section>
                <void-section-head>
                  <h2>Branches</h2>
                </void-section-head>
                <Show when={branches.error}>
                  <ErrorState error={branches.error} />
                </Show>
                <Show when={branches()}>
                  {(list) => (
                    <Show when={list().length} fallback={<EmptyState title="No branches" />}>
                      <void-rows>
                        <For each={list()}>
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
                                  aria-label={`Compare ${b.name} with ${defaultBranch()}`}
                                >
                                  Compare
                                </Link>
                              </Show>
                            </void-row>
                          )}
                        </For>
                      </void-rows>
                    </Show>
                  )}
                </Show>
              </void-section>

              <void-section>
                <void-section-head>
                  <h2>Tags</h2>
                </void-section-head>
                <Show when={tags.error}>
                  <ErrorState error={tags.error} />
                </Show>
                <Show when={tags()}>
                  {(list) => (
                    <Show when={list().length} fallback={<EmptyState title="No tags" />}>
                      <void-rows>
                        <For each={list().slice(0, 20)}>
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
                    </Show>
                  )}
                </Show>
              </void-section>
            </div>

            <ContainerImages repo={props.repo} />

            <void-section>
              <void-section-head>
                <h2>Recent commits</h2>
                <Show when={commits()?.ref}>
                  <span data-void-type="label">{commits()!.ref}</span>
                </Show>
              </void-section-head>
              <Show when={commits.error}>
                <ErrorState error={commits.error} />
              </Show>
              <Show when={commits()}>
                {(c) => <CommitRows repo={props.repo} commits={c().commits} />}
              </Show>
            </void-section>
            <NewPullDialog
              repo={props.repo}
              branches={branches() ?? []}
              defaultBranch={defaultBranch()}
              open={dialog() === 'pull'}
              onClose={() => setDialog(null)}
            />
          </>
        )}
      </Show>
    </void-page>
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
