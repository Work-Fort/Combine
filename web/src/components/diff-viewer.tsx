// SPDX-License-Identifier: Apache-2.0
// The diff & review workspace: a <void-splitter> with the changed-file
// <void-tree> on the left and one <void-diff> per file on the right.
import { createEffect, createMemo, createSignal, For, onCleanup, onSettled, Show, untrack } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { api, qs, repoPath } from '../client';
import {
  buildFileTree,
  contextGaps,
  contextLines,
  expandRange,
  lineAnchors,
  loadViewed,
  renderHunkLines,
  saveViewed,
  spliceContext,
  splitPath,
  STATUS_LETTER,
  toSplitRows,
  treeOrder,
  type DiffLayout,
  type Gap,
  type RenderedLine,
  type TreeNode,
} from '../lib/diff';
import { createDiffView, type DiffView } from '../lib/diff-view';
import { eventChecked, eventValue, listen } from '../lib/events';
import { plural, stateLabel, truncatedFilesNotice } from '../lib/format';
import { languageFor } from '../lib/highlight';
import { useNav } from '../lib/nav';
import { TREE_SIZE } from '../lib/preferences';
import { findLine, trackReadingPlace } from '../lib/reading-place';
import type { BlobLines, DiffFile, DiffHunk, IdentityRef, Side, StructuredDiff } from '../types';
import { CHECK_ICON, Icon, OverflowMenu, type OverflowAction } from './action-bar';
import { copyText, describeError, SUBMIT_KEYS, Time } from './common';
import { DiffSplitter } from './diff-splitter';
import { Markdown } from './markdown';

export interface ThreadComment {
  id: number | string;
  path: string;
  side: Side;
  line: number;
  body: string;
  author?: IdentityRef;
  created_at?: string;
  state?: string;
}

export interface Draft {
  id: string;
  path: string;
  side: Side;
  line: number;
  body: string;
}

/** Inline review support (local pull requests only). */
export interface ReviewHooks {
  comments: ThreadComment[];
  drafts: Draft[];
  /** New comments can be written. */
  open: boolean;
  addDraft: (d: Omit<Draft, 'id'>) => void;
  updateDraft: (id: string, body: string) => void;
  removeDraft: (id: string) => void;
}

export interface DiffViewerProps {
  diff: StructuredDiff;
  repo: string;
  /** Commit the new side's lines are read from (context expansion). */
  headRef?: string;
  /** Commit the old side's lines are read from. */
  baseRef?: string;
  /** Loads one file's diff without the size caps (`?path=&full=true`). */
  loadFull?: (path: string) => Promise<DiffFile | undefined>;
  review?: ReviewHooks;
  /** localStorage key for the viewed-file progress (PRs only). */
  viewedKey?: string;
  /** How the diff is shown, for a page that has the choices in a menu of its own. */
  view?: DiffView;
  /** The button that finishes a review, at the end of the bar. */
  finish?: JSX.Element;
  /**
   * The page's actions, which a phone has in the bar's menu. A page that
   * passes them has the menu of wider screens itself.
   */
  menu?: OverflowAction[];
  menuRef?: (el: HTMLElement) => void;
}

const FILES_ICON = 'M4 6h16M4 12h16M4 18h10';
const COMMENT_ICON = 'M5 5h14a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1h-8l-4 3.5V17H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1';
const COPY_ICON = 'M9 9h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9a1 1 0 0 1-1-1V10a1 1 0 0 1 1-1M16 9V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h3';

/** The switch for long lines, as an item of a menu. */
export function wrapAction(view: DiffView): OverflowAction {
  return { value: 'wrap', label: 'Wrap lines', choice: 'toggle', checked: view.wrap(), onSelect: () => view.setWrap(!view.wrap()) };
}

const anchorKey = (path: string, side: Side, line: number) => `${path}\u0000${side}\u0000${line}`;

function cssEscape(s: string): string {
  return typeof CSS !== 'undefined' && CSS.escape ? CSS.escape(s) : s.replace(/["\\]/g, '\\$&');
}

export function DiffViewer(props: DiffViewerProps) {
  const nav = useNav();
  const q = () => nav.loc().query;

  const [overrides, setOverrides] = createSignal<Map<string, DiffFile>>(new Map());
  const [bottomDone, setBottomDone] = createSignal<Set<string>>(new Set());
  const [fileErrors, setFileErrors] = createSignal<Map<string, string>>(new Map());
  const [busy, setBusy] = createSignal<Set<string>>(new Set());
  const [viewed, setViewed] = createSignal<Set<string>>(loadViewed(undefined));
  const view = untrack(() => props.view) ?? createDiffView(nav);
  const { layout, wrap } = view;
  const [filter, setFilter] = createSignal('');
  const [composer, setComposer] = createSignal<{ path: string; side: Side; line: number } | null>(null);
  const [filesOpen, setFilesOpen] = createSignal(false);
  // What is being written, so that it stays when another layout draws the lines again.
  const unsent = new Map<string, string>();
  let pane: HTMLElement | undefined;

  const place = trackReadingPlace(
    () => pane,
    () => (untrack(view.wide) ? (pane ?? null) : null),
  );
  onCleanup(place.dispose);
  createEffect(
    () => [layout(), wrap(), view.wide(), view.phone()] as const,
    () => {
      place.restore();
    },
    { defer: true },
  );

  createEffect(
    () => props.viewedKey,
    (key) => {
      setViewed(loadViewed(key));
    },
  );

  const files = createMemo(() => props.diff.files.map((f) => overrides().get(f.path) ?? f));
  const tree = createMemo(() => buildFileTree(files()));
  const ordered = createMemo(() => treeOrder(tree()));
  const visibleFiles = createMemo(() => {
    const f = filter().trim().toLowerCase();
    return f ? ordered().filter((x) => x.path.toLowerCase().includes(f)) : ordered();
  });
  const filteredTree = createMemo(() => (filter().trim() ? buildFileTree(visibleFiles()) : tree()));

  const threads = createMemo(() => {
    const idx = new Map<string, { comments: ThreadComment[]; drafts: Draft[] }>();
    const get = (k: string) => {
      let v = idx.get(k);
      if (!v) idx.set(k, (v = { comments: [], drafts: [] }));
      return v;
    };
    for (const c of props.review?.comments ?? []) get(anchorKey(c.path, c.side, c.line)).comments.push(c);
    for (const d of props.review?.drafts ?? []) get(anchorKey(d.path, d.side, d.line)).drafts.push(d);
    return idx;
  });
  const commentCount = (path: string) =>
    (props.review?.comments ?? []).filter((c) => c.path === path).length + (props.review?.drafts ?? []).filter((d) => d.path === path).length;

  const totals = createMemo(() =>
    files().reduce((acc, f) => ({ add: acc.add + f.additions, del: acc.del + f.deletions }), { add: 0, del: 0 }),
  );
  const viewedCount = createMemo(() => files().filter((f) => viewed().has(f.path)).length);

  function setLayout(next: DiffLayout) {
    place.hold();
    view.setLayout(next);
  }

  function setWrap(on: boolean) {
    place.hold();
    view.setWrap(on);
  }

  function toggleViewed(path: string, on: boolean) {
    const next = new Set(viewed());
    if (on) next.add(path);
    else next.delete(path);
    setViewed(next);
    saveViewed(props.viewedKey, next);
    const el = diffEl(path);
    if (el) el.open = !on;
  }

  function diffEl(path: string): (HTMLElement & { open?: boolean }) | null {
    return pane?.querySelector<HTMLElement & { open?: boolean }>(`void-diff[data-path="${cssEscape(path)}"]`) ?? null;
  }

  function selectFile(path: string) {
    nav.setQuery({ file: path, side: null, line: null }, { replace: true });
    if (!filesOpen()) return scrollToFile(path);
    setFilesOpen(false);
    // Once the drawer is gone, which locks the page and gives the focus back.
    requestAnimationFrame(() => requestAnimationFrame(() => scrollToFile(path)));
  }

  function scrollToFile(path: string) {
    const el = diffEl(path);
    if (!el) return;
    el.open = true;
    el.scrollIntoView({ block: 'start' });
    el.querySelector<HTMLElement>('void-diff-title')?.focus({ preventScroll: true });
  }

  function markBusy(path: string, on: boolean) {
    const next = new Set(busy());
    if (on) next.add(path);
    else next.delete(path);
    setBusy(next);
  }

  function setFileError(path: string, msg: string | null) {
    const next = new Map(fileErrors());
    if (msg) next.set(path, msg);
    else next.delete(path);
    setFileErrors(next);
  }

  async function loadFull(path: string) {
    if (!props.loadFull) return;
    markBusy(path, true);
    setFileError(path, null);
    try {
      const f = await props.loadFull(path);
      if (f) {
        const next = new Map(overrides());
        next.set(path, f);
        setOverrides(next);
      }
    } catch (err) {
      setFileError(path, describeError(err).detail || 'Could not load the full diff.');
    } finally {
      markBusy(path, false);
    }
  }

  async function expand(file: DiffFile, gap: Gap, direction: 'up' | 'down' | 'all') {
    const ref = props.headRef;
    if (!ref || busy().has(file.path)) return;
    const { start, end } = expandRange(gap, direction);
    markBusy(file.path, true);
    setFileError(file.path, null);
    try {
      const res = await api.get<BlobLines>(
        `/repos/${repoPath(props.repo)}/blobs/lines${qs({ ref, path: file.path, start, end })}`,
      );
      const lines = contextLines(res.lines ?? [], gap.offset);
      const hunks = spliceContext(file.hunks ?? [], gap, lines);
      const next = new Map(overrides());
      next.set(file.path, { ...file, hunks });
      setOverrides(next);
      if (gap.end === null && (res.eof || lines.length < end - start + 1)) {
        const done = new Set(bottomDone());
        done.add(file.path);
        setBottomDone(done);
      }
    } catch (err) {
      setFileError(file.path, describeError(err).detail || 'Could not load more lines.');
    } finally {
      markBusy(file.path, false);
    }
  }

  // Deep-link anchor: ?file=&side=&line= scrolls to and highlights the line.
  createEffect(
    () => [q().file, q().side, q().line, files().length] as const,
    ([file, side, line]) => {
      if (!file) return;
      requestAnimationFrame(() => {
        const el = diffEl(file);
        if (!el) return;
        el.open = true;
        pane?.querySelectorAll('.cmb-anchor').forEach((n) => n.classList.remove('cmb-anchor'));
        const n = Number(line);
        if (!line || !Number.isFinite(n)) {
          el.scrollIntoView({ block: 'start' });
          return;
        }
        const s = side === 'left' ? 'left' : 'right';
        const target = findLine(el, s, n);
        if (target) {
          target.classList.add('cmb-anchor');
          target.scrollIntoView({ block: 'center' });
        } else {
          el.scrollIntoView({ block: 'start' });
        }
      });
    },
  );

  const progress = () => (files().length ? Math.round((viewedCount() / files().length) * 100) : 0);

  /** The filter and the tree of files: beside the code, or in a drawer where that is too narrow. */
  const fileList = () => (
    <>
      <div class="cmb-tree-head">
        <void-input
          type="search"
          placeholder="Filter files"
          aria-label="Filter files"
          value={untrack(filter)}
          ref={listen('void-input', (e: Event) => setFilter(eventValue(e)))}
        />
      </div>
      <void-tree
        aria-label="Changed files"
        value={q().file ?? ''}
        ref={listen('void-select', (e: Event) => {
          const v = (e as CustomEvent<{ value: string }>).detail.value;
          if (v) selectFile(v);
        }, { descendants: true })}
      >
        <TreeNodes nodes={filteredTree()} viewed={viewed()} commentCount={commentCount} />
      </void-tree>
      <Show when={!visibleFiles().length}>
        <p class="cmb-muted cmb-pad">No files match “{filter()}”.</p>
      </Show>
    </>
  );

  return (
    <div class={['cmb-diffview', { 'cmb-narrow': !view.wide(), 'cmb-phone': view.phone() }]}>
      <Show when={props.diff.truncated && props.diff.total_files > props.diff.files.length}>
        <void-alert color="warning">
          <void-alert-title>Large diff</void-alert-title>
          <void-alert-description>
            Showing {props.diff.files.length} of {props.diff.total_files} changed files.{' '}
            {truncatedFilesNotice(props.diff.total_files - props.diff.files.length)}
          </void-alert-description>
        </void-alert>
      </Show>

      <void-toolbar class="cmb-diff-toolbar">
        <Show
          when={view.wide()}
          fallback={
            <void-button class="cmb-files-button" aria-haspopup="dialog" onClick={() => setFilesOpen(true)}>
              <Icon path={FILES_ICON} />
              Files <span class="cmb-pill">{props.diff.total_files || files().length}</span>
            </void-button>
          }
        >
          <strong>{plural(props.diff.total_files || files().length, 'file')}</strong>
        </Show>
        <Show when={view.wide() || !props.viewedKey}>
          <span class="cmb-add">+{totals().add}</span>
          <span class="cmb-del">−{totals().del}</span>
        </Show>
        <Show when={props.viewedKey}>
          <Show when={!view.phone()}>
            <void-progress class="cmb-viewed-progress" value={progress()} max={100} size="sm" color="success" aria-label="Files viewed" />
          </Show>
          <span class="cmb-muted cmb-viewed-count">
            {viewedCount()} of {files().length} viewed
          </span>
        </Show>
        <void-spacer />
        <Show when={view.wide()}>
          <span class="cmb-switch">
            <void-switch size="sm" checked={wrap()} ref={listen('void-change', (e: Event) => setWrap(eventChecked(e)))}>
              Wrap lines
            </void-switch>
          </span>
        </Show>
        <Show when={!view.phone()}>
          <void-segmented-control
            aria-label="Diff layout"
            size="sm"
            value={layout()}
            ref={listen('void-change', (e: Event) => setLayout(eventValue(e) === 'split' ? 'split' : 'unified'))}
          >
            <void-segmented-control-item value="split">Split</void-segmented-control-item>
            <void-segmented-control-item value="unified">Unified</void-segmented-control-item>
          </void-segmented-control>
          {props.finish}
        </Show>
        <Show when={view.phone() || (!view.wide() && !props.menu)}>
          <OverflowMenu triggerRef={props.menuRef} actions={[wrapAction({ ...view, setWrap }), ...(props.menu ?? [])]} />
        </Show>
      </void-toolbar>

      <Show
        when={files().length > 0}
        fallback={
          <void-empty bordered size="sm">
            <h3>No changes</h3>
            <p>The two sides are identical.</p>
          </void-empty>
        }
      >
        <DiffSplitter>
          <void-splitter-item size={TREE_SIZE.initial} min={TREE_SIZE.min} max={TREE_SIZE.max} class="cmb-pane cmb-tree-pane">
            <Show when={view.wide()}>{fileList()}</Show>
          </void-splitter-item>
          <void-splitter-separator />
          <void-splitter-item min={40} class="cmb-pane cmb-files-pane" ref={(el: HTMLElement) => (pane = el)}>
            <For each={visibleFiles()}>
              {(file) => (
                <FileDiff
                  file={file}
                  layout={layout()}
                  lineNumbers={!view.phone()}
                  unsent={unsent}
                  wrap={wrap()}
                  viewed={viewed().has(file.path)}
                  showViewed={!!props.viewedKey}
                  commentable={!!props.review?.open}
                  canExpand={!!props.headRef}
                  canLoadFull={!!props.loadFull}
                  busy={busy().has(file.path)}
                  error={fileErrors().get(file.path)}
                  gaps={contextGaps(file, bottomDone().has(file.path))}
                  threads={threads()}
                  composer={composer()}
                  review={props.review}
                  onViewed={(on) => toggleViewed(file.path, on)}
                  onExpand={(gap, dir) => void expand(file, gap, dir)}
                  onLoadFull={() => void loadFull(file.path)}
                  onComment={(side, line) => setComposer({ path: file.path, side, line })}
                  onCloseComposer={() => setComposer(null)}
                />
              )}
            </For>
          </void-splitter-item>
        </DiffSplitter>
        <Show when={!view.wide()}>
          <void-drawer
            side="start"
            class="cmb-files-drawer"
            open={filesOpen()}
            ref={listen('void-close', () => {
              if (filesOpen()) setFilesOpen(false);
            })}
          >
            <void-drawer-title>Files</void-drawer-title>
            <void-drawer-body>{fileList()}</void-drawer-body>
          </void-drawer>
        </Show>
      </Show>
    </div>
  );
}

function TreeNodes(props: { nodes: TreeNode[]; viewed: Set<string>; commentCount: (path: string) => number }): JSX.Element {
  return (
    <For each={props.nodes}>
      {(node) => (
        <Show
          when={node.file}
          fallback={
            <void-tree-item open>
              <void-tree-item-label>{node.name}</void-tree-item-label>
              <void-tree-group>
                <TreeNodes nodes={node.children} viewed={props.viewed} commentCount={props.commentCount} />
              </void-tree-group>
            </void-tree-item>
          }
        >
          {(f) => (
            <void-tree-item value={f().path} class={{ 'cmb-viewed': props.viewed.has(f().path) }}>
              <void-tree-item-label title={f().old_path ? `${f().old_path} → ${f().path}` : f().path}>
                <span class={`cmb-status cmb-status-${f().status}`} aria-label={f().status}>
                  {STATUS_LETTER[f().status]}
                </span>{' '}
                <span class="cmb-file-name">{node.name}</span>
              </void-tree-item-label>
              <void-tree-item-meta>
                <Show when={props.commentCount(f().path) > 0}>
                  <span class="cmb-comment-count" role="img" aria-label={plural(props.commentCount(f().path), 'comment')}>
                    <Icon path={COMMENT_ICON} />
                    {props.commentCount(f().path)}
                  </span>
                </Show>
                <Show when={f().additions}>
                  <span class="cmb-add">+{f().additions}</span>
                </Show>
                <Show when={f().deletions}>
                  <span class="cmb-del">−{f().deletions}</span>
                </Show>
                <Show when={props.viewed.has(f().path)}>
                  <span class="cmb-viewed-mark" role="img" aria-label="Viewed">
                    <Icon path={CHECK_ICON} />
                  </span>
                </Show>
              </void-tree-item-meta>
            </void-tree-item>
          )}
        </Show>
      )}
    </For>
  );
}

interface FileDiffProps {
  file: DiffFile;
  layout: DiffLayout;
  lineNumbers: boolean;
  unsent: Map<string, string>;
  wrap: boolean;
  viewed: boolean;
  showViewed: boolean;
  commentable: boolean;
  canExpand: boolean;
  canLoadFull: boolean;
  busy: boolean;
  error?: string;
  gaps: Gap[];
  threads: Map<string, { comments: ThreadComment[]; drafts: Draft[] }>;
  composer: { path: string; side: Side; line: number } | null;
  review?: ReviewHooks;
  onViewed: (on: boolean) => void;
  onExpand: (gap: Gap, dir: 'up' | 'down' | 'all') => void;
  onLoadFull: () => void;
  onComment: (side: Side, line: number) => void;
  onCloseComposer: () => void;
}

/** How long the copy button shows whether the path was copied. */
const COPY_RESULT_MS = 2000;

function FileDiff(props: FileDiffProps) {
  const [copyResult, setCopyResult] = createSignal<'Copied' | 'Copy failed' | null>(null);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    clearTimeout(copyTimer);
  });
  const copyPath = async () => {
    // Nothing may be awaited before copyText: webviews only allow the
    // clipboard while the click is being handled.
    const ok = await copyText(props.file.path);
    if (disposed) return;
    clearTimeout(copyTimer);
    setCopyResult(ok ? 'Copied' : 'Copy failed');
    copyTimer = setTimeout(() => setCopyResult(null), COPY_RESULT_MS);
  };
  const hunks = () => props.file.hunks ?? [];
  const empty = createMemo(() => {
    const f = props.file;
    if (f.is_binary) return 'Binary file not shown.';
    if (f.is_truncated) return 'This file’s diff is too large to show by default.';
    if (!hunks().length) {
      if (f.status === 'renamed') return `File renamed without changes${f.old_path ? ` (from ${f.old_path})` : ''}.`;
      if (f.status === 'added') return 'Empty file added.';
      if (f.status === 'deleted') return 'Empty file deleted.';
      return 'No content changes (file mode or metadata only).';
    }
    return null;
  });
  const gapBefore = (idx: number) => props.gaps.find((g) => g.before === idx);

  const threadAt = (side: Side, line: number) => {
    const t = props.threads.get(anchorKey(props.file.path, side, line));
    const c = props.composer;
    const composing = !!c && c.path === props.file.path && c.side === side && c.line === line;
    return { comments: t?.comments ?? [], drafts: t?.drafts ?? [], composing };
  };
  const hasThread = (side: Side, line: number) => {
    const t = threadAt(side, line);
    return t.comments.length > 0 || t.drafts.length > 0 || t.composing;
  };

  const thread = (side: Side, line: number, split: boolean) => (
    <Show when={hasThread(side, line)}>
      <void-diff-thread side={split ? side : undefined} data-side={side} data-line={String(line)}>
        <Thread
          path={props.file.path}
          side={side}
          line={line}
          data={threadAt(side, line)}
          review={props.review}
          unsent={props.unsent}
          onClose={props.onCloseComposer}
        />
      </void-diff-thread>
    </Show>
  );

  const expandBar = (gap: Gap | undefined, position: 'top' | 'middle' | 'bottom') => (
    <Show when={gap && props.canExpand}>
      <void-diff-expand
        direction={position === 'top' ? 'up' : position === 'bottom' ? 'down' : 'all'}
        start={String(gap!.start)}
        end={gap!.end === null ? undefined : String(gap!.end)}
        hunk={String(gap!.before)}
        aria-busy={props.busy ? 'true' : undefined}
      >
        <Show
          when={position === 'middle' && gap!.end !== null && gap!.end - gap!.start + 1 > 20}
          fallback={
            <button type="button" value={position === 'top' ? 'up' : position === 'bottom' ? 'down' : 'all'} disabled={props.busy}>
              {position === 'top'
                ? `Show ${Math.min(20, (gap!.end ?? 0) - gap!.start + 1)} lines above`
                : position === 'bottom'
                  ? 'Show lines below'
                  : `Show ${gap!.end! - gap!.start + 1} hidden lines`}
            </button>
          }
        >
          <button type="button" value="down" disabled={props.busy}>
            Show 20 lines below
          </button>
          <button type="button" value="all" disabled={props.busy}>
            Show all {gap!.end! - gap!.start + 1} lines
          </button>
          <button type="button" value="up" disabled={props.busy}>
            Show 20 lines above
          </button>
        </Show>
      </void-diff-expand>
    </Show>
  );

  return (
    <void-diff
      data-path={props.file.path}
      layout={props.layout}
      // A property, so it also counts where Scope loaded a @voidable/ui without it.
      prop:language={languageFor(props.file.path)}
      line-numbers={props.lineNumbers}
      wrap={props.wrap}
      collapsible
      open={!props.viewed}
      commentable={props.commentable}
      ref={[
        listen('void-diff-comment', (e: Event) => {
          const d = (e as CustomEvent<{ side: Side; line: number }>).detail;
          props.onComment(d.side, d.line);
        }, { descendants: true }),
        listen('void-diff-expand', (e: Event) => {
          const d = (e as CustomEvent<{ direction: 'up' | 'down' | 'all'; hunk: string | null }>).detail;
          const gap = props.gaps.find((g) => String(g.before) === d.hunk);
          if (gap) props.onExpand(gap, d.direction);
        }, { descendants: true }),
      ]}
    >
      <void-diff-title>
        <Show when={props.file.old_path && props.file.old_path !== props.file.path}>
          <span class="cmb-dir">{props.file.old_path} → </span>
        </Show>
        <span class="cmb-diff-path" title={props.file.path}>
          <span class="cmb-dir">{splitPath(props.file.path).dir}</span>
          <strong>{splitPath(props.file.path).name}</strong>
        </span>
      </void-diff-title>
      <void-diff-actions>
        <span class="cmb-add">+{props.file.additions}</span>
        <span class="cmb-del">−{props.file.deletions}</span>
        <void-button size="sm" variant="ghost" aria-label="Copy path" title={copyResult() ?? 'Copy path'} onClick={copyPath}>
          <Icon path={copyResult() === 'Copied' ? CHECK_ICON : COPY_ICON} />
        </void-button>
        {/* The button's name stays the same, so the result is announced here. */}
        <span class="cmb-sr-only" role="status">
          {copyResult()}
        </span>
        <Show when={props.showViewed}>
          <void-checkbox
            size="sm"
            checked={props.viewed}
            ref={listen('void-change', (e: Event) => props.onViewed((e as CustomEvent<{ checked: boolean }>).detail.checked))}
          >
            Viewed
          </void-checkbox>
        </Show>
      </void-diff-actions>
      <void-diff-body>
        <Show when={props.error}>
          <void-alert color="error" class="cmb-file-error">
            <void-alert-description>{props.error}</void-alert-description>
          </void-alert>
        </Show>
        <Show
          when={!empty()}
          fallback={
            <void-diff-empty>
              <span>{empty()}</span>
              <Show when={props.file.is_truncated && props.canLoadFull}>
                <void-button size="sm" disabled={props.busy} onClick={() => props.onLoadFull()}>
                  {props.busy ? 'Loading…' : 'Load full diff'}
                </void-button>
              </Show>
            </void-diff-empty>
          }
        >
          <For each={hunks()}>
            {(hunk, i) => (
              <>
                {expandBar(gapBefore(i()), i() === 0 ? 'top' : 'middle')}
                <Hunk hunk={hunk} layout={props.layout} thread={thread} />
              </>
            )}
          </For>
          {expandBar(gapBefore(hunks().length), 'bottom')}
        </Show>
      </void-diff-body>
    </void-diff>
  );
}

function Hunk(props: {
  hunk: DiffHunk;
  layout: DiffLayout;
  thread: (side: Side, line: number, split: boolean) => JSX.Element;
}) {
  const lines = createMemo(() => renderHunkLines(props.hunk.lines));
  const rows = createMemo(() => (props.layout === 'split' ? toSplitRows(lines()) : []));
  const header = () => props.hunk.header || `@@ -${props.hunk.old_start},${props.hunk.old_lines} +${props.hunk.new_start},${props.hunk.new_lines} @@`;
  return (
    <void-diff-hunk>
      <void-diff-header>{header()}</void-diff-header>
      <Show
        when={props.layout === 'split'}
        fallback={
          <For each={lines()}>
            {(l) => (
              <>
                <void-diff-line
                  kind={l.type}
                  old={l.old_line ? String(l.old_line) : undefined}
                  new={l.new_line ? String(l.new_line) : undefined}
                  innerHTML={l.html}
                />
                <For each={lineAnchors(l)}>{(a) => props.thread(a.side, a.line, false)}</For>
              </>
            )}
          </For>
        }
      >
        <For each={rows()}>
          {(r) => (
            <>
              <void-diff-row>
                <SplitCell side="left" line={r.left} />
                <SplitCell side="right" line={r.right} />
              </void-diff-row>
              <Show when={r.left?.old_line}>{props.thread('left', r.left!.old_line!, true)}</Show>
              <Show when={r.right?.new_line}>{props.thread('right', r.right!.new_line!, true)}</Show>
            </>
          )}
        </For>
      </Show>
    </void-diff-hunk>
  );
}

function SplitCell(props: { side: Side; line?: RenderedLine }) {
  const num = () => (props.side === 'left' ? props.line?.old_line : props.line?.new_line);
  const kind = () => (!props.line ? 'empty' : props.line.type === 'context' ? 'context' : props.line.type);
  return (
    <void-diff-cell
      side={props.side}
      kind={kind()}
      line={num() ? String(num()) : undefined}
      innerHTML={props.line ? props.line.html : ''}
    />
  );
}

function Thread(props: {
  path: string;
  side: Side;
  line: number;
  data: { comments: ThreadComment[]; drafts: Draft[]; composing: boolean };
  review?: ReviewHooks;
  unsent: Map<string, string>;
  onClose: () => void;
}) {
  const key = () => anchorKey(props.path, props.side, props.line);
  const close = () => {
    props.unsent.delete(key());
    props.onClose();
  };
  const [editing, setEditing] = createSignal<string | null>(null);
  return (
    <div class="cmb-thread">
      <For each={props.data.comments}>
        {(c) => (
          <article class="cmb-comment">
            <header>
              <strong>{c.author?.username ?? 'unknown'}</strong>
              <Show when={c.state && c.state !== 'commented'}>
                <void-state color={c.state === 'approved' ? 'success' : 'warning'}>
                  {stateLabel(c.state!)}
                </void-state>
              </Show>
              <span class="cmb-muted">
                <Time iso={c.created_at} />
              </span>
            </header>
            <Markdown text={c.body} compact />
          </article>
        )}
      </For>
      <For each={props.data.drafts}>
        {(d) => (
          <Show
            when={editing() === d.id}
            fallback={
              <article class="cmb-comment cmb-draft">
                <header>
                  <void-badge size="sm" color="caution">
                    Pending
                  </void-badge>
                  <span class="cmb-muted">Draft, submitted with your review</span>
                  <void-spacer />
                  <void-button size="sm" variant="ghost" onClick={() => setEditing(d.id)}>
                    Edit
                  </void-button>
                  <void-button size="sm" variant="ghost" color="error" onClick={() => props.review?.removeDraft(d.id)}>
                    Delete
                  </void-button>
                </header>
                <Markdown text={d.body} compact />
              </article>
            }
          >
            <Composer
              initial={d.body}
              submitLabel="Update comment"
              onSubmit={(body) => {
                props.review?.updateDraft(d.id, body);
                setEditing(null);
              }}
              onCancel={() => setEditing(null)}
            />
          </Show>
        )}
      </For>
      <Show when={props.data.composing && props.review}>
        <Composer
          initial={untrack(() => props.unsent.get(key())) ?? ''}
          submitLabel="Comment"
          onInput={(body) => props.unsent.set(key(), body)}
          onSubmit={(body) => {
            props.review!.addDraft({ path: props.path, side: props.side, line: props.line, body });
            close();
          }}
          onCancel={close}
        />
      </Show>
    </div>
  );
}

function Composer(props: { initial: string; submitLabel: string; onInput?: (body: string) => void; onSubmit: (body: string) => void; onCancel: () => void }) {
  const [body, setBody] = createSignal(props.initial);
  let input: HTMLElement | undefined;
  onSettled(() => {
    requestAnimationFrame(() => (input as (HTMLElement & { focus: () => void }) | undefined)?.focus());
  });
  return (
    <void-compose-input
      aria-label="Review comment"
      placeholder="Leave a comment"
      rows={1}
      max-rows={8}
      value={props.initial}
      prop:keys={SUBMIT_KEYS}
      ref={[
        (el: HTMLElement) => (input = el),
        listen('void-input', (e: Event) => {
          setBody(eventValue(e));
          props.onInput?.(eventValue(e));
        }),
        listen('void-submit', (e: Event) => {
          e.preventDefault();
          if (body().trim()) props.onSubmit(body().trim());
        }),
      ]}
    >
      <void-compose-input-actions>
        <void-button size="sm" variant="ghost" onClick={() => props.onCancel()}>
          Cancel
        </void-button>
        <void-button size="sm" variant="filled" type="submit" disabled={!body().trim()}>
          {props.submitLabel}
        </void-button>
      </void-compose-input-actions>
    </void-compose-input>
  );
}
