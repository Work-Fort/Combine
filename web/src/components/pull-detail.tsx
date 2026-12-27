// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, For, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readPullRequest, type Wire } from '../lib/answers';
import { viewedKey } from '../lib/diff';
import { eventValue, listen } from '../lib/events';
import { firstLine, plural } from '../lib/format';
import { useNav } from '../lib/nav';
import { createGet } from '../lib/resource';
import type { Commit, DiffFile, PullRequest, Repo, Review, ReviewState, StructuredDiff } from '../types';
import { ChecksPanel } from './checks';
import { Breadcrumbs, describeError, EmptyState, ErrorState, Link, LoadingRows, PullStatusBadge, Sha, SUBMIT_KEYS, Time } from './common';
import { DiffViewer, type Draft, type ReviewHooks, type ThreadComment } from './diff-viewer';

const TABS = ['overview', 'commits', 'files', 'checks'] as const;
type Tab = (typeof TABS)[number];

const REVIEW_LABEL: Record<ReviewState, string> = {
  approved: 'approved',
  changes_requested: 'requested changes',
  commented: 'commented',
};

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

  const tab = createMemo<Tab>(() => {
    const q = nav.loc().query;
    if (q.tab && (TABS as readonly string[]).includes(q.tab)) return q.tab as Tab;
    return q.file ? 'files' : 'overview';
  });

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

  const review: ReviewHooks = {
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

  const loadFull = async (path: string): Promise<DiffFile | undefined> => {
    const d = await api.get<StructuredDiff>(`${base()}/diff${qs({ format: 'json', path, full: 'true' })}`);
    return d.files.find((f) => f.path === path || f.old_path === path);
  };

  return (
    <void-page width="full">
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
              repo={props.repo}
              pr={p()}
              repoInfo={repo()}
              base={base()}
              onChange={(next) => {
                setPR(next);
                void refetchDiff();
              }}
            />
            <void-tabs value={tab()} ref={listen('void-change', (e: Event) => nav.setQuery({ tab: eventValue(e), file: null, side: null, line: null }))}>
              <void-tabs-list>
                <void-tabs-trigger value="overview">Overview</void-tabs-trigger>
                <void-tabs-trigger value="commits">Commits{commits() ? ` (${commits()!.length})` : ''}</void-tabs-trigger>
                <void-tabs-trigger value="files">
                  Files changed{diff() ? ` (${diff()!.total_files || diff()!.files.length})` : ''}
                </void-tabs-trigger>
                <void-tabs-trigger value="checks">Checks</void-tabs-trigger>
              </void-tabs-list>
              <void-tabs-content value="overview">
                <Show when={tab() === 'overview'}>
                  <Overview repo={props.repo} pr={p()} reviews={reviews()} reviewsError={reviews.error} />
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
                  <Show when={diff()} fallback={<Show when={!diff.error}><LoadingRows rows={6} /></Show>}>
                    {(d) => (
                      <DiffViewer
                        diff={d()}
                        repo={props.repo}
                        headRef={d().head_sha || p().head_sha}
                        baseRef={d().base_sha || p().base_sha}
                        loadFull={loadFull}
                        review={review}
                        viewedKey={viewedKey(props.repo, props.number, d().head_sha || p().head_sha || '')}
                      />
                    )}
                  </Show>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="checks">
                <Show when={tab() === 'checks'}>
                  <ChecksPanel repo={props.repo} sha={p().head_sha} />
                </Show>
              </void-tabs-content>
            </void-tabs>
            <Show when={tab() === 'files' || tab() === 'overview'}>
              <ReviewBar
                base={base()}
                drafts={drafts()}
                onSubmitted={() => {
                  updateDrafts([]);
                  void refetchReviews();
                }}
              />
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

function PullHeader(props: { repo: string; pr: PullRequest; repoInfo?: Repo; base: string; onChange: (pr: PullRequest) => void }) {
  const methods = createMemo(() => {
    const r = props.repoInfo;
    const on = MERGE_METHODS.filter((m) =>
      m.value === 'merge' ? (r?.allow_merge_commit ?? true) : m.value === 'squash' ? (r?.allow_squash_merge ?? true) : (r?.allow_rebase_merge ?? true),
    );
    return on.length ? on : MERGE_METHODS;
  });
  const [method, setMethod] = createSignal('');
  const [confirming, setConfirming] = createSignal(false);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>(null);
  const chosen = () => method() || methods()[0].value;

  async function merge() {
    setBusy(true);
    setError(null);
    try {
      const next = readPullRequest(await api.post<Wire<PullRequest>>(`${props.base}/merge`, {
        merge_method: chosen(),
        // The commit that is shown, so that a later push isn't merged unseen.
        expected_head_sha: props.pr.head_sha || undefined,
      }));
      setConfirming(false);
      props.onChange(next);
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  async function setStatus(status: 'open' | 'closed') {
    setBusy(true);
    setError(null);
    try {
      props.onChange(readPullRequest(await api.patch<Wire<PullRequest>>(props.base, { status })));
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <header class="cmb-pr-header">
      <void-page-head>
        <span data-void-type="label">Pull request #{props.pr.number}</span>
        <h1>{props.pr.title}</h1>
      </void-page-head>
      <div class="cmb-inline cmb-wrap">
        <PullStatusBadge status={props.pr.status} />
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
      </div>
      <div class="cmb-inline cmb-wrap cmb-small">
        <Sha sha={props.pr.base_sha} label="base" />
        <Sha sha={props.pr.head_sha} label="head" />
        <Sha sha={props.pr.merge_base_sha} label="merge base" />
      </div>
      <Show when={error()}>
        <ErrorState error={error()} />
      </Show>
      <Show when={props.pr.status === 'open'}>
        <void-toolbar class="cmb-merge">
          <Show when={props.pr.mergeable === false}>
            <void-badge color="warning">Conflicts — cannot merge automatically</void-badge>
          </Show>
          <void-select size="sm">
            <select aria-label="Merge method" value={chosen()} onChange={(e) => setMethod(e.currentTarget.value)}>
              <For each={methods()}>{(m) => <option value={m.value}>{m.label}</option>}</For>
            </select>
          </void-select>
          <Show
            when={confirming()}
            fallback={
              <void-button variant="filled" color="success" disabled={busy() || props.pr.mergeable === false} onClick={() => setConfirming(true)}>
                Merge pull request
              </void-button>
            }
          >
            <void-button variant="filled" color="success" disabled={busy()} onClick={() => void merge()}>
              {busy() ? 'Merging…' : `Confirm ${chosen()}`}
            </void-button>
            <void-button variant="ghost" onClick={() => setConfirming(false)}>
              Cancel
            </void-button>
          </Show>
          <void-spacer />
          <void-button variant="outline" color="error" disabled={busy()} onClick={() => void setStatus('closed')}>
            Close
          </void-button>
        </void-toolbar>
      </Show>
      <Show when={props.pr.status === 'closed'}>
        <void-toolbar>
          <void-button variant="outline" disabled={busy()} onClick={() => void setStatus('open')}>
            Reopen
          </void-button>
        </void-toolbar>
      </Show>
    </header>
  );
}

function Overview(props: { repo: string; pr: PullRequest; reviews?: Review[]; reviewsError?: unknown }) {
  return (
    <void-stack gap="group">
      <void-panel variant="bordered">
        <void-panel-header>
          <void-panel-title>
            {props.pr.author?.username} · <Time iso={props.pr.created_at} />
          </void-panel-title>
        </void-panel-header>
        <void-panel-body>
          <Show when={props.pr.body?.trim()} fallback={<p class="cmb-muted">No description provided.</p>}>
            <div class="cmb-prose">{props.pr.body}</div>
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
                        <void-panel-title>
                          <strong>{r.author?.username}</strong> {REVIEW_LABEL[r.state] ?? r.state}{' '}
                          <void-badge size="sm" color={r.state === 'approved' ? 'success' : r.state === 'changes_requested' ? 'warning' : 'default'}>
                            {r.state.replace('_', ' ')}
                          </void-badge>{' '}
                          <span class="cmb-muted">
                            <Time iso={r.created_at} />
                          </span>
                        </void-panel-title>
                      </void-panel-header>
                      <void-panel-body>
                        <Show when={r.body?.trim()}>
                          <div class="cmb-prose">{r.body}</div>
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
                                  <div class="cmb-comment-body">{c.body}</div>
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
    </void-stack>
  );
}

function ReviewBar(props: { base: string; drafts: Draft[]; onSubmitted: () => void }) {
  const [body, setBody] = createSignal('');
  const [state, setState] = createSignal<ReviewState>('commented');
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [done, setDone] = createSignal(false);
  let textarea: (HTMLElement & { value: string }) | undefined;

  async function submit() {
    setBusy(true);
    setError(null);
    setDone(false);
    try {
      await api.post(`${props.base}/reviews`, {
        state: state(),
        body: body().trim() || undefined,
        comments: props.drafts.map((d) => ({ path: d.path, side: d.side, line: d.line, body: d.body })),
      });
      setBody('');
      if (textarea) textarea.value = '';
      setDone(true);
      props.onSubmitted();
    } catch (err) {
      setError(describeError(err).detail || 'Could not submit the review.');
    } finally {
      setBusy(false);
    }
  }

  const canSubmit = () => !busy() && (state() !== 'commented' || body().trim() !== '' || props.drafts.length > 0);

  return (
    <void-panel variant="elevated" class="cmb-review-bar" aria-label="Submit review">
      <void-panel-body>
        <void-compose-input
          aria-label="Review summary"
          placeholder="Leave a review summary (optional)"
          rows={1}
          max-rows={8}
          allow-empty={canSubmit()}
          sending={busy()}
          prop:keys={SUBMIT_KEYS}
          ref={[
            (el: HTMLElement) => (textarea = el as HTMLElement & { value: string }),
            listen('void-input', (e: Event) => setBody(eventValue(e))),
            listen('void-submit', (e: Event) => {
              e.preventDefault();
              if (canSubmit()) void submit();
            }),
          ]}
        >
          <void-compose-input-actions>
            <void-select size="sm">
              <select aria-label="Review verdict" value={state()} onChange={(e) => setState(e.currentTarget.value as ReviewState)}>
                <option value="commented">Comment</option>
                <option value="approved">Approve</option>
                <option value="changes_requested">Request changes</option>
              </select>
            </void-select>
            <void-button variant="filled" size="sm" type="submit" disabled={!canSubmit()}>
              {busy() ? 'Submitting…' : 'Submit review'}
              <Show when={props.drafts.length}>
                {' '}
                <void-badge size="sm" color="caution">
                  {plural(props.drafts.length, 'comment')}
                </void-badge>
              </Show>
            </void-button>
          </void-compose-input-actions>
        </void-compose-input>
        <Show when={error()}>
          <void-alert color="error">
            <void-alert-description>{error()}</void-alert-description>
          </void-alert>
        </Show>
        <Show when={done() && !error()}>
          <void-alert color="success">
            <void-alert-description>Review submitted.</void-alert-description>
          </void-alert>
        </Show>
      </void-panel-body>
    </void-panel>
  );
}
