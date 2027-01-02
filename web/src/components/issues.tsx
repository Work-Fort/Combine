// SPDX-License-Identifier: Apache-2.0
// Issues of a repository, and of its upstream forge.
import { createMemo, createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { api, apiURL, qs, repoPath } from '../client';
import {
  readForgeIssue,
  readForgeIssueComment,
  readForgeIssueList,
  readIssue,
  readIssueComment,
  readIssueComments,
  readIssues,
  type Wire,
} from '../lib/answers';
import { eventValue, listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { createGet, createResource } from '../lib/resource';
import type { Route } from '../lib/routes';
import type { ForgeIssue, ForgeIssueComment, ForgeIssueList, Issue, IssueComment, Repo } from '../types';
import { OverflowMenu } from './action-bar';
import { Breadcrumbs, EmptyState, ErrorState, Link, LoadingRows, Pagination, PullState, SUBMIT_KEYS, Time } from './common';
import { FormDialog, TextAreaField, TextField } from './form-dialog';
import { Markdown } from './markdown';

type Filter = 'open' | 'closed';

const PAGE_SIZE = 50;

const emptyTitle = (filter: Filter) => (filter === 'closed' ? 'No closed issues' : 'No open issues');

/** The issues of a repository. Those in progress are open too, though the API lists them apart. */
function createIssues(repo: () => string, filter: () => Filter, ready = () => true) {
  const path = (status: string) => `/repos/${repoPath(repo())}/issues${qs({ status })}`;
  return createResource(
    () => ready() && (filter() === 'closed' ? [path('closed')] : [path('open'), path('in_progress')]),
    async (paths: string[]) => {
      const lists = await Promise.all(paths.map(async (p) => readIssues((await api.get<Wire<Issue>[] | null>(p)) ?? [])));
      return lists.flat().sort((a, b) => b.number - a.number);
    },
    (paths) => paths.map(apiURL).join(' '),
  );
}

function IssueRow(props: { to: Route; number: number; title: string; status: string; author: string; updated: string }) {
  return (
    <void-row>
      <void-row-text>
        <Link to={props.to}>
          <span class="cmb-muted">#{props.number}</span> {props.title}
        </Link>
        <span class="cmb-muted cmb-small">
          {props.author} · <Time iso={props.updated} />
        </span>
      </void-row-text>
      <PullState status={props.status} />
    </void-row>
  );
}

function IssueRows(props: { repo: string; issues: Issue[] }) {
  return (
    <void-rows>
      <For each={props.issues}>
        {(i) => (
          <IssueRow
            to={{ kind: 'issue', repo: props.repo, number: i.number }}
            number={i.number}
            title={i.title}
            status={i.status}
            author={i.author.username}
            updated={i.updated_at}
          />
        )}
      </For>
    </void-rows>
  );
}

const upstreamIssuesPath = (repo: string, filter: Filter, cursor?: string) =>
  `/repos/${repoPath(repo)}/upstream/issues${qs({ state: filter, limit: PAGE_SIZE, cursor })}`;

/** How many issues are open, here and upstream; undefined while that isn't known, and `50+` if upstream has more than a page. Asks once `ready`. */
export function createIssueCount(repo: () => string, upstream: () => boolean | undefined, ready: () => boolean): () => number | string | undefined {
  const [own] = createIssues(repo, () => 'open', ready);
  const [theirs] = createGet<ForgeIssueList>(() => (ready() && upstream() ? upstreamIssuesPath(repo(), 'open') : null), readForgeIssueList);
  return () => {
    const list = theirs();
    if (upstream() && list?.next_cursor) return `${PAGE_SIZE}+`;
    if (!own() || upstream() === undefined || (upstream() && !list)) return undefined;
    return own()!.length + (upstream() ? list!.issues.length : 0);
  };
}

export function IssuesPage(props: { repo: string }) {
  const [repo] = createGet<Repo>(() => `/repos/${repoPath(props.repo)}`);
  const [creating, setCreating] = createSignal(false);
  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current="Issues" />
      <void-page-head>
        <span data-void-type="label">{props.repo}</span>
        <h1>Issues</h1>
        <void-actions>
          <void-button variant="filled" onClick={() => setCreating(true)}>
            New issue
          </void-button>
        </void-actions>
      </void-page-head>
      <NewIssueDialog repo={props.repo} open={creating()} onClose={() => setCreating(false)} />
      <IssueLists repo={props.repo} upstream={!!repo()?.upstream_url} />
    </void-page>
  );
}

/** The issues as a tab of the repository's page. */
export function IssuesTab(props: { repo: string; upstream: boolean }) {
  const [creating, setCreating] = createSignal(false);
  return (
    <void-stack>
      <NewIssueDialog repo={props.repo} open={creating()} onClose={() => setCreating(false)} />
      <IssueLists repo={props.repo} upstream={props.upstream} create={() => setCreating(true)} />
    </void-stack>
  );
}

function NewIssueDialog(props: { repo: string; open: boolean; onClose: () => void }) {
  const nav = useNav();
  return (
    <IssueDialog
      heading="Create an issue"
      submitLabel="Create issue"
      open={props.open}
      title=""
      body=""
      onSave={async (d) => {
        const created = readIssue(await api.post<Wire<Issue>>(`/repos/${repoPath(props.repo)}/issues`, d));
        return () => nav.go({ kind: 'issue', repo: props.repo, number: created.number });
      }}
      onClose={props.onClose}
    />
  );
}

/** The filter and the lists it is for; `create` adds a button at the end of the filter's line. */
function IssueLists(props: { repo: string; upstream: boolean; create?: () => void }) {
  const nav = useNav();
  const filter = (): Filter => (nav.loc().query.status === 'closed' ? 'closed' : 'open');
  const page = () => Math.max(1, Math.trunc(Number(nav.loc().query.page)) || 1);
  const [issues, { refetch }] = createIssues(() => props.repo, filter);

  return (
    <>
      <void-toolbar>
        <void-segmented-control
          aria-label="Status"
          size="sm"
          value={filter()}
          ref={listen('void-change', (e: Event) => nav.setQuery({ status: eventValue(e) === 'closed' ? 'closed' : null, page: null }))}
        >
          <void-segmented-control-item value="open">Open</void-segmented-control-item>
          <void-segmented-control-item value="closed">Closed</void-segmented-control-item>
        </void-segmented-control>
        <Show when={props.create}>
          <void-spacer />
          <void-button variant="filled" onClick={() => props.create!()}>
            New issue
          </void-button>
        </Show>
      </void-toolbar>
      <void-section aria-label="Issues">
        <Show when={issues.loading && !issues()}>
          <LoadingRows />
        </Show>
        <Show when={issues.error}>
          <ErrorState error={issues.error} onRetry={() => void refetch()} />
        </Show>
        <Show when={issues()}>
          {(list) => (
            <Show when={list().length} fallback={<EmptyState title={emptyTitle(filter())} />}>
              <IssueRows repo={props.repo} issues={list().slice((page() - 1) * PAGE_SIZE, page() * PAGE_SIZE)} />
              <Show when={list().length > PAGE_SIZE}>
                <Pagination
                  total={list().length}
                  pageSize={PAGE_SIZE}
                  page={page()}
                  onChange={(n) => nav.setQuery({ page: n > 1 ? String(n) : null })}
                />
              </Show>
            </Show>
          )}
        </Show>
      </void-section>
      <Show when={props.upstream}>
        {/* A new list per filter, so that no page of the other one is left. */}
        <For each={[filter()]}>{(f) => <UpstreamIssues repo={props.repo} filter={f} />}</For>
      </Show>
    </>
  );
}

function UpstreamIssues(props: { repo: string; filter: Filter }) {
  const path = (cursor?: string) => upstreamIssuesPath(props.repo, props.filter, cursor);
  const [first, { refetch }] = createGet<ForgeIssueList>(() => path(), readForgeIssueList);
  const [more, setMore] = createSignal<ForgeIssueList | undefined>(undefined);
  const [loadingMore, setLoadingMore] = createSignal(false);
  const [moreError, setMoreError] = createSignal<unknown>(undefined);
  const issues = () => [...(first()?.issues ?? []), ...(more()?.issues ?? [])];
  const next = () => (more() ?? first())?.next_cursor ?? '';

  const loadMore = async () => {
    if (loadingMore()) return;
    setLoadingMore(true);
    setMoreError(undefined);
    const before = more()?.issues ?? [];
    try {
      const page = readForgeIssueList(await api.get<Wire<ForgeIssueList>>(path(next())));
      setMore({ issues: [...before, ...page.issues], next_cursor: page.next_cursor });
    } catch (err) {
      setMoreError(() => err);
    } finally {
      setLoadingMore(false);
    }
  };

  return (
    <void-section aria-label="Upstream issues">
      <void-section-head>
        <h2>Upstream issues</h2>
      </void-section-head>
      <Show when={first.loading && !first()}>
        <LoadingRows />
      </Show>
      <Show when={first.error}>
        <ErrorState error={first.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={first()}>
        <Show when={issues().length} fallback={<EmptyState title={emptyTitle(props.filter)} />}>
          <void-rows>
            <For each={issues()}>
              {(i) => (
                <IssueRow
                  to={{ kind: 'upstream-issue', repo: props.repo, number: i.number }}
                  number={i.number}
                  title={i.title}
                  status={i.state}
                  author={i.author}
                  updated={i.updated_at}
                />
              )}
            </For>
          </void-rows>
        </Show>
        <Show when={moreError()}>
          <ErrorState error={moreError()} />
        </Show>
        <Show when={next()}>
          <void-button size="sm" disabled={loadingMore()} onClick={() => void loadMore()}>
            Load more
          </void-button>
        </Show>
      </Show>
    </void-section>
  );
}

/** Creates or edits an issue. `onSave` may give what to do once the dialog is closed. */
function IssueDialog(props: {
  heading: string;
  submitLabel: string;
  open: boolean;
  title: string;
  body: string;
  onSave: (issue: { title: string; body: string }) => Promise<(() => void) | void>;
  onClose: () => void;
}) {
  const [edits, setEdits] = createSignal<{ title?: string; body?: string }>({});
  const title = () => edits().title ?? props.title;
  const body = () => edits().body ?? props.body;

  const close = () => {
    setEdits({});
    props.onClose();
  };
  const submit = async () => {
    const then = await props.onSave({ title: title().trim(), body: body() });
    close();
    then?.();
  };

  return (
    <FormDialog
      open={props.open}
      title={props.heading}
      submitLabel={props.submitLabel}
      submitDisabled={!title().trim()}
      onSubmit={submit}
      onClose={close}
    >
      <TextField label="Title" required value={title()} onInput={(v) => setEdits((d) => ({ ...d, title: v }))} />
      <TextAreaField label="Description" value={body()} onInput={(v) => setEdits((d) => ({ ...d, body: v }))} />
    </FormDialog>
  );
}

interface IssueView {
  number: number;
  title: string;
  body: string;
  status: string;
  author: string;
  labels: string[];
  created_at: string;
}

interface CommentView {
  id: number;
  author: string;
  body: string;
  created_at: string;
}

/** An issue with its comments. The actions throw, and what they throw is shown. */
function IssueBody(props: {
  issue: IssueView;
  comments?: CommentView[];
  commentsError?: unknown;
  /** Beside the title. */
  link?: JSX.Element;
  onSetOpen: (open: boolean) => Promise<void>;
  onComment: (body: string) => Promise<void>;
  onEdit?: () => void;
}) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>(undefined);
  const [comment, setComment] = createSignal('');
  const [commentError, setCommentError] = createSignal<unknown>(undefined);
  const closed = () => props.issue.status === 'closed';
  let textarea: (HTMLElement & { value: string }) | undefined;

  const run = async (action: () => Promise<void>, fail: (err: unknown) => void) => {
    if (busy()) return;
    setBusy(true);
    setError(undefined);
    setCommentError(undefined);
    try {
      await action();
    } catch (err) {
      fail(err);
    } finally {
      setBusy(false);
    }
  };
  const canPost = () => !busy() && comment().trim() !== '';
  const post = () =>
    run(
      async () => {
        await props.onComment(comment().trim());
        setComment('');
        if (textarea) textarea.value = '';
      },
      (err) => setCommentError(() => err),
    );

  return (
    <>
      <header class="cmb-pr-header">
        <void-page-head>
          <h1>{props.issue.title}</h1>
          {props.link}
        </void-page-head>
        <div class="cmb-inline cmb-wrap">
          <PullState status={props.issue.status} />
          <For each={props.issue.labels}>{(l) => <void-badge variant="outline">{l}</void-badge>}</For>
          <strong>{props.issue.author}</strong>
          <span class="cmb-muted">
            opened <Time iso={props.issue.created_at} />
          </span>
        </div>
        <Show when={error()}>
          <ErrorState error={error()} />
        </Show>
        <void-toolbar>
          <void-button
            variant={closed() ? 'filled' : 'outline'}
            disabled={busy()}
            onClick={() =>
              void run(
                () => props.onSetOpen(closed()),
                (err) => setError(() => err),
              )
            }
          >
            {closed() ? 'Reopen issue' : 'Close issue'}
          </void-button>
          <Show when={props.onEdit}>
            <void-spacer />
            <OverflowMenu actions={[{ value: 'edit', label: 'Edit issue', disabled: busy(), onSelect: () => props.onEdit?.() }]} />
          </Show>
        </void-toolbar>
      </header>
      <void-panel variant="bordered">
        <void-panel-body>
          <Show when={props.issue.body.trim()} fallback={<p class="cmb-muted">No description provided.</p>}>
            <Markdown text={props.issue.body} />
          </Show>
        </void-panel-body>
      </void-panel>
      <Show when={props.commentsError}>
        <ErrorState error={props.commentsError} />
      </Show>
      <Show when={props.comments} fallback={<Show when={!props.commentsError}><LoadingRows rows={2} /></Show>}>
        {(list) => (
          <Show when={list().length} fallback={<p class="cmb-muted">No comments yet.</p>}>
            <ol class="cmb-timeline" aria-label="Comments">
              <For each={list()}>
                {(c) => (
                  <li>
                    <void-panel variant="bordered">
                      <void-panel-header>
                        <void-panel-title class="cmb-byline">
                          <strong>{c.author}</strong>{' '}
                          <span class="cmb-muted">
                            <Time iso={c.created_at} />
                          </span>
                        </void-panel-title>
                      </void-panel-header>
                      <void-panel-body>
                        <Markdown text={c.body} compact />
                      </void-panel-body>
                    </void-panel>
                  </li>
                )}
              </For>
            </ol>
          </Show>
        )}
      </Show>
      <void-field class="cmb-comment-field" label="Comment">
        <void-compose-input
          aria-label="Comment"
          placeholder="Comment"
          rows={3}
          max-rows={12}
          sending={busy()}
          prop:keys={SUBMIT_KEYS}
          ref={[
            (el: HTMLElement) => (textarea = el as HTMLElement & { value: string }),
            listen('void-input', (e: Event) => setComment(eventValue(e))),
            listen('void-submit', (e: Event) => {
              e.preventDefault();
              if (canPost()) void post();
            }),
          ]}
        >
          <void-compose-input-actions>
            <void-button variant="filled" size="sm" type="submit" disabled={!canPost()}>
              Post comment
            </void-button>
          </void-compose-input-actions>
        </void-compose-input>
      </void-field>
      <Show when={commentError()}>
        <ErrorState error={commentError()} />
      </Show>
    </>
  );
}

export function IssueDetail(props: { repo: string; number: number }) {
  const base = () => `/repos/${repoPath(props.repo)}/issues/${props.number}`;
  const [issue, { refetch, mutate }] = createGet<Issue>(base, readIssue);
  const [comments, { mutate: setComments }] = createGet<IssueComment[]>(() => `${base()}/comments`, readIssueComments);
  const [editing, setEditing] = createSignal(false);
  const update = async (changes: { title?: string; body?: string; status?: string }) =>
    mutate(readIssue(await api.patch<Wire<Issue>>(base(), changes)));
  const commentViews = createMemo(() => comments()?.map((c) => ({ ...c, author: c.author.username })));

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current={`Issue #${props.number}`} />
      <Show when={issue.loading && !issue()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={issue.error}>
        <ErrorState error={issue.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={issue()}>
        {(i) => (
          <>
            <IssueBody
              issue={{ ...i(), author: i().author.username }}
              comments={commentViews()}
              commentsError={comments.error}
              onSetOpen={(open) => update({ status: open ? 'open' : 'closed' })}
              onComment={async (body) => {
                const added = readIssueComment(await api.post<Wire<IssueComment>>(`${base()}/comments`, { body }));
                setComments((list) => [...(list ?? []), added]);
              }}
              onEdit={() => setEditing(true)}
            />
            <IssueDialog
              heading="Edit issue"
              submitLabel="Save changes"
              open={editing()}
              title={i().title}
              body={i().body}
              onSave={async (d) => {
                const changes = { title: d.title === i().title ? undefined : d.title, body: d.body === i().body ? undefined : d.body };
                if (changes.title !== undefined || changes.body !== undefined) await update(changes);
              }}
              onClose={() => setEditing(false)}
            />
          </>
        )}
      </Show>
    </void-page>
  );
}

export function UpstreamIssueDetail(props: { repo: string; number: number }) {
  const base = () => `/repos/${repoPath(props.repo)}/upstream/issues/${props.number}`;
  const [issue, { refetch, mutate }] = createGet<ForgeIssue>(base, readForgeIssue);

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current={`Upstream issue #${props.number}`} />
      <Show when={issue.loading && !issue()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={issue.error}>
        <ErrorState error={issue.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={issue()}>
        {(i) => (
          <IssueBody
            issue={{ ...i(), status: i().state }}
            comments={i().comments}
            link={
              <void-actions>
                <a href={i().url} target="_blank" rel="noopener">
                  View on forge ↗
                </a>
              </void-actions>
            }
            onSetOpen={async (open) => {
              const next = readForgeIssue(await api.post<Wire<ForgeIssue>>(`${base()}/${open ? 'reopen' : 'close'}`));
              // This answer has no comments.
              mutate((prev) => ({ ...next, comments: prev?.comments ?? [] }));
            }}
            onComment={async (body) => {
              const added = readForgeIssueComment(await api.post<Wire<ForgeIssueComment>>(`${base()}/comments`, { body }));
              mutate((prev) => prev && { ...prev, comments: [...prev.comments, added] });
            }}
          />
        )}
      </Show>
    </void-page>
  );
}
