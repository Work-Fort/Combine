// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readForgePR, type Wire } from '../lib/answers';
import { viewedKey } from '../lib/diff';
import { createDiffView } from '../lib/diff-view';
import { eventValue, listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { createGet } from '../lib/resource';
import { createSessionViewed } from '../lib/review-state';
import { pullTab, UPSTREAM_PULL_TABS } from '../lib/routes';
import type { DiffFile, ForgePR, StructuredDiff } from '../types';
import { BottomBar, createPullActions, MergeBar, OverflowMenu, pullMenu } from './action-bar';
import { ChecksPanel, createChecks } from './checks';
import { Breadcrumbs, describeError, ErrorState, LoadingRows, PullState, Sha, TabCount, Time } from './common';
import { DiffViewer, wrapAction } from './diff-viewer';
import { Markdown } from './markdown';
import { EditPullDialog, type PullChanges } from './pull-dialogs';
import { createReview, FinishReview, FinishReviewButton, ReviewForm, Submitted } from './review';

const MERGE_METHODS = [
  { value: 'squash', label: 'Squash and merge' },
  { value: 'merge', label: 'Create a merge commit' },
  { value: 'rebase', label: 'Rebase and merge' },
] as const;

const VERDICTS = [
  { value: 'APPROVE', label: 'Approve' },
  { value: 'REQUEST_CHANGES', label: 'Request changes' },
  { value: 'COMMENT', label: 'Comment' },
];

export function UpstreamPull(props: { repo: string; number: number }) {
  const nav = useNav();
  const base = () => `/repos/${repoPath(props.repo)}/upstream/prs/${props.number}`;
  const [pr, { refetch, mutate }] = createGet<ForgePR>(base, readForgePR);
  const [diff, { refetch: refetchDiff }] = createGet<StructuredDiff>(() => `${base()}/diff`);
  const loadFull = async (path: string): Promise<DiffFile | undefined> => {
    const d = await api.get<StructuredDiff>(`${base()}/diff${qs({ path, full: 'true' })}`);
    return d.files.find((f) => f.path === path || f.old_path === path);
  };
  const tab = createMemo(() => pullTab(UPSTREAM_PULL_TABS, nav.loc().query));
  const view = createDiffView(nav);
  const status = () => (pr()?.merged ? 'merged' : (pr()?.state ?? 'open'));
  const isOpen = () => status() === 'open';
  /** A phone has the buttons for a review and a merge at the end of the screen, below the code. */
  const buttonsBelow = () => isOpen() && compact();
  /** There the head is short too, so that the code starts near the top. */
  const compact = () => tab() === 'files' && view.phone();
  const checks = createChecks(
    () => props.repo,
    () => (tab() === 'checks' || isOpen() ? pr()?.head_sha : undefined),
  );

  const viewed = createSessionViewed(() => {
    const head = isOpen() ? diff()?.head_sha || pr()?.head_sha : undefined;
    return head && viewedKey(props.repo, props.number, head);
  });

  const [busy, setBusy] = createSignal(false);
  const [editing, setEditing] = createSignal(false);
  const [finishing, setFinishing] = createSignal(false);
  const [msg, setMsg] = createSignal<{ ok: boolean; text: string } | null>(null);

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setMsg(null);
    try {
      await fn();
      nav.pullsChanged();
    } catch (err) {
      setMsg({ ok: false, text: describeError(err).detail || 'Request failed.' });
    } finally {
      setBusy(false);
    }
  }

  const review = createReview({
    verdicts: VERDICTS,
    verdict: 'COMMENT',
    // Inline comments on upstream pull requests are made on the forge.
    comments: () => 0,
    complete: (verdict, body) => verdict === 'APPROVE' || body !== '',
    async send(verdict, body) {
      await api.post(`${base()}/review`, { event: verdict, body, head_sha: pr()?.head_sha });
      void refetch();
    },
    texts: {
      summary: 'Upstream review body',
      verdict: 'Upstream review verdict',
      placeholder: 'Review summary (required for comments and change requests)',
      submitted: 'Review submitted upstream.',
    },
  });
  const actions = createPullActions({
    methodLabel: 'Upstream merge method',
    mergeLabel: 'Merge on upstream',
    closeLabel: 'Close pull request on upstream',
    methods: () => MERGE_METHODS,
    blocked: () =>
      pr()?.draft
        ? 'This pull request is still a draft.'
        : pr()?.mergeable === false
          ? 'Merge conflicts must be resolved before merging.'
          : undefined,
    failedChecks: () => checks[0]()?.summary.failed ?? 0,
    busy,
    merge: (method) =>
      run(async () => {
        const res = await api.post<{ merged?: boolean; message?: string; sha?: string }>(`${base()}/merge`, {
          head_sha: pr()?.head_sha,
          merge_method: method,
        });
        setMsg({ ok: !!res.merged, text: res.message || (res.merged ? 'Merged.' : 'Not merged.') });
        if (res.merged) mutate((cur) => cur && { ...cur, merged: true, state: 'closed', merge_sha: res.sha });
      }),
    close: () =>
      run(async () => {
        const next = readForgePR(await api.post<Wire<ForgePR>>(`${base()}/close`, {}));
        mutate(next);
        setMsg({ ok: true, text: 'Closed upstream.' });
      }),
    edit: () => setEditing(true),
  });
  /** Between a phone and a wide screen the bar of the diff has no room for this. */
  const viewMenu = () => (tab() === 'files' && !view.wide() && !view.phone() ? [wrapAction(view)] : []);

  const save = async (changes: PullChanges) => {
    const next = readForgePR(await api.patch<Wire<ForgePR>>(base(), changes));
    mutate(next);
    if (changes.base) void refetchDiff();
  };

  /** What came of the last action. */
  const result = () => (
    <Show when={msg()}>
      {(m) => (
        <void-alert color={m().ok ? 'success' : 'error'}>
          <void-alert-description>{m().text}</void-alert-description>
        </void-alert>
      )}
    </Show>
  );

  return (
    <void-page width="full" class="cmb-pull">
      <Breadcrumbs repo={props.repo} current={`Upstream pull request #${props.number}`} />
      <Show when={pr.loading && !pr()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={pr.error}>
        <ErrorState error={pr.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={pr()}>
        {(p) => (
          <>
            <header class="cmb-pr-header">
              <void-page-head flush>
                <h1>{p().title}</h1>
                <Show when={isOpen() && !buttonsBelow()}>
                  <MergeBar actions={actions} wide={view.wide()} menu={viewMenu()} />
                </Show>
                <Show when={!isOpen()}>
                  <void-toolbar>
                    <OverflowMenu actions={[...viewMenu(), { value: 'edit', label: 'Edit details', disabled: busy(), onSelect: () => setEditing(true) }]} />
                  </void-toolbar>
                </Show>
              </void-page-head>
              <div class="cmb-pr-facts">
                <div class="cmb-inline cmb-wrap">
                  <PullState status={status()} draft={p().draft && status() === 'open'} />
                  <Show when={!compact()} fallback={<strong>{p().author}</strong>}>
                    <span>
                      <strong>{p().author}</strong> wants to merge <code>{p().head_repo ? `${p().head_repo}:` : ''}{p().source_branch}</code> into{' '}
                      <code>{p().target_branch}</code>
                    </span>
                    <Show when={p().created_at}>
                      <span class="cmb-muted">
                        opened <Time iso={p().created_at} />
                      </span>
                    </Show>
                  </Show>
                </div>
                <Show when={!compact()}>
                  <div class="cmb-inline cmb-wrap cmb-shas">
                    <Sha sha={p().base_sha} label="base" />
                    <Sha sha={p().head_sha} label="head" />
                    <Sha sha={p().merge_sha} label="merge" />
                    <a href={p().url} target="_blank" rel="noopener">
                      View on forge ↗
                    </a>
                  </div>
                </Show>
              </div>
              <Show when={isOpen() && !buttonsBelow() && actions.blocked()}>
                {(why) => (
                  <void-alert color="warning">
                    <void-alert-description>{why()}</void-alert-description>
                  </void-alert>
                )}
              </Show>
              <Show when={!buttonsBelow()}>{result()}</Show>
            </header>
            <EditPullDialog
              open={editing()}
              title={p().title}
              body={p().body}
              base={isOpen() ? p().target_branch : undefined}
              onSave={save}
              onClose={() => setEditing(false)}
            />
            <void-tabs value={tab()} ref={listen('void-change', (e: Event) => nav.setQuery({ tab: eventValue(e), file: null, side: null, line: null }))}>
              <void-tabs-list>
                <void-tabs-trigger value="overview">Overview</void-tabs-trigger>
                <void-tabs-trigger value="files">
                  Files changed
                  <TabCount value={diff() && (diff()!.total_files || diff()!.files.length)} />
                </void-tabs-trigger>
                <void-tabs-trigger value="checks">Checks</void-tabs-trigger>
              </void-tabs-list>
              <void-tabs-content value="overview">
                <Show when={tab() === 'overview'}>
                  <void-stack gap="inside">
                    <void-panel variant="bordered">
                      <void-panel-body>
                        <Show when={p().body?.trim()} fallback={<p class="cmb-muted">No description provided.</p>}>
                          <Markdown text={p().body ?? ''} />
                        </Show>
                      </void-panel-body>
                    </void-panel>
                    <p class="cmb-muted cmb-small">Inline review comments on upstream pull requests are made on the forge.</p>
                    <Show when={isOpen()}>
                      <ReviewForm review={review} label="Review upstream" />
                    </Show>
                  </void-stack>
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
                        headRef={d().head_sha || undefined}
                        baseRef={d().base_sha}
                        loadFull={loadFull}
                        viewed={viewed()}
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
                  <ChecksPanel repo={props.repo} sha={p().head_sha} branch={ownBranch(p())} source={checks} />
                </Show>
              </void-tabs-content>
            </void-tabs>
            <Show when={buttonsBelow()}>
              <BottomBar
                actions={actions}
                result={
                  <Show when={msg()} fallback={<Submitted review={review} />}>
                    {result()}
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

/** The source branch, unless it is in a fork: workflows run on branches of the upstream itself. */
function ownBranch(pr: ForgePR): string | undefined {
  return pr.head_repo && pr.url.toLowerCase().includes(`/${pr.head_repo.toLowerCase()}/`) ? pr.source_branch : undefined;
}
