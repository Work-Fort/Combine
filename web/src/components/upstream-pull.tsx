// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readForgePR, type Wire } from '../lib/answers';
import { eventValue, listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { createGet } from '../lib/resource';
import type { DiffFile, ForgePR, StructuredDiff } from '../types';
import { MergeBar, OverflowMenu } from './action-bar';
import { ChecksPanel } from './checks';
import { Breadcrumbs, describeError, ErrorState, LoadingRows, PullState, Sha, SUBMIT_KEYS, TabCount, Time } from './common';
import { DiffViewer } from './diff-viewer';
import { EditPullDialog, type PullChanges } from './pull-dialogs';

const MERGE_METHODS = [
  { value: 'squash', label: 'Squash and merge' },
  { value: 'merge', label: 'Create a merge commit' },
  { value: 'rebase', label: 'Rebase and merge' },
] as const;

const TABS = ['overview', 'files', 'checks'] as const;

export function UpstreamPull(props: { repo: string; number: number }) {
  const nav = useNav();
  const base = () => `/repos/${repoPath(props.repo)}/upstream/prs/${props.number}`;
  const [pr, { refetch, mutate }] = createGet<ForgePR>(base, readForgePR);
  const [diff, { refetch: refetchDiff }] = createGet<StructuredDiff>(() => `${base()}/diff`);
  const loadFull = async (path: string): Promise<DiffFile | undefined> => {
    const d = await api.get<StructuredDiff>(`${base()}/diff${qs({ path, full: 'true' })}`);
    return d.files.find((f) => f.path === path || f.old_path === path);
  };
  const tab = createMemo(() => {
    const q = nav.loc().query;
    if (q.tab && (TABS as readonly string[]).includes(q.tab)) return q.tab;
    return q.file ? 'files' : 'overview';
  });
  const status = () => (pr()?.merged ? 'merged' : (pr()?.state ?? 'open'));

  return (
    <void-page width="full">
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
              <void-page-head>
                <span data-void-type="label">Upstream pull request #{p().number}</span>
                <h1>{p().title}</h1>
                <void-actions>
                  <a href={p().url} target="_blank" rel="noopener">
                    View on forge ↗
                  </a>
                </void-actions>
              </void-page-head>
              <div class="cmb-inline cmb-wrap">
                <PullState status={status()} draft={p().draft && status() === 'open'} />
                <span>
                  <strong>{p().author}</strong> wants to merge <code>{p().head_repo ? `${p().head_repo}:` : ''}{p().source_branch}</code> into{' '}
                  <code>{p().target_branch}</code>
                </span>
                <Show when={p().created_at}>
                  <span class="cmb-muted">
                    opened <Time iso={p().created_at} />
                  </span>
                </Show>
              </div>
              <div class="cmb-inline cmb-wrap cmb-small">
                <Sha sha={p().base_sha} label="base" />
                <Sha sha={p().head_sha} label="head" />
                <Sha sha={p().merge_sha} label="merge" />
              </div>
              <UpstreamActions
                base={base()}
                pr={p()}
                open={status() === 'open'}
                onChange={(next) => mutate(next)}
                onReviewed={() => void refetch()}
                onRetargeted={() => void refetchDiff()}
              />
            </header>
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
                          <div class="cmb-prose">{p().body}</div>
                        </Show>
                      </void-panel-body>
                    </void-panel>
                    <p class="cmb-muted cmb-small">Inline review comments on upstream pull requests are made on the forge.</p>
                  </void-stack>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="files">
                <Show when={tab() === 'files'}>
                  <Show when={diff.error}>
                    <ErrorState error={diff.error} onRetry={() => void refetchDiff()} />
                  </Show>
                  <Show when={diff()} fallback={<Show when={!diff.error}><LoadingRows rows={6} /></Show>}>
                    {(d) => <DiffViewer diff={d()} repo={props.repo} headRef={d().head_sha || undefined} baseRef={d().base_sha} loadFull={loadFull} />}
                  </Show>
                </Show>
              </void-tabs-content>
              <void-tabs-content value="checks">
                <Show when={tab() === 'checks'}>
                  <ChecksPanel repo={props.repo} sha={p().head_sha} branch={ownBranch(p())} />
                </Show>
              </void-tabs-content>
            </void-tabs>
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

function UpstreamActions(props: {
  base: string;
  pr: ForgePR;
  open: boolean;
  onChange: (pr: ForgePR) => void;
  onReviewed: () => void;
  onRetargeted: () => void;
}) {
  const [event, setEvent] = createSignal('COMMENT');
  const [body, setBody] = createSignal('');
  const [method, setMethod] = createSignal('squash');
  const [busy, setBusy] = createSignal(false);
  const [editing, setEditing] = createSignal(false);
  const [msg, setMsg] = createSignal<{ ok: boolean; text: string } | null>(null);
  let textarea: (HTMLElement & { value: string }) | undefined;

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setMsg(null);
    try {
      await fn();
    } catch (err) {
      setMsg({ ok: false, text: describeError(err).detail || 'Request failed.' });
    } finally {
      setBusy(false);
    }
  }

  const review = () =>
    run(async () => {
      await api.post(`${props.base}/review`, { event: event(), body: body().trim(), head_sha: props.pr.head_sha });
      setBody('');
      if (textarea) textarea.value = '';
      setMsg({ ok: true, text: 'Review submitted upstream.' });
      props.onReviewed();
    });
  const canReview = () => !busy() && (event() === 'APPROVE' || body().trim() !== '');
  const merge = () =>
    run(async () => {
      const res = await api.post<{ merged?: boolean; message?: string; sha?: string }>(`${props.base}/merge`, {
        head_sha: props.pr.head_sha,
        merge_method: method(),
      });
      setMsg({ ok: !!res.merged, text: res.message || (res.merged ? 'Merged.' : 'Not merged.') });
      if (res.merged) props.onChange({ ...props.pr, merged: true, state: 'closed', merge_sha: res.sha });
    });
  const close = () =>
    run(async () => {
      props.onChange(readForgePR(await api.post<Wire<ForgePR>>(`${props.base}/close`, {})));
      setMsg({ ok: true, text: 'Closed upstream.' });
    });

  const save = async (changes: PullChanges) => {
    props.onChange(readForgePR(await api.patch<Wire<ForgePR>>(props.base, changes)));
    if (changes.base) props.onRetargeted();
  };

  return (
    <void-stack gap="inside">
      <Show when={msg()}>
        <void-alert color={msg()!.ok ? 'success' : 'error'}>
          <void-alert-description>{msg()!.text}</void-alert-description>
        </void-alert>
      </Show>
      <Show when={props.open}>
        <void-panel variant="bordered" aria-label="Review upstream">
          <void-panel-body>
            <void-compose-input
              aria-label="Upstream review body"
              placeholder="Review summary (required for comments and change requests)"
              rows={1}
              max-rows={8}
              allow-empty={event() === 'APPROVE'}
              sending={busy()}
              prop:keys={SUBMIT_KEYS}
              ref={[
                (el: HTMLElement) => (textarea = el as HTMLElement & { value: string }),
                listen('void-input', (e: Event) => setBody(eventValue(e))),
                listen('void-submit', (e: Event) => {
                  e.preventDefault();
                  if (canReview()) void review();
                }),
              ]}
            >
              <void-compose-input-actions>
                <void-select size="sm">
                  <select aria-label="Upstream review verdict" value={event()} onChange={(e) => setEvent(e.currentTarget.value)}>
                    <option value="COMMENT">Comment</option>
                    <option value="APPROVE">Approve</option>
                    <option value="REQUEST_CHANGES">Request changes</option>
                  </select>
                </void-select>
                <void-button variant="filled" size="sm" type="submit" disabled={!canReview()}>
                  Submit review
                </void-button>
              </void-compose-input-actions>
            </void-compose-input>
          </void-panel-body>
        </void-panel>
        <MergeBar
          methodLabel="Upstream merge method"
          methods={MERGE_METHODS}
          method={method()}
          onMethod={setMethod}
          mergeLabel="Merge on upstream"
          mergeDisabled={props.pr.mergeable === false || props.pr.draft}
          closeLabel="Close pull request on upstream"
          onEdit={() => setEditing(true)}
          busy={busy()}
          onMerge={merge}
          onClose={close}
        />
      </Show>
      <Show when={!props.open}>
        <void-toolbar>
          <void-spacer />
          <OverflowMenu actions={[{ value: 'edit', label: 'Edit details', disabled: busy(), onSelect: () => setEditing(true) }]} />
        </void-toolbar>
      </Show>
      <EditPullDialog
        open={editing()}
        title={props.pr.title}
        body={props.pr.body}
        base={props.open ? props.pr.target_branch : undefined}
        onSave={save}
        onClose={() => setEditing(false)}
      />
    </void-stack>
  );
}
