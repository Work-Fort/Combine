// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, For, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readPullRequest, type Wire } from '../lib/answers';
import { viewedKey } from '../lib/diff';
import { createDiffView } from '../lib/diff-view';
import { eventValue, listen } from '../lib/events';
import { firstLine, stateLabel } from '../lib/format';
import { useNav } from '../lib/nav';
import { createGet } from '../lib/resource';
import { PULL_TABS, pullTab } from '../lib/routes';
import type { Commit, DiffFile, PullRequest, Repo, Review, StructuredDiff } from '../types';
import { BottomBar, createPullActions, MergeBar, OverflowMenu, pullMenu, type OverflowAction, type PullActions } from './action-bar';
import { ChecksPanel, createChecks } from './checks';
import { Breadcrumbs, EmptyState, ErrorState, Link, LoadingRows, PullState, Sha, TabCount, Time } from './common';
import { Markdown } from './markdown';
import { EditPullDialog } from './pull-dialogs';
import { DiffViewer, wrapAction, type Draft, type ReviewHooks, type ThreadComment } from './diff-viewer';
import { createReview, FinishReview, FinishReviewButton, ReviewForm, Submitted, type ReviewModel } from './review';

const VERDICTS = [
  { value: 'approved', label: 'Approve' },
  { value: 'changes_requested', label: 'Request changes' },
  { value: 'commented', label: 'Comment' },
];

function draftsKey(repo: string, n: number) {
  return `combine:drafts:${repo}:${n}`;
}

function loadDrafts(key: string): Draft[] {
  try {
    return JSON.parse(localStorage.getItem(key) ?? '[]') as Draft[];
  } catch {
    return [];
  }
}

function saveDrafts(key: string, drafts: Draft[]) {
  try {
    if (drafts.length) localStorage.setItem(key, JSON.stringify(drafts));
    else localStorage.removeItem(key);
  } catch {
    // Ignore storage failures; drafts stay in memory.
  }
}

export function PullDetail(props: { repo: string; number: number }) {
  const nav = useNav();
  const base = () => `/repos/${repoPath(props.repo)}/pulls/${props.number}`;

  const [pr, { refetch: refetchPR, mutate: setPR }] = createGet<PullRequest>(base, readPullRequest);
  const [repo] = createGet<Repo>(() => `/repos/${repoPath(props.repo)}`);
  const [reviews, { refetch: refetchReviews }] = createGet<Review[]>(() => `${base()}/reviews`);
  const [commits] = createGet<Commit[]>(() => `${base()}/commits`);
  const [diff, { refetch: refetchDiff }] = createGet<StructuredDiff>(() => `${base()}/diff${qs({ format: 'json' })}`);

  const tab = createMemo(() => pullTab(PULL_TABS, nav.loc().query));
  const view = createDiffView(nav);
  const isOpen = () => pr()?.status === 'open';
  /** A phone has the buttons for a review and a merge at the end of the screen, below the code. */
  const buttonsBelow = () => isOpen() && compact();
  /** There the head is short too, so that the code starts near the top. */
  const compact = () => tab() === 'files' && view.phone();
  // Beside the merge button only where the repository has an upstream, whose CI it is.
  const checks = createChecks(
    () => props.repo,
    () => (tab() === 'checks' || (isOpen() && repo()?.upstream_url) ? pr()?.head_sha : undefined),
  );

  const [drafts, setDrafts] = createSignal<Draft[]>([]);
  createEffect(
    () => draftsKey(props.repo, props.number),
    (k) => {
      setDrafts(loadDrafts(k));
    },
  );
  const updateDrafts = (next: Draft[]) => {
    setDrafts(next);
    saveDrafts(draftsKey(props.repo, props.number), next);
  };

  const comments = createMemo<ThreadComment[]>(() =>
    (reviews() ?? []).flatMap((r) =>
      (r.comments ?? []).map((c) => ({ ...c, side: c.side ?? 'right', author: r.author, state: r.state })),
    ),
  );

  const threads: ReviewHooks = {
    get open() {
      return isOpen();
    },
    get comments() {
      return comments();
    },
    get drafts() {
      return drafts();
    },
    addDraft: (d) => updateDrafts([...drafts(), { ...d, id: `d${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}` }]),
    updateDraft: (id, body) => updateDrafts(drafts().map((d) => (d.id === id ? { ...d, body } : d))),
    removeDraft: (id) => updateDrafts(drafts().filter((d) => d.id !== id)),
  };

  const review = createReview({
    verdicts: VERDICTS,
    verdict: 'commented',
    comments: () => drafts().length,
    complete: (verdict, body) => verdict !== 'commented' || body !== '' || drafts().length > 0,
    async send(verdict, body) {
      await api.post(`${base()}/reviews`, {
        state: verdict,
        body: body || undefined,
        comments: drafts().map((d) => ({ path: d.path, side: d.side, line: d.line, body: d.body })),
      });
      updateDrafts([]);
      void refetchReviews();
    },
    texts: {
      summary: 'Review summary',
      verdict: 'Review verdict',
      placeholder: 'Leave a review summary (optional)',
      submitted: 'Review submitted.',
    },
  });
  const [finishing, setFinishing] = createSignal(false);

  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>(null);
  const [editing, setEditing] = createSignal(false);
  const changed = (next: PullRequest) => {
    setPR(next);
    void refetchDiff();
  };
  /** Runs a change of the pull request, and shows why when it fails. */
  async function run(change: () => Promise<Wire<PullRequest>>) {
    setBusy(true);
    setError(null);
    try {
      changed(readPullRequest(await change()));
      nav.pullsChanged();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  const setStatus = (status: 'open' | 'closed') => run(() => api.patch<Wire<PullRequest>>(base(), { status }));
  const methods = createMemo(() => {
    const r = repo();
    const on = MERGE_METHODS.filter((m) =>
      m.value === 'merge' ? (r?.allow_merge_commit ?? true) : m.value === 'squash' ? (r?.allow_squash_merge ?? true) : (r?.allow_rebase_merge ?? true),
    );
    return on.length ? on : MERGE_METHODS;
  });
  const actions = createPullActions({
    methodLabel: 'Merge method',
    mergeLabel: 'Merge pull request',
    closeLabel: 'Close pull request',
    methods,
    blocked: () => (pr()?.mergeable === false ? 'Merge conflicts must be resolved before merging.' : undefined),
    failedChecks: () => checks[0]()?.summary.failed ?? 0,
    busy,
    merge: (method) =>
      run(() =>
        api.post<Wire<PullRequest>>(`${base()}/merge`, {
          merge_method: method,
          // The commit that is shown, so that a later push isn't merged unseen.
          expected_head_sha: pr()?.head_sha || undefined,
        }),
      ),
    close: () => setStatus('closed'),
    edit: () => setEditing(true),
  });
  /** Between a phone and a wide screen the bar of the diff has no room for this. */
  const viewMenu = () => (tab() === 'files' && !view.wide() && !view.phone() ? [wrapAction(view)] : []);

  const loadFull = async (path: string): Promise<DiffFile | undefined> => {
    const d = await api.get<StructuredDiff>(`${base()}/diff${qs({ format: 'json', path, full: 'true' })}`);
    return d.files.find((f) => f.path === path || f.old_path === path);
  };

  return (
    <void-page width="full" class="cmb-pull">
      <Breadcrumbs repo={props.repo} current={`Pull request #${props.number}`} />
      <Show when={pr.loading && !pr()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={pr.error}>
        <ErrorState error={pr.error} onRetry={() => void refetchPR()} />
      </Show>
      <Show when={pr()}>
        {(p) => (
          <>
            <PullHeader
              pr={p()}
              actions={buttonsBelow() ? undefined : actions}
              wide={view.wide()}
              compact={compact()}
              menu={viewMenu()}
              busy={busy()}
              onReopen={() => void setStatus('open')}
              onEdit={() => setEditing(true)}
            />
            <Show when={error() && !buttonsBelow()}>
              <ErrorState error={error()} />
            </Show>
            <EditPullDialog
              open={editing()}
              title={p().title}
              body={p().body}
              onSave={async (changes) => changed(readPullRequest(await api.patch<Wire<PullRequest>>(base(), changes)))}
              onClose={() => setEditing(false)}
            />
            <void-tabs value={tab()} ref={listen('void-change', (e: Event) => nav.setQuery({ tab: eventValue(e), file: null, side: null, line: null }))}>
              <void-tabs-list>
                <void-tabs-trigger value="overview">Overview</void-tabs-trigger>
                <void-tabs-trigger value="commits">
                  Commits
                  <TabCount value={commits()?.length} />
                </void-tabs-trigger>
                <void-tabs-trigger value="files">
                  Files changed
                  <TabCount value={diff() && (diff()!.total_files || diff()!.files.length)} />
                </void-tabs-trigger>
                <void-tabs-trigger value="checks">Checks</void-tabs-trigger>
              </void-tabs-list>
              <void-tabs-content value="overview">
                <Show when={tab() === 'overview'}>
                  <Overview repo={props.repo} pr={p()} reviews={reviews()} reviewsError={reviews.error} review={isOpen() ? review : undefined} />
                </Show>
              </void-tabs-content>
              <void-tabs-content value="commits">
                <Show when={tab() === 'commits'}>
                  <Show when={commits.error}>
                    <ErrorState error={commits.error} />
                  </Show>
                  <Show when={commits()} fallback={<LoadingRows />}>
                    {(list) => (
                      <Show when={list().length} fallback={<EmptyState title="No commits" />}>
                        <void-rows>
                          <For each={list()}>
                            {(c) => (
                              <void-row>
                                <void-row-text>
                                  <Link to={{ kind: 'commit', repo: props.repo, sha: c.sha }}>{firstLine(c.message)}</Link>
                                  <span class="cmb-muted cmb-small">
                                    {c.author} · <Time iso={c.date} />
                                  </span>
                                </void-row-text>
                                <Link to={{ kind: 'commit', repo: props.repo, sha: c.sha }}>
                                  <Sha sha={c.sha} />
                                </Link>
                              </void-row>
                            )}
                          </For>
                        </void-rows>
                      </Show>
                    )}
                  </Show>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="files">
                <Show when={tab() === 'files'}>
                  <Show when={diff.error}>
                    <ErrorState error={diff.error} onRetry={() => void refetchDiff()} />
                  </Show>
                  <Show when={!buttonsBelow()}>
                    <Submitted review={review} />
                  </Show>
                  <FinishReview review={review} open={finishing()} onClose={() => setFinishing(false)} />
                  <Show when={diff()} fallback={<Show when={!diff.error}><LoadingRows rows={6} /></Show>}>
                    {(d) => (
                      <DiffViewer
                        diff={d()}
                        repo={props.repo}
                        headRef={d().head_sha || p().head_sha}
                        baseRef={d().base_sha || p().base_sha}
                        loadFull={loadFull}
                        review={threads}
                        viewedKey={isOpen() ? viewedKey(props.repo, props.number, d().head_sha || p().head_sha || '') : undefined}
                        view={view}
                        finish={
                          <Show when={isOpen()}>
                            <FinishReviewButton review={review} onOpen={() => setFinishing(true)} />
                          </Show>
                        }
                        menu={buttonsBelow() ? pullMenu(actions, true) : []}
                        menuRef={actions.menuRef}
                      />
                    )}
                  </Show>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="checks">
                <Show when={tab() === 'checks'}>
                  <ChecksPanel repo={props.repo} sha={p().head_sha} branch={p().source_branch} source={checks} />
                </Show>
              </void-tabs-content>
            </void-tabs>
            <Show when={buttonsBelow()}>
              <BottomBar
                actions={actions}
                result={
                  <Show when={error()} fallback={<Submitted review={review} />}>
                    <ErrorState error={error()} />
                  </Show>
                }
              >
                <FinishReviewButton review={review} onOpen={() => setFinishing(true)} />
              </BottomBar>
            </Show>
          </>
        )}
      </Show>
    </void-page>
  );
}

const MERGE_METHODS = [
  { value: 'merge', label: 'Create a merge commit' },
  { value: 'squash', label: 'Squash and merge' },
  { value: 'rebase', label: 'Rebase and merge' },
] as const;

function PullHeader(props: {
  pr: PullRequest;
  /** What an open pull request offers here; not set where the buttons are below the code. */
  actions?: PullActions;
  wide: boolean;
  /** Only the title, the state and the author. */
  compact: boolean;
  menu: OverflowAction[];
  busy: boolean;
  onReopen: () => void;
  onEdit: () => void;
}) {
  return (
    <header class="cmb-pr-header">
      <void-page-head flush>
        <h1>{props.pr.title}</h1>
        <Show when={props.pr.status === 'open' && props.actions}>{(actions) => <MergeBar actions={actions()} wide={props.wide} menu={props.menu} />}</Show>
        <Show when={props.pr.status !== 'open'}>
          <void-toolbar>
            <Show when={props.pr.status === 'closed'}>
              <void-button variant="filled" disabled={props.busy} onClick={() => props.onReopen()}>
                Reopen pull request
              </void-button>
            </Show>
            <OverflowMenu actions={[...props.menu, { value: 'edit', label: 'Edit details', disabled: props.busy, onSelect: () => props.onEdit() }]} />
          </void-toolbar>
        </Show>
      </void-page-head>
      <div class="cmb-pr-facts">
        <div class="cmb-inline cmb-wrap">
          <PullState status={props.pr.status} />
          <Show when={!props.compact} fallback={<strong>{props.pr.author?.username}</strong>}>
            <span>
              <strong>{props.pr.author?.username}</strong> wants to merge <code>{props.pr.source_branch}</code> into{' '}
              <code>{props.pr.target_branch}</code>
            </span>
            <span class="cmb-muted">
              opened <Time iso={props.pr.created_at} />
            </span>
            <Show when={props.pr.status === 'merged'}>
              <span class="cmb-muted">
                · merged by {props.pr.merged_by?.username ?? 'unknown'} <Time iso={props.pr.merged_at} />
                {props.pr.merge_method ? ` (${props.pr.merge_method})` : ''}
              </span>
            </Show>
          </Show>
        </div>
        <Show when={!props.compact}>
          <div class="cmb-inline cmb-wrap cmb-shas">
            <Sha sha={props.pr.base_sha} label="base" />
            <Sha sha={props.pr.head_sha} label="head" />
            <Sha sha={props.pr.merge_base_sha} label="merge base" />
          </div>
        </Show>
      </div>
      <Show when={props.pr.status === 'open' && props.actions?.blocked()}>
        {(why) => (
          <void-alert color="warning">
            <void-alert-description>{why()}</void-alert-description>
          </void-alert>
        )}
      </Show>
    </header>
  );
}

function Overview(props: { repo: string; pr: PullRequest; reviews?: Review[]; reviewsError?: unknown; review?: ReviewModel }) {
  return (
    <void-stack gap="stack">
      <void-panel variant="bordered">
        <void-panel-header>
          <void-panel-title class="cmb-byline">
            {props.pr.author?.username} · <Time iso={props.pr.created_at} />
          </void-panel-title>
        </void-panel-header>
        <void-panel-body>
          <Show when={props.pr.body?.trim()} fallback={<p class="cmb-muted">No description provided.</p>}>
            <Markdown text={props.pr.body ?? ''} />
          </Show>
        </void-panel-body>
      </void-panel>
      <Show when={props.reviewsError}>
        <ErrorState error={props.reviewsError} />
      </Show>
      <Show when={props.reviews}>
        {(list) => (
          <Show when={list().length} fallback={<p class="cmb-muted">No reviews yet.</p>}>
            <ol class="cmb-timeline" aria-label="Reviews">
              <For each={list()}>
                {(r) => (
                  <li>
                    <void-panel variant="bordered">
                      <void-panel-header>
                        <void-panel-title class="cmb-byline">
                          <strong>{r.author?.username}</strong>{' '}
                          <void-state color={r.state === 'approved' ? 'success' : r.state === 'changes_requested' ? 'warning' : 'default'}>
                            {stateLabel(r.state)}
                          </void-state>{' '}
                          <span class="cmb-muted">
                            <Time iso={r.created_at} />
                          </span>
                        </void-panel-title>
                      </void-panel-header>
                      <void-panel-body>
                        <Show when={r.body?.trim()}>
                          <Markdown text={r.body ?? ''} compact />
                        </Show>
                        <Show when={r.comments?.length}>
                          <ul class="cmb-review-comments">
                            <For each={r.comments ?? []}>
                              {(c) => (
                                <li>
                                  <Link
                                    to={{ kind: 'pull', repo: props.repo, number: props.pr.number }}
                                    query={{ tab: 'files', file: c.path, side: c.side, line: String(c.line) }}
                                  >
                                    <code>
                                      {c.path}:{c.line}
                                    </code>{' '}
                                    <span class="cmb-muted">({c.side === 'left' ? 'old' : 'new'})</span>
                                  </Link>
                                  <Markdown text={c.body} compact />
                                </li>
                              )}
                            </For>
                          </ul>
                        </Show>
                      </void-panel-body>
                    </void-panel>
                  </li>
                )}
              </For>
            </ol>
          </Show>
        )}
      </Show>
      <Show when={props.review}>{(review) => <ReviewForm review={review()} label="Submit review" />}</Show>
    </void-stack>
  );
}
