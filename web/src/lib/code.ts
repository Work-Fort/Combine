// SPDX-License-Identifier: Apache-2.0
// The files of a repository at one commit, for the code browser. Reads the
// wire form of workfort.combine.v1 (revision_read.proto): 64-bit integers are
// strings, bytes are base64, and empty fields are left out.
import { api, APIError, apiURL, qs, repoPath } from '../client';
import type { Wire } from './answers';

/** One commit of a repository, which every read names. */
export interface Revision {
  repo: string;
  repo_id: string;
  commit_sha: string;
}

export interface TreeEntry {
  name: string;
  path: string;
  /** Only folders and files open. */
  kind: 'folder' | 'file' | 'other';
}

export interface FileContent {
  size: number;
  text: string;
  binary: boolean;
  /** The file has more than one answer can hold. */
  too_large: boolean;
}

export interface PathList {
  paths: string[];
  truncated: boolean;
}

/** The most that one read of a file gives. */
const MAX_FILE_BYTES = 256 << 10;
const TREE_PAGE = 500;
/** A folder with more entries than this many pages shows its first ones. */
const MAX_TREE_PAGES = 20;

const revisionPath = (rev: Revision, what: string, params: Record<string, string | number | undefined>) =>
  `/repos/${repoPath(rev.repo)}/revisions/${rev.commit_sha}/${what}${qs({ repo_id: rev.repo_id, ...params })}`;

/** The API path that finds the commit of a branch or tag; of the default branch without one. */
export const resolvePath = (repo: string, ref?: string): string => `/repos/${repoPath(repo)}/revisions/resolve${qs({ ref })}`;

export const readRevision = (repo: string) => (a: Wire<Revision>): Revision => ({
  repo,
  repo_id: a.repo_id ?? '',
  commit_sha: a.commit_sha ?? '',
});

interface TreeAnswer {
  entries: { name: string; path: string; kind: string }[];
  next_page_token: string;
}

const KINDS: Record<string, TreeEntry['kind']> = {
  REVISION_TREE_ENTRY_KIND_DIRECTORY: 'folder',
  REVISION_TREE_ENTRY_KIND_FILE: 'file',
  REVISION_TREE_ENTRY_KIND_EXECUTABLE: 'file',
};

/** Folders first, each group by name. */
export function sortEntries(entries: TreeEntry[]): TreeEntry[] {
  const rank = (e: TreeEntry) => (e.kind === 'folder' ? 0 : 1);
  const order = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
  return [...entries].sort((a, b) => rank(a) - rank(b) || order(a.name.toLowerCase(), b.name.toLowerCase()) || order(a.name, b.name));
}

export const folderKey = (rev: Revision, folder: string): string => apiURL(revisionPath(rev, 'tree', { path: folder }));

/** The entries of a folder, '' for the top one. */
export async function getFolder(rev: Revision, folder: string): Promise<TreeEntry[]> {
  const entries: TreeEntry[] = [];
  let token = '';
  for (let i = 0; i < MAX_TREE_PAGES; i++) {
    const page = await api.get<Wire<TreeAnswer>>(revisionPath(rev, 'tree', { path: folder, limit: TREE_PAGE, page_token: token }));
    for (const e of page.entries ?? []) {
      const path = e.path ?? '';
      // A name that isn't UTF-8 came with a replacement, so its path would not find it.
      entries.push({ name: e.name ?? '', path, kind: path.includes('\uFFFD') ? 'other' : (KINDS[e.kind ?? ''] ?? 'other') });
    }
    token = page.next_page_token ?? '';
    if (!token) break;
  }
  return sortEntries(entries);
}

export const fileKey = (rev: Revision, file: string): string => apiURL(revisionPath(rev, 'file', { path: file }));

function decodeText(base64: string): string {
  const raw = atob(base64);
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
  return new TextDecoder().decode(bytes);
}

/** A file, or null if the path is not one. Of a picture only the size: the browser loads it itself. */
export async function getFile(rev: Revision, file: string): Promise<FileContent | null> {
  try {
    const a = await api.get<{ total_size_bytes?: string | number; content?: string; eof?: boolean; is_binary?: boolean }>(
      revisionPath(rev, 'file', { path: file, max_bytes: isPicture(file) ? 1 : MAX_FILE_BYTES }),
    );
    const show = !!a.eof && !a.is_binary;
    return { size: Number(a.total_size_bytes ?? 0), text: show ? decodeText(a.content ?? '') : '', binary: !!a.is_binary, too_large: !a.eof };
  } catch (err) {
    if (err instanceof APIError && err.code === 'not_a_file') return null;
    throw err;
  }
}

/** The URL of a whole file; `inline` shows a picture instead of saving it. */
export const downloadURL = (rev: Revision, file: string, inline = false): string =>
  apiURL(revisionPath(rev, 'download', { path: file, inline: inline ? 1 : undefined }));

/** The files of the whole repository whose path contains `q`. */
export const pathsPath = (rev: Revision, q: string): string => `/repos/${repoPath(rev.repo)}/paths${qs({ ref: rev.commit_sha, q })}`;

export const readPaths = (a: Wire<PathList>): PathList => ({ paths: (a.paths ?? []) as string[], truncated: a.truncated ?? false });

/** The kinds of picture that the server serves to be shown. SVG isn't one: it can have scripts. */
export const isPicture = (path: string): boolean => /\.(png|jpe?g|gif|webp)$/i.test(path);

export const isMarkdown = (path: string): boolean => /\.(md|markdown)$/i.test(path);

/** The README of a folder: the Markdown one if there are several. */
export function findReadme(entries: TreeEntry[]): TreeEntry | undefined {
  const all = entries.filter((e) => e.kind === 'file' && /^readme(\.(md|markdown|txt))?$/i.test(e.name));
  return all.find((e) => isMarkdown(e.name)) ?? all[0];
}

/** The lines of a text. A line break at the end starts no new line. */
export function toLines(text: string): string[] {
  if (!text) return [];
  const lines = text.split(/\r?\n/);
  if (lines[lines.length - 1] === '') lines.pop();
  return lines;
}

/** The folders above a path, outermost first: `a/b/c` is in `a` and `a/b`. */
export function foldersAbove(path: string): string[] {
  const parts = path.split('/');
  return parts.slice(1).map((_, i) => parts.slice(0, i + 1).join('/'));
}

/** Folders are the same as long as the commit is, so the tree and the page of a folder share one answer. */
const folders = new Map<string, Promise<TreeEntry[]>>();
const MAX_FOLDERS = 200;

export function getFolderOnce(rev: Revision, folder: string): Promise<TreeEntry[]> {
  const key = folderKey(rev, folder);
  const known = folders.get(key);
  if (known) return known;
  const asked = getFolder(rev, folder);
  folders.set(key, asked);
  asked.catch(() => folders.delete(key));
  if (folders.size > MAX_FOLDERS) folders.delete(folders.keys().next().value!);
  return asked;
}
