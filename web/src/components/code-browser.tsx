// SPDX-License-Identifier: Apache-2.0
// The files of a repository at a branch or tag: the folders at the side (in a
// drawer where that is too narrow), and the open file or folder next to them.
// The URL has the place: ?ref=&path=&line=. A path that ends in / is a folder.
import { createEffect, createMemo, createSignal, For, onCleanup, onSettled, Show, untrack } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { tokenClass, tokenize, type HighlightToken } from '@voidable/highlight/tokenize';
import { api, APIError, apiURL, getAPIBase, qs, repoPath } from '../client';
import {
  downloadURL,
  fileKey,
  findReadme,
  folderKey,
  foldersAbove,
  getFile,
  getFolderOnce,
  isMarkdown,
  isPicture,
  pathsPath,
  readPaths,
  readRevision,
  resolvePath,
  toLines,
  type FileContent,
  type PathList,
  type Revision,
  type TreeEntry,
} from '../lib/code';
import { splitPath } from '../lib/diff';
import { createMediaQuery, WIDE_QUERY } from '../lib/diff-view';
import { eventValue, listen } from '../lib/events';
import { firstLine, plural } from '../lib/format';
import { escapeHTML, languageFor } from '../lib/highlight';
import { formatBytes } from '../lib/images';
import { useNav } from '../lib/nav';
import { createGet, createResource } from '../lib/resource';
import type { Branch, Commit, CommitList, Tag } from '../types';
import { Icon } from './action-bar';
import { CopyPathButton, EmptyState, ErrorState, Link, LoadingRows, Sha, Time } from './common';
import { Markdown } from './markdown';
import { RefSelect } from './ref-select';

const FILES_ICON = 'M4 6h16M4 12h16M4 18h10';
const FOLDER_ICON = 'M3.5 6.5a1 1 0 0 1 1-1h4.6l2 2.5h8.4a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1h-15a1 1 0 0 1-1-1z';
const FILE_ICON = 'M6.5 3.5h7l4 4v12a1 1 0 0 1-1 1h-10a1 1 0 0 1-1-1v-15a1 1 0 0 1 1-1zM13 3.5V8h4.5';
const DOWNLOAD_ICON = 'M12 4v11m-4.5-4.5L12 15l4.5-4.5M5 19.5h14';

/** How long typing pauses before the files are searched. */
const FIND_DELAY_MS = 150;

const isFolder = (path: string) => !path || path.endsWith('/');
const withoutSlash = (path: string) => path.replace(/\/+$/, '');

/** A path whose folders open: `internal / sync / syncer.go`. */
export function PathLinks(props: { repo: string; gitRef?: string; path: string; linkLast?: boolean }) {
  const parts = createMemo(() => {
    const path = withoutSlash(props.path);
    const all = [...foldersAbove(path).map((p) => `${p}/`), props.path];
    return all.map((p, i) => ({ path: p, name: withoutSlash(p).split('/').pop()!, last: i === all.length - 1 }));
  });
  return (
    <span class="cmb-path">
      <For each={parts()}>
        {(p) => (
          <>
            <Show when={!p.last || props.linkLast} fallback={<strong>{p.name}</strong>}>
              <Link to={{ kind: 'repo', repo: props.repo }} query={{ ref: props.gitRef, path: p.path }}>
                {p.last ? <strong>{p.name}</strong> : p.name}
              </Link>
            </Show>
            <Show when={!p.last}>
              <span class="cmb-muted"> / </span>
            </Show>
          </>
        )}
      </For>
    </span>
  );
}

export function CodeBrowser(props: { repo: string; branches?: Branch[]; tags?: Tag[]; defaultBranch: string }) {
  const nav = useNav();
  const wide = createMediaQuery(WIDE_QUERY);
  const ref = () => nav.loc().query.ref ?? '';
  const path = () => nav.loc().query.path ?? '';
  const [rev, { refetch }] = createGet<Revision>(() => resolvePath(props.repo, ref()), readRevision(untrack(() => props.repo)));
  const [filesOpen, setFilesOpen] = createSignal(false);

  const [find, setFind] = createSignal('');
  const [asked, setAsked] = createSignal('');
  let findTimer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(findTimer));
  const search = (text: string) => {
    setFind(text);
    clearTimeout(findTimer);
    if (!text.trim()) setAsked('');
    else findTimer = setTimeout(() => setAsked(text.trim()), FIND_DELAY_MS);
  };

  const [opened, setOpened] = createSignal<ReadonlySet<string>>(new Set());
  const setOpen = (folder: string, open: boolean) =>
    setOpened((before) => {
      if (before.has(folder) === open) return before;
      const next = new Set(before);
      if (open) next.add(folder);
      else next.delete(folder);
      return next;
    });
  // The open file is always in the tree, whichever way it was opened.
  createEffect(path, (p) => {
    for (const folder of foldersAbove(isFolder(p) ? `${withoutSlash(p)}/` : p)) if (folder) setOpen(folder, true);
  });

  const go = (to: string) => {
    if (isFolder(to) && to === path()) {
      setOpen(withoutSlash(to), !opened().has(withoutSlash(to)));
      return;
    }
    nav.go({ kind: 'repo', repo: props.repo }, { ref: ref(), path: to });
    if (isFolder(to)) return;
    search('');
    setFilesOpen(false);
  };

  /** Without a commit there is nothing to resolve. The branches tell it from a default branch that is missing. */
  const noCommit = () => !ref() && rev.error instanceof APIError && rev.error.code === 'revision_not_found';
  const empty = () => noCommit() && props.branches?.length === 0;

  const refSelect = () => (
    <RefSelect
      bare
      label="Branch or tag"
      value={ref() || props.defaultBranch}
      branches={props.branches ?? []}
      tags={props.tags ?? []}
      onChange={(v) => nav.go({ kind: 'repo', repo: props.repo }, { ref: v === props.defaultBranch ? null : v, path: path() })}
    />
  );
  const files = () => (
    <>
      <void-input
        type="search"
        placeholder="Find a file"
        aria-label="Find a file"
        value={find()}
        ref={listen('void-input', (e: Event) => search(eventValue(e)))}
      />
      <div class="cmb-code-files">
        <Show when={rev()}>
          {(r) => (
            <Show when={asked()} fallback={<Tree rev={r()} path={path()} opened={opened()} onOpen={setOpen} onSelect={go} />}>
              <Found rev={r()} text={asked()} path={path()} onSelect={go} />
            </Show>
          )}
        </Show>
      </div>
    </>
  );

  return (
    <Show when={!empty()} fallback={<EmptyRepository repo={props.repo} branch={props.defaultBranch} />}>
      <div class="cmb-code-browser">
        <div class="cmb-code-side">
          {refSelect()}
          <Show
            when={wide()}
            fallback={
              <void-button aria-haspopup="dialog" onClick={() => setFilesOpen(true)}>
                <Icon path={FILES_ICON} />
                Files
              </void-button>
            }
          >
            {files()}
          </Show>
        </div>
        <Show when={!wide()}>
          <void-drawer
            side="start"
            class="cmb-files-drawer cmb-code-drawer"
            open={filesOpen()}
            ref={listen('void-close', () => {
              if (filesOpen()) setFilesOpen(false);
            })}
          >
            <void-drawer-title>Files</void-drawer-title>
            <void-drawer-body>{files()}</void-drawer-body>
          </void-drawer>
        </Show>
        <div class="cmb-code-main">
          <Show when={rev.error && !(noCommit() && !props.branches)}>
            <ErrorState error={rev.error} onRetry={() => void refetch()} />
          </Show>
          <Show when={rev()} fallback={<Show when={rev.loading}><LoadingRows rows={8} /></Show>}>
            {(r) => (
              // Another place starts anew, so that nothing of the one before is under its name.
              <For each={[`${r().commit_sha} ${path()}`]}>
                {() => {
                  const at = untrack(path);
                  const of = untrack(r);
                  return (
                    <>
                      <LastCommit rev={of} gitRef={ref()} path={at} />
                      <Show when={isFolder(at)} fallback={<FileView rev={of} path={at} />}>
                        <FolderView rev={of} path={at} />
                      </Show>
                    </>
                  );
                }}
              </For>
            )}
          </Show>
        </div>
      </div>
    </Show>
  );
}

const selected = (onSelect: (path: string) => void) =>
  listen(
    'void-select',
    (e: Event) => {
      const { value } = (e as CustomEvent<{ value: string }>).detail;
      if (value) onSelect(value);
    },
    { descendants: true },
  );

interface TreeProps {
  rev: Revision;
  path: string;
  opened: ReadonlySet<string>;
  onOpen: (folder: string, open: boolean) => void;
  onSelect: (path: string) => void;
}

function Tree(props: TreeProps) {
  return (
    <void-tree aria-label="Files" value={props.path} ref={selected((p) => props.onSelect(p))}>
      <Entries {...props} folder="" />
    </void-tree>
  );
}

/** What is in a folder, asked for when the folder first opens. */
function Entries(props: TreeProps & { folder: string }): JSX.Element {
  const [entries, { refetch }] = createResource(
    () => props.rev,
    (rev: Revision) => getFolderOnce(rev, props.folder),
    (rev) => folderKey(rev, props.folder),
  );
  return (
    <>
      <Show when={entries.loading && !entries()}>
        <LoadingRows rows={props.folder ? 1 : 6} />
      </Show>
      <Show when={entries.error}>
        <ErrorState error={entries.error} onRetry={() => void refetch()} />
      </Show>
      <For each={entries() ?? []} keyed={(e: TreeEntry) => e.path}>
        {(e) => (
          <Show
            when={e().kind === 'folder'}
            fallback={
              <void-tree-item value={e().path} disabled={e().kind === 'other'} ref={(el: HTMLElement) => reveal(el, () => e().path === props.path)}>
                <void-tree-item-label title={e().path}>
                  <Icon path={FILE_ICON} />
                  <span class="cmb-file-name">{e().name}</span>
                </void-tree-item-label>
              </void-tree-item>
            }
          >
            <void-tree-item
              value={`${e().path}/`}
              expandable
              open={props.opened.has(e().path)}
              ref={[listen('void-open', () => props.onOpen(e().path, true)), listen('void-close', () => props.onOpen(e().path, false))]}
            >
              <void-tree-item-label title={e().path}>
                <Icon path={FOLDER_ICON} />
                <span>{e().name}</span>
              </void-tree-item-label>
              <Show when={props.opened.has(e().path)}>
                <void-tree-group>
                  <Entries {...props} folder={e().path} />
                </void-tree-group>
              </Show>
            </void-tree-item>
          </Show>
        )}
      </For>
    </>
  );
}

/** Scrolls the folders, not the page, to an open file that is further down. */
function reveal(el: HTMLElement, open: () => boolean) {
  if (!untrack(open)) return;
  requestAnimationFrame(() => {
    const list = el.closest<HTMLElement>('.cmb-code-side .cmb-code-files');
    if (!list) return;
    const below = el.getBoundingClientRect().bottom - list.getBoundingClientRect().bottom;
    if (below > 0) list.scrollTop += below + list.clientHeight / 2;
  });
}

function Found(props: { rev: Revision; text: string; path: string; onSelect: (path: string) => void }) {
  const [found, { refetch }] = createGet<PathList>(() => pathsPath(props.rev, props.text), readPaths);
  return (
    <>
      <Show when={found.loading && !found()}>
        <LoadingRows rows={4} />
      </Show>
      <Show when={found.error}>
        <ErrorState error={found.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={found()}>
        {(list) => (
          <Show when={list().paths.length} fallback={<p class="cmb-muted cmb-pad">No files match “{props.text}”.</p>}>
            <Show when={list().truncated}>
              <p class="cmb-found-more" role="status">
                Showing the first {list().paths.length} matches. Type more to find your file.
              </p>
            </Show>
            <void-tree class="cmb-found" aria-label="Find a file" value={props.path} ref={selected((p) => props.onSelect(p))}>
              <For each={list().paths}>
                {(p) => (
                  <void-tree-item value={p}>
                    <void-tree-item-label title={p}>
                      <span class="cmb-file-name">{splitPath(p).name}</span>
                    </void-tree-item-label>
                    <Show when={splitPath(p).dir}>
                      <void-tree-item-description>{withoutSlash(splitPath(p).dir)}</void-tree-item-description>
                    </Show>
                  </void-tree-item>
                )}
              </For>
            </void-tree>
          </Show>
        )}
      </Show>
    </>
  );
}

/** Who changed the place last. Git may look for that a long time, so the bar has its height from the start and the file doesn't wait. */
function LastCommit(props: { rev: Revision; gitRef: string; path: string }) {
  const [list] = createResource(
    () => `/repos/${repoPath(props.rev.repo)}/commits${qs({ ref: props.rev.commit_sha, path: props.path, limit: 1 })}`,
    (p: string) => api.get<Partial<CommitList>>(p),
    apiURL,
  );
  const commit = (): Commit | undefined => list()?.commits?.[0];
  return (
    <div class="cmb-last-commit" aria-busy={list.loading && !commit() ? 'true' : undefined}>
      <Show when={commit()}>
        {(c) => (
          <>
            <void-avatar size="sm" initials={initials(c().author)} alt={c().author} aria-hidden="true" />
            <span class="cmb-last-commit-text">
              <strong>{c().author}</strong>{' '}
              <Link to={{ kind: 'commit', repo: props.rev.repo, sha: c().sha }}>{firstLine(c().message)}</Link>
            </span>
            <span class="cmb-last-commit-when">
              <Sha sha={c().sha} /> <Time iso={c().date} />
            </span>
          </>
        )}
      </Show>
      <span class="cmb-last-commit-history">
        <Link to={{ kind: 'repo', repo: props.rev.repo }} query={{ tab: 'commits', ref: props.gitRef, path: props.path }}>
          History
        </Link>
      </span>
    </div>
  );
}

function initials(name: string): string {
  const words = name.split(/[\s._-]+/).filter(Boolean);
  return words
    .slice(0, 2)
    .map((w) => [...w][0])
    .join('')
    .toUpperCase();
}

/** A folder shows its README, or else what is in it. */
function FolderView(props: { rev: Revision; path: string }) {
  const nav = useNav();
  const folder = untrack(() => withoutSlash(props.path));
  const [entries] = createResource(
    () => props.rev,
    (rev: Revision) => getFolderOnce(rev, folder),
    (rev) => folderKey(rev, folder),
  );
  const readme = createMemo(() => findReadme(entries() ?? []));
  return (
    <>
      <Show when={entries.error}>
        <ErrorState error={entries.error} />
      </Show>
      <Show when={entries()} fallback={<Show when={entries.loading}><LoadingRows rows={6} /></Show>}>
        <Show
          when={readme()}
          fallback={
            <section class="cmb-file">
              <Show when={folder}>
                <header class="cmb-file-head">
                  <PathLinks repo={props.rev.repo} gitRef={nav.loc().query.ref} path={props.path} />
                </header>
              </Show>
              <ul class="cmb-folder">
                <For each={entries()!.filter((e) => e.kind !== 'other')}>
                  {(e) => (
                    <li>
                      <Icon path={e.kind === 'folder' ? FOLDER_ICON : FILE_ICON} />
                      <Link to={{ kind: 'repo', repo: props.rev.repo }} query={{ ref: nav.loc().query.ref, path: e.kind === 'folder' ? `${e.path}/` : e.path }}>
                        {e.name}
                      </Link>
                    </li>
                  )}
                </For>
              </ul>
            </section>
          }
        >
          {(r) => <FileView rev={props.rev} path={r().path} readme />}
        </Show>
      </Show>
    </>
  );
}

/** A file with its head. As the README of a folder, Markdown is formatted. */
function FileView(props: { rev: Revision; path: string; readme?: boolean }) {
  const nav = useNav();
  const [file, { refetch }] = createResource(
    () => props.rev,
    (rev: Revision) => getFile(rev, props.path),
    (rev) => fileKey(rev, props.path),
  );
  const [brokenPicture, setBrokenPicture] = createSignal(false);
  // A link to a folder that was written without the / at its end.
  createEffect(
    () => file() === null,
    (folder) => {
      if (folder) nav.setQuery({ path: `${props.path}/`, line: null }, { replace: true });
    },
  );
  const picture = () => isPicture(props.path) && !brokenPicture();
  const notice = (f: FileContent) =>
    picture()
      ? undefined
      : f.binary || isPicture(props.path)
        ? 'This is a binary file and cannot be shown here.'
        : f.too_large
          ? 'This file is too large to show here.'
          : undefined;
  const lines = createMemo(() => toLines(file()?.text ?? ''));
  const facts = (f: FileContent) => `${picture() || notice(f) ? '' : `${plural(lines().length, 'line')}, `}${formatBytes(f.size)}`;

  return (
    <section class="cmb-file" data-path={props.path}>
      <header class="cmb-file-head">
        <PathLinks repo={props.rev.repo} gitRef={nav.loc().query.ref} path={props.path} linkLast={props.readme} />
        <span class="cmb-file-facts">
          <Show when={file()}>{(f) => <span class="cmb-muted">{facts(f())}</span>}</Show>
          <CopyPathButton path={props.path} />
          <void-button size="sm" variant="ghost">
            <a href={downloadURL(props.rev, props.path)} download={splitPath(props.path).name} aria-label="Download" title="Download">
              <Icon path={DOWNLOAD_ICON} />
            </a>
          </void-button>
        </span>
      </header>
      <Show when={file.error}>
        <div class="cmb-pad">
          <ErrorState error={file.error} onRetry={() => void refetch()} />
        </div>
      </Show>
      <Show when={file()} fallback={<Show when={file.loading}><div class="cmb-pad"><LoadingRows rows={8} /></div></Show>}>
        {(f) => (
          <Show
            when={!notice(f())}
            fallback={
              <div class="cmb-file-notice">
                <p>{notice(f())}</p>
                <void-button>
                  <a href={downloadURL(props.rev, props.path)} download={splitPath(props.path).name}>
                    Download file
                  </a>
                </void-button>
              </div>
            }
          >
            <Show
              when={!picture()}
              fallback={
                <div class="cmb-picture">
                  <img src={downloadURL(props.rev, props.path, true)} alt={splitPath(props.path).name} onError={() => setBrokenPicture(true)} />
                </div>
              }
            >
              <Show when={props.readme && isMarkdown(props.path)} fallback={<CodeLines path={props.path} lines={lines()} still={props.readme} />}>
                <div class="cmb-readme">
                  <Markdown text={f().text} />
                </div>
              </Show>
            </Show>
          </Show>
        )}
      </Show>
    </section>
  );
}

function inView(el: HTMLElement): boolean {
  const { top, bottom } = el.getBoundingClientRect();
  return top >= 0 && bottom <= window.innerHeight;
}

const lineHTML = (tokens: HighlightToken[]) =>
  tokens.map((t) => (t.kind ? `<span class="${tokenClass(t.kind)}">${escapeHTML(t.text)}</span>` : escapeHTML(t.text))).join('');

/**
 * The lines of a file. They are written as one piece of HTML, all of it
 * escaped, because thousands of components would hold up the page. The
 * colours come once the grammar is loaded and don't change the layout.
 */
function CodeLines(props: { path: string; lines: string[]; still?: boolean }) {
  const nav = useNav();
  const [tokens, setTokens] = createSignal<HighlightToken[][] | undefined>(undefined);
  let body: HTMLElement | undefined;
  let disposed = false;
  onCleanup(() => (disposed = true));
  onSettled(() => {
    const language = languageFor(props.path);
    void tokenize(props.lines.join('\n'), { language: language === 'text' ? null : language, fileName: props.path }).then(
      (r) => {
        if (!disposed && r.language) setTokens(r.lines);
      },
      () => {}, // Without its grammar the code stays plain.
    );
  });

  const line = () => (props.still ? 0 : Math.trunc(Number(nav.loc().query.line)) || 0);
  // On its own, so that choosing a line doesn't write all of them again.
  const gitRef = createMemo(() => nav.loc().query.ref);
  const route = untrack(() => nav.loc().route);
  const hrefOf = (n: number) => nav.href(route, { ref: gitRef(), path: props.path, line: String(n) });
  const html = createMemo(() => {
    const colored = tokens();
    return props.lines
      .map((text, i) => {
        const n = i + 1;
        return `<div class="cmb-line" data-line="${n}"><a class="cmb-line-number" tabindex="-1" href="${escapeHTML(hrefOf(n))}">${n}</a><code>${colored?.[i] ? lineHTML(colored[i]) : escapeHTML(text)}</code></div>`;
      })
      .join('');
  });

  const lineAt = (n: number) => body?.querySelector<HTMLElement>(`[data-line="${n}"]`) ?? null;
  let shown = 0;
  createEffect(
    () => [html(), line()] as const,
    ([, n]) => {
      body?.querySelector('.cmb-line-selected')?.classList.remove('cmb-line-selected');
      const el = lineAt(n);
      el?.classList.add('cmb-line-selected');
      // One stop for the Tab key; the arrow keys go on from there.
      for (const a of body?.querySelectorAll<HTMLElement>('a[tabindex="0"]') ?? []) a.tabIndex = -1;
      const stop = (el ?? lineAt(1))?.querySelector<HTMLElement>('a');
      if (stop) stop.tabIndex = 0;
      if (n !== shown && el && !inView(el)) el.scrollIntoView({ block: 'center' });
      shown = n;
    },
  );

  const onClick = (e: MouseEvent) => {
    const row = (e.target as Element).closest('.cmb-line-number')?.closest<HTMLElement>('[data-line]');
    if (!row || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    const n = Number(row.dataset.line);
    if (!props.still) shown = n; // It is in view already.
    nav.setQuery({ path: props.path, line: String(n) }, { replace: true });
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const step = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0;
    const from = (e.target as Element).closest<HTMLElement>('.cmb-line-number');
    if (!step || !from) return;
    const to = lineAt(Number(from.parentElement!.dataset.line) + step)?.querySelector<HTMLElement>('a');
    if (!to) return;
    e.preventDefault();
    from.tabIndex = -1;
    to.tabIndex = 0;
    to.focus();
  };
  return (
    <div class="cmb-code" onClick={onClick} onKeyDown={onKeyDown}>
      <div class="cmb-code-lines" style={{ '--cmb-digits': String(String(props.lines.length).length) }} ref={(el) => (body = el)} innerHTML={html()} />
    </div>
  );
}

/** How to push the first commit. */
function EmptyRepository(props: { repo: string; branch: string }) {
  const nav = useNav();
  // Only Combine's own page is on the host that serves Git. Inside a fort the address isn't known.
  const url = () => (nav.fort() || getAPIBase() ? '<repository URL>' : `${window.location.origin}/${repoPath(props.repo)}.git`);
  const commands = () =>
    [
      `git clone ${url()}`,
      `cd ${props.repo.split('/').pop()}`,
      '# Add your files to this folder',
      'git add .',
      'git commit -m "First commit"',
      `git push -u origin ${props.branch ? `HEAD:${props.branch}` : 'HEAD'}`,
    ].join('\n');
  return (
    <div class="cmb-empty-repo">
      <EmptyState title="This repository is empty.">Push your first commit to start browsing code here.</EmptyState>
      <void-code language="sh">
        <void-code-copy>
          <button type="button" />
        </void-code-copy>
        <pre>
          <code>{commands()}</code>
        </pre>
      </void-code>
    </div>
  );
}
